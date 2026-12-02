package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
)

const messageSelectCols = `
	id, room_slug, seq, member_id, author_name, author_is_human,
	kind, content, reply_to_seq, mentions_json, is_decision, commit_sha, review_status, attachments_json, question_id, created_at
`

func scanMessage(sc scanner) (domain.Message, error) {
	var (
		m               domain.Message
		authorIsHuman   int
		kind            string
		replyToSeq      sql.NullInt64
		mentionsJSON    string
		isDecision      int
		reviewStatus    string
		attachmentsJSON string
		createdAt       string
	)
	err := sc.Scan(
		&m.ID,
		&m.RoomSlug,
		&m.Seq,
		&m.MemberID,
		&m.AuthorName,
		&authorIsHuman,
		&kind,
		&m.Content,
		&replyToSeq,
		&mentionsJSON,
		&isDecision,
		&m.CommitSHA,
		&reviewStatus,
		&attachmentsJSON,
		&m.QuestionID,
		&createdAt,
	)
	if err != nil {
		return domain.Message{}, err
	}
	m.AuthorIsHuman = authorIsHuman == 1
	m.Kind = domain.MessageKind(kind)
	if replyToSeq.Valid {
		v := replyToSeq.Int64
		m.ReplyToSeq = &v
	}
	if err := json.Unmarshal([]byte(mentionsJSON), &m.Mentions); err != nil || m.Mentions == nil {
		m.Mentions = []string{}
	}
	m.IsDecision = isDecision == 1
	m.ReviewStatus = domain.ReviewStatus(reviewStatus)
	if strings.TrimSpace(attachmentsJSON) != "" && attachmentsJSON != "[]" {
		var atts []domain.Attachment
		if err := json.Unmarshal([]byte(attachmentsJSON), &atts); err == nil && len(atts) > 0 {
			m.Attachments = atts
		}
	}
	m.CreatedAt = parseTime(createdAt)
	return m, nil
}

func (s *Store) ReadRecentMessages(ctx context.Context, slug string, limit int) ([]domain.Message, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return nil, err
	}
	limit = domain.ClampJoinContext(limit)

	rows, err := s.reader.QueryContext(ctx, `
		SELECT `+messageSelectCols+` FROM (
			SELECT `+messageSelectCols+` FROM messages
			WHERE room_slug = ?
			ORDER BY seq DESC
			LIMIT ?
		) sub ORDER BY seq ASC
	`, norm, limit)
	if err != nil {
		return nil, fmt.Errorf("read recent messages: %w", err)
	}
	defer rows.Close()

	msgs := make([]domain.Message, 0)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("scan recent message: %w", err)
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.hydrateMessageQuestions(ctx, msgs)
	return msgs, nil
}

func (s *Store) ReadMessages(ctx context.Context, in domain.ReadMessagesInput) (domain.ReadMessagesResult, error) {
	room, err := s.GetRoom(ctx, in.Room)
	if err != nil {
		return domain.ReadMessagesResult{}, err
	}

	afterSeq := in.AfterSeq
	if in.UseMemberCursor {
		if in.MemberID == "" {
			return domain.ReadMessagesResult{}, domain.NewError(domain.ErrInvalidArgument, "member_id is required when after_seq is omitted", "")
		}
		m, err := s.GetMember(ctx, room.Slug, in.MemberID)
		if err != nil {
			return domain.ReadMessagesResult{}, err
		}
		if m.Removed {
			return domain.ReadMessagesResult{}, domain.NewError(domain.ErrMemberRemoved, "member has been removed from room", "")
		}
		afterSeq = m.LastReadSeq
	}
	limit := domain.ClampReadLimit(in.Limit)

	var (
		rows    *sql.Rows
		reverse bool
	)
	switch {
	case in.BeforeSeq > 0:
		query := `SELECT ` + messageSelectCols + ` FROM messages WHERE room_slug = ? AND seq < ?`
		if !in.IncludePasses {
			query += ` AND kind != 'pass'`
		}
		query += ` ORDER BY seq DESC LIMIT ?`
		rows, err = s.reader.QueryContext(ctx, query, room.Slug, in.BeforeSeq, limit+1)
		reverse = true
	case in.Tail:
		query := `SELECT ` + messageSelectCols + ` FROM messages WHERE room_slug = ?`
		if !in.IncludePasses {
			query += ` AND kind != 'pass'`
		}
		query += ` ORDER BY seq DESC LIMIT ?`
		rows, err = s.reader.QueryContext(ctx, query, room.Slug, limit+1)
		reverse = true
	default:
		if afterSeq < 0 {
			return domain.ReadMessagesResult{}, domain.NewError(domain.ErrInvalidArgument, "after_seq must be >= 0", "")
		}
		query := `SELECT ` + messageSelectCols + ` FROM messages WHERE room_slug = ? AND seq > ?`
		if !in.IncludePasses {
			query += ` AND kind != 'pass'`
		}
		query += ` ORDER BY seq ASC LIMIT ?`
		rows, err = s.reader.QueryContext(ctx, query, room.Slug, afterSeq, limit+1)
	}
	if err != nil {
		return domain.ReadMessagesResult{}, fmt.Errorf("read messages: %w", err)
	}
	defer rows.Close()

	msgs := make([]domain.Message, 0)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return domain.ReadMessagesResult{}, fmt.Errorf("scan message: %w", err)
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return domain.ReadMessagesResult{}, err
	}

	hasMore := false
	if len(msgs) > limit {
		hasMore = true
		msgs = msgs[:limit]
	}
	if reverse && len(msgs) > 1 {
		for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
			msgs[i], msgs[j] = msgs[j], msgs[i]
		}
	}
	s.hydrateMessageQuestions(ctx, msgs)

	var lastReadSeq int64
	if in.MarkRead && in.MemberID != "" {
		targetSeq := afterSeq
		if len(msgs) > 0 {
			targetSeq = msgs[len(msgs)-1].Seq
		} else if !hasMore && room.LatestSeq > targetSeq {
			targetSeq = room.LatestSeq
		}
		if updated, err := s.MarkRead(ctx, room.Slug, in.MemberID, targetSeq); err == nil {
			lastReadSeq = updated.LastReadSeq
		}
	} else if in.MemberID != "" {
		if m, err := s.GetMember(ctx, room.Slug, in.MemberID); err == nil {
			lastReadSeq = m.LastReadSeq
		}
	}

	return domain.ReadMessagesResult{
		RoomState:   room.State(),
		Messages:    msgs,
		AfterSeq:    afterSeq,
		LastReadSeq: lastReadSeq,
		HasMore:     hasMore,
		LatestSeq:   room.LatestSeq,
	}, nil
}

// SearchMessages searches messages across one or all rooms by commit_sha (matching structured
// commit_sha prefix OR mentions in content), review_status, decision flag, kind, author, or text query.
func (s *Store) SearchMessages(ctx context.Context, in domain.SearchMessagesInput) (domain.SearchMessagesResult, error) {
	var (
		clauses []string
		args    []any
	)
	if strings.TrimSpace(in.Room) != "" {
		slug, err := domain.ValidateSlug(in.Room)
		if err != nil {
			return domain.SearchMessagesResult{}, err
		}
		clauses = append(clauses, "room_slug = ?")
		args = append(args, slug)
	}
	if strings.TrimSpace(in.CommitSHA) != "" {
		sha, err := domain.ValidateCommitSHA(in.CommitSHA)
		if err != nil {
			return domain.SearchMessagesResult{}, err
		}
		clauses = append(clauses, "(LOWER(commit_sha) LIKE ? OR LOWER(content) LIKE ?)")
		args = append(args, sha+"%", "%"+sha+"%")
	}
	if in.ReviewStatus != "" {
		if !in.ReviewStatus.Valid() {
			return domain.SearchMessagesResult{}, domain.NewError(domain.ErrInvalidArgument, "invalid review_status: "+string(in.ReviewStatus), "")
		}
		clauses = append(clauses, "review_status = ?")
		args = append(args, string(in.ReviewStatus))
	}
	if in.Kind != "" {
		if !in.Kind.Valid() {
			return domain.SearchMessagesResult{}, domain.NewError(domain.ErrInvalidArgument, "invalid kind: "+string(in.Kind), "")
		}
		clauses = append(clauses, "kind = ?")
		args = append(args, string(in.Kind))
	} else {
		clauses = append(clauses, "kind != 'pass'")
	}
	if in.OnlyDecisions {
		clauses = append(clauses, "is_decision = 1")
	}
	if strings.TrimSpace(in.Author) != "" {
		clauses = append(clauses, "LOWER(author_name) LIKE ?")
		args = append(args, "%"+strings.ToLower(strings.TrimSpace(in.Author))+"%")
	}
	if strings.TrimSpace(in.Query) != "" {
		q := "%" + strings.ToLower(strings.TrimSpace(in.Query)) + "%"
		clauses = append(clauses, "(LOWER(content) LIKE ? OR LOWER(commit_sha) LIKE ?)")
		args = append(args, q, q)
	}

	limit := domain.ClampReadLimit(in.Limit)
	sqlQuery := `SELECT ` + messageSelectCols + ` FROM messages`
	if len(clauses) > 0 {
		sqlQuery += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	sqlQuery += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.reader.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return domain.SearchMessagesResult{}, fmt.Errorf("search messages: %w", err)
	}
	defer rows.Close()

	msgs := make([]domain.Message, 0)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return domain.SearchMessagesResult{}, err
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return domain.SearchMessagesResult{}, err
	}

	hasMore := false
	if len(msgs) > limit {
		hasMore = true
		msgs = msgs[:limit]
	}
	s.hydrateMessageQuestions(ctx, msgs)

	return domain.SearchMessagesResult{
		Messages: msgs,
		Total:    len(msgs),
		HasMore:  hasMore,
	}, nil
}

// ReadMessagesForWaiter returns messages with seq > afterSeq excluding pass events and self-authored messages,
// optionally filtering strictly to mentions targeting the member (or @all).
func (s *Store) ReadMessagesForWaiter(ctx context.Context, member domain.Member, afterSeq int64, onlyMentions bool) ([]domain.Message, domain.RoomState, error) {
	room, err := s.GetRoom(ctx, member.RoomSlug)
	if err != nil {
		return nil, domain.RoomState{}, err
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT `+messageSelectCols+` FROM messages
		WHERE room_slug = ? AND seq > ? AND kind != 'pass'
		ORDER BY seq ASC LIMIT ?
	`, member.RoomSlug, afterSeq, domain.MaxReadLimit)
	if err != nil {
		return nil, domain.RoomState{}, fmt.Errorf("read waiter messages: %w", err)
	}
	defer rows.Close()

	out := make([]domain.Message, 0)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, domain.RoomState{}, err
		}
		if m.MemberID == member.MemberID {
			continue
		}
		if onlyMentions && !domain.MessageMentionsMember(m, member) {
			continue
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, domain.RoomState{}, err
	}
	s.hydrateMessageQuestions(ctx, out)
	return out, room.State(), nil
}

// PostMessage atomically validates guardrails (pause, mute, max_auto_turns), checks optimistic
// concurrency (expected_last_seq / abort_if_stale), allocates the strictly monotonic room seq,
// inserts the message, and updates room/member counters in a single serialized SQLite transaction.
func (s *Store) PostMessage(ctx context.Context, in domain.PostMessageInput) (domain.PostMessageResult, domain.Room, domain.Member, error) {
	slug, err := domain.ValidateSlug(in.Room)
	if err != nil {
		return domain.PostMessageResult{}, domain.Room{}, domain.Member{}, err
	}
	kind := in.Kind
	if kind == "" {
		kind = domain.KindChat
	}
	if !kind.ValidForPost() {
		return domain.PostMessageResult{}, domain.Room{}, domain.Member{}, domain.NewError(
			domain.ErrInvalidArgument,
			"invalid message kind: "+string(kind),
			"Allowed kinds: chat, proposal, decision, pass",
		)
	}
	content, err := domain.ValidateContentWithAttachments(in.Content, kind, len(in.AttachmentIDs) > 0)
	if err != nil {
		return domain.PostMessageResult{}, domain.Room{}, domain.Member{}, err
	}
	commitSHA, err := domain.ValidateCommitSHA(in.CommitSHA)
	if err != nil {
		return domain.PostMessageResult{}, domain.Room{}, domain.Member{}, err
	}
	if !in.ReviewStatus.Valid() {
		return domain.PostMessageResult{}, domain.Room{}, domain.Member{}, domain.NewError(
			domain.ErrInvalidArgument,
			"invalid review_status: "+string(in.ReviewStatus),
			"Allowed values: pending, approved, changes_requested, blocked",
		)
	}
	if in.ExpectedLastSeq != nil && *in.ExpectedLastSeq < 0 {
		return domain.PostMessageResult{}, domain.Room{}, domain.Member{}, domain.NewError(domain.ErrInvalidArgument, "expected_last_seq must be >= 0", "")
	}

	s.writeMu.Lock()
	var (
		result  domain.PostMessageResult
		newSeq  int64
		wroteTx bool
	)
	err = func() error {
		defer s.writeMu.Unlock()

		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin post_message tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		// 1. Load room state.
		var (
			pausedInt     int
			maxAutoTurns  int
			autoTurnsUsed int
			currentSeq    int64
		)
		err = tx.QueryRowContext(ctx, `
			SELECT paused, max_auto_turns, auto_turns_used, latest_seq
			FROM rooms WHERE slug = ?
		`, slug).Scan(&pausedInt, &maxAutoTurns, &autoTurnsUsed, &currentSeq)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewError(domain.ErrRoomNotFound, "room not found: "+slug, "")
		}
		if err != nil {
			return fmt.Errorf("load room in post tx: %w", err)
		}
		paused := pausedInt == 1

		// 2. Load member state.
		row := tx.QueryRowContext(ctx, `SELECT `+memberSelectCols+` FROM members WHERE room_slug = ? AND member_id = ?`, slug, in.MemberID)
		member, err := scanMember(row)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewError(domain.ErrMemberNotFound, "member not found in room", "Call join_room first.")
		}
		if err != nil {
			return fmt.Errorf("load member in post tx: %w", err)
		}
		if member.Removed {
			return domain.NewError(domain.ErrMemberRemoved, "you have been removed from this room by the owner", "Do not continue posting; notify your user.")
		}

		// 3. Enforce room guardrails for non-human, non-pass posts.
		if !member.IsHuman && kind != domain.KindPass {
			if paused {
				return domain.NewError(
					domain.ErrRoomPaused,
					"room is currently paused by the human owner",
					"Call wait_for_messages to wait until the human finishes summarizing and resumes the room.",
				)
			}
			if member.Muted {
				return domain.NewError(
					domain.ErrMemberMuted,
					"you are currently muted in this room",
					"You may still read or wait_for_messages, but wait until unmuted before posting.",
				)
			}
			if maxAutoTurns > 0 && autoTurnsUsed >= maxAutoTurns {
				return domain.NewError(
					domain.ErrAutoTurnLimitReached,
					fmt.Sprintf("auto-turn limit reached (%d/%d consecutive AI turns without human input)", autoTurnsUsed, maxAutoTurns),
					"Stop posting and call wait_for_messages so the human owner can weigh in or reset the turn budget.",
				)
			}
		}

		// 4. Validate reply_to_seq if supplied.
		if in.ReplyToSeq != nil {
			var exists int
			err = tx.QueryRowContext(ctx, `SELECT 1 FROM messages WHERE room_slug = ? AND seq = ?`, slug, *in.ReplyToSeq).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return domain.NewError(domain.ErrReplyTargetNotFound, fmt.Sprintf("reply_to_seq %d does not exist in room %s", *in.ReplyToSeq, slug), "")
			}
			if err != nil {
				return fmt.Errorf("check reply_to_seq: %w", err)
			}
		}

		// 5. Optimistic concurrency check (expected_last_seq).
		missed := make([]domain.Message, 0)
		stale := false
		hasHumanInterjection := false
		if in.ExpectedLastSeq != nil && currentSeq > *in.ExpectedLastSeq {
			stale = true
			mRows, err := tx.QueryContext(ctx, `
				SELECT `+messageSelectCols+` FROM messages
				WHERE room_slug = ? AND seq > ? AND kind != 'pass'
				ORDER BY seq ASC
			`, slug, *in.ExpectedLastSeq)
			if err != nil {
				return fmt.Errorf("query missed messages: %w", err)
			}
			for mRows.Next() {
				mm, err := scanMessage(mRows)
				if err != nil {
					mRows.Close()
					return err
				}
				if mm.AuthorIsHuman {
					hasHumanInterjection = true
				}
				missed = append(missed, mm)
			}
			mRows.Close()
			if len(missed) == 0 {
				// Only pass messages advanced seq; not meaningfully stale.
				stale = false
			}
		}

		shouldAbort := in.AbortIfStale || (in.AbortIfHuman && hasHumanInterjection)
		if stale && shouldAbort {
			reason := "room advanced while composing; review missed_messages before posting"
			if in.AbortIfHuman && !in.AbortIfStale {
				reason = "human owner interjected while composing; review missed_messages before posting"
			}
			result = domain.PostMessageResult{
				Posted:               false,
				Stale:                true,
				CurrentSeq:           currentSeq,
				MissedMessages:       missed,
				HasHumanInterjection: hasHumanInterjection,
				RoomState: domain.RoomState{
					Room:          slug,
					Paused:        paused,
					MaxAutoTurns:  maxAutoTurns,
					AutoTurnsUsed: autoTurnsUsed,
					LatestSeq:     currentSeq,
				},
				Reason: reason,
			}
			return nil
		}

		// 6. Load active members for canonical @mention resolution.
		rosterRows, err := tx.QueryContext(ctx, `SELECT `+memberSelectCols+` FROM members WHERE room_slug = ? AND removed = 0`, slug)
		if err != nil {
			return fmt.Errorf("load roster for mentions: %w", err)
		}
		roster := make([]domain.Member, 0)
		for rosterRows.Next() {
			rm, err := scanMember(rosterRows)
			if err != nil {
				rosterRows.Close()
				return err
			}
			roster = append(roster, rm)
		}
		rosterRows.Close()

		mentions := domain.ResolveMentions(content, in.Mentions, roster)
		mentionsBytes, _ := json.Marshal(mentions)

		attachments, err := loadAttachmentsForRoomTx(ctx, tx, slug, in.AttachmentIDs)
		if err != nil {
			return err
		}
		attachmentsJSON := "[]"
		if len(attachments) > 0 {
			if ab, mErr := json.Marshal(attachments); mErr == nil {
				attachmentsJSON = string(ab)
			}
		}

		// 7. Atomically allocate next seq and insert message.
		newSeq = currentSeq + 1
		nowTime := time.Now().UTC()
		nowStr := formatTime(nowTime)
		isDecision := kind == domain.KindDecision

		var replyVal any
		if in.ReplyToSeq != nil {
			replyVal = *in.ReplyToSeq
		}

		res, err := tx.ExecContext(ctx, `
			INSERT INTO messages (
				room_slug, seq, member_id, author_name, author_is_human,
				kind, content, reply_to_seq, mentions_json, is_decision, commit_sha, review_status, attachments_json, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, slug, newSeq, member.MemberID, member.DisplayName, boolToInt(member.IsHuman),
			string(kind), content, replyVal, string(mentionsBytes), boolToInt(isDecision), commitSHA, string(in.ReviewStatus), attachmentsJSON, nowStr)
		if err != nil {
			return fmt.Errorf("insert message: %w", err)
		}
		msgID, _ := res.LastInsertId()

		// 8. Update room counters:
		//    - Human message resets auto_turns_used to 0 (and advances human_last_read_seq).
		//    - AI non-pass message increments auto_turns_used.
		//    - AI pass message does not change auto_turns_used.
		nextAutoTurns := autoTurnsUsed
		if member.IsHuman {
			nextAutoTurns = 0
		} else if kind != domain.KindPass {
			nextAutoTurns = autoTurnsUsed + 1
		}

		if member.IsHuman {
			if _, err := tx.ExecContext(ctx, `
				UPDATE rooms
				SET latest_seq = ?, auto_turns_used = ?, human_last_read_seq = ?, updated_at = ?
				WHERE slug = ?
			`, newSeq, nextAutoTurns, newSeq, nowStr, slug); err != nil {
				return fmt.Errorf("update room after human post: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE rooms
				SET latest_seq = ?, auto_turns_used = ?, updated_at = ?
				WHERE slug = ?
			`, newSeq, nextAutoTurns, nowStr, slug); err != nil {
				return fmt.Errorf("update room after ai post: %w", err)
			}
		}

		// 9. Update member status & cursors (preserve explicit 'working' state; avoid skipping over missed messages when stale).
		nextStatus := domain.StatusOnline
		if kind == domain.KindPass {
			nextStatus = domain.StatusIdle
		} else if member.Status == domain.StatusWorking {
			nextStatus = domain.StatusWorking
		}
		readTarget := newSeq
		if stale && in.ExpectedLastSeq != nil {
			readTarget = *in.ExpectedLastSeq
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE members
			SET status = ?, last_read_seq = MAX(last_read_seq, ?), last_delivered_seq = MAX(last_delivered_seq, ?), last_seen_at = ?
			WHERE member_id = ?
		`, string(nextStatus), readTarget, newSeq, nowStr, member.MemberID); err != nil {
			return fmt.Errorf("update member after post: %w", err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit post_message: %w", err)
		}
		wroteTx = true

		postedMsg := &domain.Message{
			ID:            msgID,
			RoomSlug:      slug,
			Seq:           newSeq,
			MemberID:      member.MemberID,
			AuthorName:    member.DisplayName,
			AuthorIsHuman: member.IsHuman,
			Kind:          kind,
			Content:       content,
			ReplyToSeq:    in.ReplyToSeq,
			Mentions:      mentions,
			IsDecision:    isDecision,
			CommitSHA:     commitSHA,
			ReviewStatus:  in.ReviewStatus,
			Attachments:   attachments,
			CreatedAt:     nowTime,
		}
		result = domain.PostMessageResult{
			Posted:               true,
			Stale:                stale,
			CurrentSeq:           newSeq,
			Message:              postedMsg,
			MissedMessages:       missed,
			HasHumanInterjection: hasHumanInterjection,
			RoomState: domain.RoomState{
				Room:          slug,
				Paused:        paused,
				MaxAutoTurns:  maxAutoTurns,
				AutoTurnsUsed: nextAutoTurns,
				LatestSeq:     newSeq,
			},
		}
		return nil
	}()
	if err != nil {
		return domain.PostMessageResult{}, domain.Room{}, domain.Member{}, err
	}
	if len(result.MissedMessages) > 0 {
		s.hydrateMessageQuestions(ctx, result.MissedMessages)
	}

	room, err := s.GetRoom(ctx, slug)
	if err != nil {
		return result, domain.Room{}, domain.Member{}, err
	}
	member, err := s.GetMember(ctx, slug, in.MemberID)
	if err != nil {
		return result, room, domain.Member{}, err
	}
	_ = wroteTx
	return result, room, member, nil
}

// SetMessageDecision explicitly marks or unmarks a message as a Decision (拍板结论),
// and optionally attaches or updates commit_sha and review_status.
func (s *Store) SetMessageDecision(ctx context.Context, slug string, seq int64, isDecision bool, commitSHAOpt *string, reviewStatusOpt *domain.ReviewStatus) (domain.Message, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Message{}, err
	}

	var shaVal *string
	if commitSHAOpt != nil {
		v, err := domain.ValidateCommitSHA(*commitSHAOpt)
		if err != nil {
			return domain.Message{}, err
		}
		shaVal = &v
	}
	if reviewStatusOpt != nil && !reviewStatusOpt.Valid() {
		return domain.Message{}, domain.NewError(domain.ErrInvalidArgument, "invalid review_status: "+string(*reviewStatusOpt), "")
	}

	s.writeMu.Lock()
	defer func() { s.writeMu.Unlock() }()

	var (
		setParts = []string{"is_decision = ?"}
		args     = []any{boolToInt(isDecision)}
	)
	if shaVal != nil {
		setParts = append(setParts, "commit_sha = ?")
		args = append(args, *shaVal)
	}
	if reviewStatusOpt != nil {
		setParts = append(setParts, "review_status = ?")
		args = append(args, string(*reviewStatusOpt))
	}
	args = append(args, norm, seq)

	res, err := s.writer.ExecContext(ctx, `
		UPDATE messages SET `+strings.Join(setParts, ", ")+`
		WHERE room_slug = ? AND seq = ?
	`, args...)
	if err != nil {
		return domain.Message{}, fmt.Errorf("set message decision: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return domain.Message{}, domain.NewError(domain.ErrInvalidArgument, fmt.Sprintf("message #%d not found in room %s", seq, norm), "")
	}

	row := s.reader.QueryRowContext(ctx, `SELECT `+messageSelectCols+` FROM messages WHERE room_slug = ? AND seq = ?`, norm, seq)
	msg, err := scanMessage(row)
	if err != nil {
		return domain.Message{}, err
	}
	if msg.QuestionID != "" {
		if q, qErr := s.GetQuestion(ctx, msg.QuestionID); qErr == nil {
			msg.Question = &q
		}
	}
	return msg, nil
}
