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
	r.slug, r.title, r.topic, r.paused, r.archived, r.max_auto_turns, r.auto_turns_used,
	r.latest_seq, r.human_last_read_seq, r.created_at, r.updated_at,
	COALESCE((SELECT COUNT(*) FROM members m WHERE m.room_slug = r.slug AND m.removed = 0 AND m.is_human = 0 AND m.status IN ('online', 'listening', 'thinking', 'working')), 0) AS online_count,
	COALESCE((SELECT COUNT(*) FROM members m WHERE m.room_slug = r.slug AND m.removed = 0 AND m.is_human = 0), 0) AS member_count,
	COALESCE((SELECT COUNT(*) FROM questions q WHERE q.room_slug = r.slug AND q.status = 'open'), 0) AS open_question_count
`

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
	return rooms, rows.Err()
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
	return r, nil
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
	maxTurns := domain.DefaultMaxAutoTurns
	if in.MaxAutoTurns != nil {
		if err := domain.ValidateMaxAutoTurns(*in.MaxAutoTurns); err != nil {
			return domain.Room{}, err
		}
		maxTurns = *in.MaxAutoTurns
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	now := formatTime(time.Now().UTC())
	_, err = s.writer.ExecContext(ctx, `
		INSERT INTO rooms (slug, title, topic, paused, max_auto_turns, auto_turns_used, latest_seq, human_last_read_seq, created_at, updated_at)
		VALUES (?, ?, ?, 0, ?, 0, 0, 0, ?, ?)
	`, slug, title, topic, maxTurns, now, now)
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
		pausedInt        int
		archivedInt      int
		maxAutoTurns     int
		autoTurnsUsed    int
		latestSeq        int64
		humanLastReadSeq int64
	)
	err = tx.QueryRowContext(ctx, `
		SELECT title, topic, paused, archived, max_auto_turns, auto_turns_used, latest_seq, human_last_read_seq
		FROM rooms WHERE slug = ?
	`, norm).Scan(&title, &topic, &pausedInt, &archivedInt, &maxAutoTurns, &autoTurnsUsed, &latestSeq, &humanLastReadSeq)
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
		SET title = ?, topic = ?, paused = ?, archived = ?, max_auto_turns = ?, auto_turns_used = ?, human_last_read_seq = ?, updated_at = ?
		WHERE slug = ?
	`, title, topic, boolToInt(newPaused), boolToInt(newArchived), maxAutoTurns, autoTurnsUsed, humanLastReadSeq, now, norm); err != nil {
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
