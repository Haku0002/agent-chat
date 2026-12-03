package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
)

type scanner interface {
	Scan(dest ...any) error
}

func scanRoom(sc scanner) (domain.Room, error) {
	var (
		r           domain.Room
		pausedInt   int
		archivedInt int
		createdAt   string
		updatedAt   string
	)
	err := sc.Scan(
		&r.Slug,
		&r.Title,
		&r.Topic,
		&r.Workspace,
		&r.JoinCode,
		&pausedInt,
		&archivedInt,
		&r.MaxAutoTurns,
		&r.AutoTurnsUsed,
		&r.LatestSeq,
		&r.HumanLastReadSeq,
		&createdAt,
		&updatedAt,
		&r.OnlineCount,
		&r.MemberCount,
		&r.OpenQuestionCount,
	)
	if err != nil {
		return domain.Room{}, err
	}
	r.Paused = pausedInt == 1
	r.Archived = archivedInt == 1
	r.CreatedAt = parseTime(createdAt)
	r.UpdatedAt = parseTime(updatedAt)
	if r.LatestSeq > r.HumanLastReadSeq {
		r.UnreadCount = r.LatestSeq - r.HumanLastReadSeq
	}
	return r, nil
}

const roomSelectCols = `
	r.slug, r.title, r.topic, r.workspace, r.join_code, r.paused, r.archived, r.max_auto_turns, r.auto_turns_used,
	r.latest_seq, r.human_last_read_seq, r.created_at, r.updated_at,
	COALESCE((SELECT COUNT(*) FROM members m WHERE m.room_slug = r.slug AND m.removed = 0 AND m.is_human = 0 AND m.status IN ('online', 'listening', 'thinking', 'working')), 0) AS online_count,
	COALESCE((SELECT COUNT(*) FROM members m WHERE m.room_slug = r.slug AND m.removed = 0 AND m.is_human = 0), 0) AS member_count,
	COALESCE((SELECT COUNT(*) FROM questions q WHERE q.room_slug = r.slug AND q.status = 'open'), 0) AS open_question_count
`

func (s *Store) hydrateRoomWorkspaces(ctx context.Context, rooms []domain.Room) error {
	if len(rooms) == 0 {
		return nil
	}
	bySlug := make(map[string]int, len(rooms))
	seen := make(map[string]map[string]bool, len(rooms))
	for i := range rooms {
		slug := rooms[i].Slug
		bySlug[slug] = i
		seen[slug] = make(map[string]bool)
		if w := strings.TrimSpace(rooms[i].Workspace); w != "" {
			nw := domain.NormalizeWorkspacePath(w)
			seen[slug][nw] = true
			rooms[i].Workspaces = append(rooms[i].Workspaces, w)
		}
	}

	var (
		rows *sql.Rows
		err  error
	)
	if len(rooms) == 1 {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT room_slug, workspace
			FROM members
			WHERE room_slug = ? AND removed = 0 AND is_human = 0 AND workspace != ''
			ORDER BY last_seen_at DESC
		`, rooms[0].Slug)
	} else {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT room_slug, workspace
			FROM members
			WHERE removed = 0 AND is_human = 0 AND workspace != ''
			ORDER BY last_seen_at DESC
		`)
	}
	if err != nil {
		return fmt.Errorf("hydrate room workspaces: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var slug, ws string
		if err := rows.Scan(&slug, &ws); err != nil {
			return fmt.Errorf("scan room workspace: %w", err)
		}
		idx, ok := bySlug[slug]
		if !ok {
			continue
		}
		ws = strings.TrimSpace(ws)
		if ws == "" {
			continue
		}
		nw := domain.NormalizeWorkspacePath(ws)
		if seen[slug][nw] {
			continue
		}
		seen[slug][nw] = true
		rooms[idx].Workspaces = append(rooms[idx].Workspaces, ws)
	}
	return rows.Err()
}

func (s *Store) ListRooms(ctx context.Context, includeArchived bool) ([]domain.Room, error) {
	query := `SELECT ` + roomSelectCols + ` FROM rooms r `
	if !includeArchived {
		query += `WHERE r.archived = 0 `
	}
	query += `ORDER BY r.archived ASC, r.updated_at DESC, r.slug ASC`
	rows, err := s.reader.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list rooms: %w", err)
	}
	defer rows.Close()

	rooms := make([]domain.Room, 0)
	for rows.Next() {
		r, err := scanRoom(rows)
		if err != nil {
			return nil, fmt.Errorf("scan room: %w", err)
		}
		rooms = append(rooms, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.hydrateRoomWorkspaces(ctx, rooms); err != nil {
		return nil, err
	}
	return rooms, nil
}

func (s *Store) GetRoom(ctx context.Context, slug string) (domain.Room, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Room{}, err
	}
	row := s.reader.QueryRowContext(ctx, `SELECT `+roomSelectCols+` FROM rooms r WHERE r.slug = ?`, norm)
	r, err := scanRoom(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Room{}, domain.NewError(domain.ErrRoomNotFound, "room not found: "+norm, "Call list_rooms to see available rooms or create_room to create one.")
	}
	if err != nil {
		return domain.Room{}, fmt.Errorf("get room: %w", err)
	}
	slice := []domain.Room{r}
	if err := s.hydrateRoomWorkspaces(ctx, slice); err != nil {
		return domain.Room{}, err
	}
	return slice[0], nil
}

func (s *Store) GetRoomByJoinCode(ctx context.Context, rawCode string) (domain.Room, error) {
	code, err := domain.ValidateJoinCode(rawCode)
	if err != nil {
		return domain.Room{}, err
	}
	if code == "" {
		return domain.Room{}, domain.NewError(domain.ErrInvalidArgument, "join_code must not be empty", "")
	}
	row := s.reader.QueryRowContext(ctx, `SELECT `+roomSelectCols+` FROM rooms r WHERE r.join_code = ?`, code)
	r, err := scanRoom(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Room{}, domain.NewError(domain.ErrRoomNotFound, "no room matches join_code: "+code, "Call list_rooms to check active rooms and join codes.")
	}
	if err != nil {
		return domain.Room{}, fmt.Errorf("get room by join_code: %w", err)
	}
	slice := []domain.Room{r}
	if err := s.hydrateRoomWorkspaces(ctx, slice); err != nil {
		return domain.Room{}, err
	}
	return slice[0], nil
}

func allocateUniqueJoinCodeTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (string, error) {
	for attempt := 0; attempt < 32; attempt++ {
		code := domain.NewJoinCode()
		var exists int
		err := q.QueryRowContext(ctx, `SELECT 1 FROM rooms WHERE join_code = ? LIMIT 1`, code).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return code, nil
		}
		if err != nil {
			return "", fmt.Errorf("check join_code uniqueness: %w", err)
		}
	}
	return "", fmt.Errorf("unable to allocate unique join_code")
}

func (s *Store) CreateRoom(ctx context.Context, in domain.CreateRoomInput) (domain.Room, error) {
	slug, err := domain.ValidateSlug(in.Slug)
	if err != nil {
		return domain.Room{}, err
	}
	title, err := domain.ValidateTitle(in.Title)
	if err != nil {
		return domain.Room{}, err
	}
	topic, err := domain.ValidateTopic(in.Topic)
	if err != nil {
		return domain.Room{}, err
	}
	workspace, err := domain.ValidateShortMeta("workspace", in.Workspace, 512)
	if err != nil {
		return domain.Room{}, err
	}
	maxTurns := domain.DefaultMaxAutoTurns
	if in.MaxAutoTurns != nil {
		if err := domain.ValidateMaxAutoTurns(*in.MaxAutoTurns); err != nil {
			return domain.Room{}, err
		}
		maxTurns = *in.MaxAutoTurns
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	joinCode, err := allocateUniqueJoinCodeTx(ctx, s.writer)
	if err != nil {
		return domain.Room{}, err
	}

	now := formatTime(time.Now().UTC())
	_, err = s.writer.ExecContext(ctx, `
		INSERT INTO rooms (slug, title, topic, workspace, join_code, paused, max_auto_turns, auto_turns_used, latest_seq, human_last_read_seq, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, ?, 0, 0, 0, ?, ?)
	`, slug, title, topic, workspace, joinCode, maxTurns, now, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "primary key") {
			return domain.Room{}, domain.NewError(domain.ErrRoomAlreadyExists, "room already exists: "+slug, "Use join_room to enter the existing room.")
		}
		return domain.Room{}, fmt.Errorf("create room: %w", err)
	}

	return s.GetRoom(ctx, slug)
}

// UpdateRoom updates room settings and returns the updated room along with any
// control-plane RoomEventKind that waiting agents should be notified of immediately.
func (s *Store) UpdateRoom(ctx context.Context, slug string, in domain.UpdateRoomInput) (domain.Room, domain.RoomEventKind, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Room{}, "", err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return domain.Room{}, "", fmt.Errorf("begin update room tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		title            string
		topic            string
		workspace        string
		joinCode         string
		pausedInt        int
		archivedInt      int
		maxAutoTurns     int
		autoTurnsUsed    int
		latestSeq        int64
		humanLastReadSeq int64
	)
	err = tx.QueryRowContext(ctx, `
		SELECT title, topic, workspace, join_code, paused, archived, max_auto_turns, auto_turns_used, latest_seq, human_last_read_seq
		FROM rooms WHERE slug = ?
	`, norm).Scan(&title, &topic, &workspace, &joinCode, &pausedInt, &archivedInt, &maxAutoTurns, &autoTurnsUsed, &latestSeq, &humanLastReadSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Room{}, "", domain.NewError(domain.ErrRoomNotFound, "room not found: "+norm, "")
	}
	if err != nil {
		return domain.Room{}, "", fmt.Errorf("load room for update: %w", err)
	}

	wasPaused := pausedInt == 1
	newPaused := wasPaused
	newArchived := archivedInt == 1
	var event domain.RoomEventKind

	if in.Title != nil {
		v, err := domain.ValidateTitle(*in.Title)
		if err != nil {
			return domain.Room{}, "", err
		}
		title = v
	}
	if in.Topic != nil {
		v, err := domain.ValidateTopic(*in.Topic)
		if err != nil {
			return domain.Room{}, "", err
		}
		topic = v
	}
	if in.Workspace != nil {
		v, err := domain.ValidateShortMeta("workspace", *in.Workspace, 512)
		if err != nil {
			return domain.Room{}, "", err
		}
		workspace = v
	}
	if in.RegenerateJoinCode || joinCode == "" {
		nextCode, err := allocateUniqueJoinCodeTx(ctx, tx)
		if err != nil {
			return domain.Room{}, "", err
		}
		joinCode = nextCode
	}
	if in.Archived != nil {
		if *in.Archived && norm == domain.DefaultRoomSlug {
			return domain.Room{}, "", domain.NewError(domain.ErrInvalidArgument, "cannot archive default room #general", "You can rename #general's title or archive other channels.")
		}
		newArchived = *in.Archived
	}
	if in.MaxAutoTurns != nil {
		if err := domain.ValidateMaxAutoTurns(*in.MaxAutoTurns); err != nil {
			return domain.Room{}, "", err
		}
		maxAutoTurns = *in.MaxAutoTurns
	}
	if in.ResetAutoTurns {
		autoTurnsUsed = 0
		event = domain.RoomEventTurnsReset
	}
	if in.Paused != nil {
		newPaused = *in.Paused
		if newPaused && !wasPaused {
			event = domain.RoomEventPaused
		} else if !newPaused && wasPaused {
			autoTurnsUsed = 0
			event = domain.RoomEventResumed
		}
	}
	if in.HumanLastReadSeq != nil && *in.HumanLastReadSeq >= 0 {
		v := *in.HumanLastReadSeq
		if v > latestSeq {
			v = latestSeq
		}
		if v > humanLastReadSeq {
			humanLastReadSeq = v
		}
	}

	now := formatTime(time.Now().UTC())
	if _, err := tx.ExecContext(ctx, `
		UPDATE rooms
		SET title = ?, topic = ?, workspace = ?, join_code = ?, paused = ?, archived = ?, max_auto_turns = ?, auto_turns_used = ?, human_last_read_seq = ?, updated_at = ?
		WHERE slug = ?
	`, title, topic, workspace, joinCode, boolToInt(newPaused), boolToInt(newArchived), maxAutoTurns, autoTurnsUsed, humanLastReadSeq, now, norm); err != nil {
		return domain.Room{}, "", fmt.Errorf("update room: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return domain.Room{}, "", fmt.Errorf("commit update room: %w", err)
	}

	updated, err := s.GetRoom(ctx, norm)
	if err != nil {
		return domain.Room{}, "", err
	}
	return updated, event, nil
}

func (s *Store) DeleteRoom(ctx context.Context, slug string) error {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return err
	}
	if norm == domain.DefaultRoomSlug {
		return domain.NewError(domain.ErrInvalidArgument, "cannot delete default room #general", "")
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	res, err := s.writer.ExecContext(ctx, `DELETE FROM rooms WHERE slug = ?`, norm)
	if err != nil {
		return fmt.Errorf("delete room: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return domain.NewError(domain.ErrRoomNotFound, "room not found: "+norm, "")
	}
	if attDir := s.AttachmentsDir(); attDir != "" {
		_ = os.RemoveAll(filepath.Join(attDir, norm))
	}
	return nil
}
