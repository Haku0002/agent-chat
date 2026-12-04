package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
)

const memberSelectCols = `
	member_id, room_slug, agent_id, display_name, is_human, role, client_type,
	conversation_ref, workspace, status, muted, auto_wake, removed, last_read_seq, last_delivered_seq,
	mcp_session_id, joined_at, last_seen_at
`

func scanMember(sc scanner) (domain.Member, error) {
	var (
		m          domain.Member
		isHuman    int
		status     string
		muted      int
		autoWake   int
		removed    int
		joinedAt   string
		lastSeenAt string
	)
	err := sc.Scan(
		&m.MemberID,
		&m.RoomSlug,
		&m.AgentID,
		&m.DisplayName,
		&isHuman,
		&m.Role,
		&m.ClientType,
		&m.ConversationRef,
		&m.Workspace,
		&status,
		&muted,
		&autoWake,
		&removed,
		&m.LastReadSeq,
		&m.LastDeliveredSeq,
		&m.MCPSessionID,
		&joinedAt,
		&lastSeenAt,
	)
	if err != nil {
		return domain.Member{}, err
	}
	m.IsHuman = isHuman == 1
	m.Status = domain.MemberStatus(status)
	m.Muted = muted == 1
	m.AutoWake = autoWake == 1
	m.Removed = removed == 1
	m.JoinedAt = parseTime(joinedAt)
	m.LastSeenAt = parseTime(lastSeenAt)
	return m, nil
}

func (s *Store) ListMembers(ctx context.Context, slug string, includeRemoved bool) ([]domain.Member, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return nil, err
	}
	query := `SELECT ` + memberSelectCols + ` FROM members WHERE room_slug = ?`
	if !includeRemoved {
		query += ` AND removed = 0`
	}
	query += ` ORDER BY is_human DESC, CASE status WHEN 'listening' THEN 0 WHEN 'working' THEN 1 WHEN 'thinking' THEN 2 WHEN 'online' THEN 3 WHEN 'idle' THEN 4 ELSE 5 END, joined_at ASC`

	rows, err := s.reader.QueryContext(ctx, query, norm)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	defer rows.Close()

	members := make([]domain.Member, 0)
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, fmt.Errorf("scan member: %w", err)
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

func (s *Store) GetMember(ctx context.Context, slug, memberID string) (domain.Member, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, err
	}
	row := s.reader.QueryRowContext(ctx, `SELECT `+memberSelectCols+` FROM members WHERE room_slug = ? AND member_id = ?`, norm, memberID)
	m, err := scanMember(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Member{}, domain.NewError(domain.ErrMemberNotFound, "member not found in room", "Call join_room first to obtain a valid member_id.")
	}
	if err != nil {
		return domain.Member{}, fmt.Errorf("get member: %w", err)
	}
	return m, nil
}

// ListMembersByConversationRef returns all non-removed AI members across all rooms bound to conversationRef.
func (s *Store) ListMembersByConversationRef(ctx context.Context, conversationRef string) ([]domain.Member, error) {
	ref := strings.TrimSpace(conversationRef)
	if ref == "" {
		return nil, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT `+memberSelectCols+`
		FROM members
		WHERE removed = 0 AND is_human = 0 AND LOWER(conversation_ref) = LOWER(?)
	`, ref)
	if err != nil {
		return nil, fmt.Errorf("list members by conversation_ref: %w", err)
	}
	defer rows.Close()

	out := make([]domain.Member, 0)
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, fmt.Errorf("scan sibling member: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// HasRebindableMember reports whether JoinRoom for this input would rebind an existing
// non-removed member or pre-invited seat in the target room rather than creating a brand-new member.
func (s *Store) HasRebindableMember(ctx context.Context, slug string, in domain.JoinRoomInput) (bool, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return false, err
	}
	if in.IsHuman {
		return true, nil
	}
	var existingID string
	if in.MemberID != "" {
		_ = s.reader.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND member_id = ? AND removed = 0`, norm, in.MemberID).Scan(&existingID)
		if existingID != "" {
			return true, nil
		}
	}
	agentID := domain.NormalizeAgentID(strings.TrimSpace(in.AgentName))
	convRef := strings.TrimSpace(in.ConversationRef)
	if convRef != "" {
		_ = s.reader.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND is_human = 0 AND conversation_ref = ? AND removed = 0 LIMIT 1`, norm, convRef).Scan(&existingID)
		if existingID != "" {
			return true, nil
		}
	}
	if in.MCPSessionID != "" && agentID != "" {
		_ = s.reader.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND agent_id = ? AND mcp_session_id = ? AND removed = 0 LIMIT 1`, norm, agentID, in.MCPSessionID).Scan(&existingID)
		if existingID != "" {
			return true, nil
		}
	}
	if agentID != "" {
		_ = s.reader.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND agent_id = ? AND status = 'offline' AND conversation_ref = '' AND mcp_session_id = '' AND removed = 0 LIMIT 1`, norm, agentID).Scan(&existingID)
		if existingID != "" {
			return true, nil
		}
	}
	return false, nil
}

// JoinRoom registers or rebinds an AI or human participant into a room and returns
// the room state, active roster, and recent messages.
func (s *Store) JoinRoom(ctx context.Context, in domain.JoinRoomInput) (domain.JoinRoomResult, error) {
	slug, err := domain.ValidateSlug(in.Room)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	displayName, err := domain.ValidateDisplayName(in.AgentName)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	role, err := domain.ValidateRole(in.Role)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	convRef, err := domain.ValidateShortMeta("conversation_ref", in.ConversationRef, 200)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	workspace, err := domain.ValidateShortMeta("workspace", in.Workspace, 512)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	clientType := domain.NormalizeClientType(in.ClientType)
	if in.IsHuman && clientType == "unknown" {
		clientType = "web"
	}
	agentID := domain.NormalizeAgentID(displayName)
	if in.IsHuman {
		agentID = "human"
	}
	ctxLimit := domain.ClampJoinContext(in.ContextLimit)

	s.writeMu.Lock()
	var (
		memberID            string
		prevLastReadSeq     int64
		reboundExistingUser bool
	)
	now := formatTime(time.Now().UTC())

	err = func() error {
		defer s.writeMu.Unlock()

		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin join tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		var latestSeq int64
		err = tx.QueryRowContext(ctx, `SELECT latest_seq FROM rooms WHERE slug = ?`, slug).Scan(&latestSeq)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewError(domain.ErrRoomNotFound, "room not found: "+slug, "Call list_rooms or create_room first.")
		}
		if err != nil {
			return fmt.Errorf("check room: %w", err)
		}

		// Try rebinding existing non-removed member cleanly.
		var existingID string
		var preserveExistingName bool
		if in.MemberID != "" {
			_ = tx.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND member_id = ? AND removed = 0`, slug, in.MemberID).Scan(&existingID)
			if existingID != "" && !in.IsHuman {
				preserveExistingName = true
			}
		}
		if existingID == "" && in.IsHuman {
			_ = tx.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND is_human = 1 AND removed = 0 LIMIT 1`, slug).Scan(&existingID)
		}
		if existingID == "" && !in.IsHuman && convRef != "" {
			_ = tx.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND agent_id = ? AND conversation_ref = ? AND removed = 0 LIMIT 1`, slug, agentID, convRef).Scan(&existingID)
		}
		if existingID == "" && !in.IsHuman && convRef != "" {
			// Fallback: rebind the same conversation_ref even if renamed via update_member / Web UI,
			// preserving the existing custom display_name and agent_id instead of duplicating the member.
			_ = tx.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND is_human = 0 AND conversation_ref = ? AND removed = 0 ORDER BY last_seen_at DESC LIMIT 1`, slug, convRef).Scan(&existingID)
			if existingID != "" {
				preserveExistingName = true
			}
		}
		if existingID == "" && !in.IsHuman && in.MCPSessionID != "" {
			_ = tx.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND agent_id = ? AND mcp_session_id = ? AND removed = 0 LIMIT 1`, slug, agentID, in.MCPSessionID).Scan(&existingID)
		}
		if existingID == "" && !in.IsHuman {
			// Take over an unjoined pre-invited seat with matching agent_id.
			_ = tx.QueryRowContext(ctx, `SELECT member_id FROM members WHERE room_slug = ? AND agent_id = ? AND status = 'offline' AND conversation_ref = '' AND mcp_session_id = '' AND removed = 0 LIMIT 1`, slug, agentID).Scan(&existingID)
		}

		if existingID != "" {
			memberID = existingID
			reboundExistingUser = true
			_ = tx.QueryRowContext(ctx, `SELECT last_read_seq FROM members WHERE member_id = ?`, memberID).Scan(&prevLastReadSeq)
			keepName := boolToInt(preserveExistingName)
			if _, err := tx.ExecContext(ctx, `
				UPDATE members
				SET agent_id = CASE WHEN ? = 1 AND agent_id != '' THEN agent_id ELSE ? END,
				    display_name = CASE WHEN ? = 1 AND display_name != '' THEN display_name WHEN ? != '' THEN ? ELSE display_name END,
				    role = CASE WHEN ? != '' THEN ? ELSE role END,
				    client_type = CASE WHEN ? != 'unknown' THEN ? ELSE client_type END,
				    conversation_ref = CASE WHEN ? != '' THEN ? ELSE conversation_ref END,
				    workspace = CASE WHEN ? != '' THEN ? ELSE workspace END,
				    auto_wake = CASE WHEN ? = 1 THEN 1 ELSE auto_wake END,
				    status = 'online',
				    mcp_session_id = CASE WHEN ? != '' THEN ? ELSE mcp_session_id END,
				    last_seen_at = ?
				WHERE member_id = ?
			`, keepName, agentID, keepName, displayName, displayName, role, role, clientType, clientType, convRef, convRef, workspace, workspace, boolToInt(in.AutoWake && !in.IsHuman), in.MCPSessionID, in.MCPSessionID, now, memberID); err != nil {
				return fmt.Errorf("rebind member: %w", err)
			}
		} else {
			prevLastReadSeq = latestSeq
			if in.IsHuman {
				memberID = "human_" + slug
			} else {
				memberID = domain.NewID("mem")
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO members (
					member_id, room_slug, agent_id, display_name, is_human, role, client_type,
					conversation_ref, workspace, status, muted, auto_wake, removed, last_read_seq, last_delivered_seq,
					mcp_session_id, joined_at, last_seen_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'online', 0, ?, 0, ?, ?, ?, ?, ?)
			`, memberID, slug, agentID, displayName, boolToInt(in.IsHuman), role, clientType,
				convRef, workspace, boolToInt(in.AutoWake && !in.IsHuman), latestSeq, latestSeq, in.MCPSessionID, now, now); err != nil {
				return fmt.Errorf("insert member: %w", err)
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE rooms SET updated_at = ? WHERE slug = ?`, now, slug); err != nil {
			return fmt.Errorf("touch room: %w", err)
		}

		return tx.Commit()
	}()
	if err != nil {
		return domain.JoinRoomResult{}, err
	}

	member, err := s.GetMember(ctx, slug, memberID)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	room, err := s.GetRoom(ctx, slug)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	members, err := s.ListMembers(ctx, slug, false)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	recent, err := s.ReadRecentMessages(ctx, slug, ctxLimit)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}

	unreadMsgs := make([]domain.Message, 0)
	var hasMoreUnread bool
	if reboundExistingUser && room.LatestSeq > prevLastReadSeq {
		unreadRes, uErr := s.ReadMessages(ctx, domain.ReadMessagesInput{
			Room:     slug,
			AfterSeq: prevLastReadSeq,
			Limit:    domain.MaxJoinContext,
		})
		if uErr == nil {
			unreadMsgs = unreadRes.Messages
			hasMoreUnread = unreadRes.HasMore
		}
	}

	return domain.JoinRoomResult{
		Member:              member,
		Room:                room,
		Members:             members,
		RecentMessages:      recent,
		PreviousLastReadSeq: prevLastReadSeq,
		UnreadCount:         len(unreadMsgs),
		UnreadMessages:      unreadMsgs,
		HasMoreUnread:       hasMoreUnread,
		EtiquetteHint:       domain.EtiquetteHint,
	}, nil
}

// EnsureHumanMember returns the room's human participant, creating it lazily if needed.
func (s *Store) EnsureHumanMember(ctx context.Context, slug, displayName string) (domain.Member, error) {
	if strings.TrimSpace(displayName) == "" {
		displayName = "Human"
	}
	res, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:       slug,
		AgentName:  displayName,
		Role:       "human",
		ClientType: "web",
		IsHuman:    true,
	})
	if err != nil {
		return domain.Member{}, err
	}
	return res.Member, nil
}

func (s *Store) LeaveRoom(ctx context.Context, slug, memberID string) (domain.Member, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, err
	}

	s.writeMu.Lock()
	now := formatTime(time.Now().UTC())
	res, err := s.writer.ExecContext(ctx, `
		UPDATE members
		SET status = 'offline', mcp_session_id = '', last_seen_at = ?
		WHERE room_slug = ? AND member_id = ? AND removed = 0
	`, now, norm, memberID)
	s.writeMu.Unlock()
	if err != nil {
		return domain.Member{}, fmt.Errorf("leave room: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return domain.Member{}, domain.NewError(domain.ErrMemberNotFound, "member not found in room", "")
	}
	return s.GetMember(ctx, norm, memberID)
}

func (s *Store) UpdateMember(ctx context.Context, slug, memberID string, in domain.UpdateMemberInput) (domain.Member, domain.RoomEventKind, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, "", err
	}

	s.writeMu.Lock()
	var event domain.RoomEventKind
	err = func() error {
		defer s.writeMu.Unlock()

		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin update member tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		var (
			agentID         string
			displayName     string
			isHumanInt      int
			role            string
			clientType      string
			conversationRef string
			workspace       string
			mutedInt        int
			autoWakeInt     int
			removedInt      int
		)
		err = tx.QueryRowContext(ctx, `
			SELECT agent_id, display_name, is_human, role, client_type, conversation_ref, workspace, muted, auto_wake, removed
			FROM members WHERE room_slug = ? AND member_id = ?
		`, norm, memberID).Scan(&agentID, &displayName, &isHumanInt, &role, &clientType, &conversationRef, &workspace, &mutedInt, &autoWakeInt, &removedInt)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewError(domain.ErrMemberNotFound, "member not found in room", "")
		}
		if err != nil {
			return fmt.Errorf("load member: %w", err)
		}
		if removedInt == 1 {
			return domain.NewError(domain.ErrMemberRemoved, "member has been removed from room", "")
		}

		wasMuted := mutedInt == 1
		newMuted := wasMuted
		newAutoWake := autoWakeInt == 1

		if in.DisplayName != nil {
			v, err := domain.ValidateDisplayName(*in.DisplayName)
			if err != nil {
				return err
			}
			displayName = v
			if isHumanInt == 0 {
				agentID = domain.NormalizeAgentID(v)
			}
		}
		if in.Role != nil {
			v, err := domain.ValidateRole(*in.Role)
			if err != nil {
				return err
			}
			role = v
		}
		if in.ClientType != nil {
			clientType = domain.NormalizeClientType(*in.ClientType)
		}
		if in.ConversationRef != nil {
			v, err := domain.ValidateShortMeta("conversation_ref", *in.ConversationRef, 200)
			if err != nil {
				return err
			}
			conversationRef = v
		}
		if in.Workspace != nil {
			v, err := domain.ValidateShortMeta("workspace", *in.Workspace, 512)
			if err != nil {
				return err
			}
			workspace = v
		}
		if in.Muted != nil {
			if isHumanInt == 1 && *in.Muted {
				return domain.NewError(domain.ErrInvalidArgument, "cannot mute the human room owner", "")
			}
			newMuted = *in.Muted
			if newMuted && !wasMuted {
				event = domain.RoomEventMuted
			} else if !newMuted && wasMuted {
				event = domain.RoomEventUnmuted
			}
		}
		if in.AutoWake != nil {
			if isHumanInt == 1 && *in.AutoWake {
				return domain.NewError(domain.ErrInvalidArgument, "auto_wake only applies to AI members", "")
			}
			newAutoWake = *in.AutoWake
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE members
			SET agent_id = ?, display_name = ?, role = ?, client_type = ?, conversation_ref = ?, workspace = ?, muted = ?, auto_wake = ?
			WHERE room_slug = ? AND member_id = ?
		`, agentID, displayName, role, clientType, conversationRef, workspace, boolToInt(newMuted), boolToInt(newAutoWake), norm, memberID); err != nil {
			return fmt.Errorf("update member: %w", err)
		}
		return tx.Commit()
	}()
	if err != nil {
		return domain.Member{}, "", err
	}

	m, err := s.GetMember(ctx, norm, memberID)
	return m, event, err
}

// InviteMember pre-registers or finds a target AI member seat in a room so it can be mentioned
// immediately and claimed when the invited conversation or spawned CLI joins.
func (s *Store) InviteMember(ctx context.Context, slug, agentName, role, clientType, workspace string) (domain.Member, bool, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, false, err
	}
	displayName, err := domain.ValidateDisplayName(agentName)
	if err != nil {
		return domain.Member{}, false, err
	}
	normRole, err := domain.ValidateRole(role)
	if err != nil {
		return domain.Member{}, false, err
	}
	normWS, err := domain.ValidateShortMeta("workspace", workspace, 512)
	if err != nil {
		return domain.Member{}, false, err
	}
	normClient := domain.NormalizeClientType(clientType)
	agentID := domain.NormalizeAgentID(displayName)

	s.writeMu.Lock()
	var (
		memberID string
		created  bool
	)
	now := formatTime(time.Now().UTC())
	err = func() error {
		defer s.writeMu.Unlock()

		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin invite tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		var latestSeq int64
		err = tx.QueryRowContext(ctx, `SELECT latest_seq FROM rooms WHERE slug = ?`, norm).Scan(&latestSeq)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewError(domain.ErrRoomNotFound, "room not found: "+norm, "")
		}
		if err != nil {
			return err
		}

		err = tx.QueryRowContext(ctx, `
			SELECT member_id FROM members
			WHERE room_slug = ? AND agent_id = ? AND removed = 0
			ORDER BY CASE status WHEN 'offline' THEN 1 ELSE 0 END ASC, joined_at ASC LIMIT 1
		`, norm, agentID).Scan(&memberID)
		if err == nil && memberID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE members
				SET role = CASE WHEN ? != '' THEN ? ELSE role END,
				    client_type = CASE WHEN ? != 'unknown' THEN ? ELSE client_type END,
				    workspace = CASE WHEN ? != '' THEN ? ELSE workspace END
				WHERE member_id = ?
			`, normRole, normRole, normClient, normClient, normWS, normWS, memberID); err != nil {
				return err
			}
			return tx.Commit()
		}

		created = true
		memberID = domain.NewID("mem")
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO members (
				member_id, room_slug, agent_id, display_name, is_human, role, client_type,
				conversation_ref, workspace, status, muted, removed, last_read_seq, last_delivered_seq,
				mcp_session_id, joined_at, last_seen_at
			) VALUES (?, ?, ?, ?, 0, ?, ?, '', ?, 'offline', 0, 0, ?, ?, '', ?, ?)
		`, memberID, norm, agentID, displayName, normRole, normClient, normWS, latestSeq, latestSeq, now, now); err != nil {
			return fmt.Errorf("insert invited member: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rooms SET updated_at = ? WHERE slug = ?`, now, norm); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		return domain.Member{}, false, err
	}
	m, err := s.GetMember(ctx, norm, memberID)
	return m, created, err
}

func (s *Store) RemoveMember(ctx context.Context, slug, memberID string) (domain.Member, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, err
	}
	s.writeMu.Lock()
	now := formatTime(time.Now().UTC())
	res, err := s.writer.ExecContext(ctx, `
		UPDATE members
		SET removed = 1, status = 'offline', mcp_session_id = '', last_seen_at = ?
		WHERE room_slug = ? AND member_id = ? AND is_human = 0 AND removed = 0
	`, now, norm, memberID)
	s.writeMu.Unlock()
	if err != nil {
		return domain.Member{}, fmt.Errorf("remove member: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return domain.Member{}, domain.NewError(domain.ErrMemberNotFound, "active AI member not found in room", "")
	}
	return s.GetMember(ctx, norm, memberID)
}

func (s *Store) SetMemberStatus(ctx context.Context, slug, memberID string, status domain.MemberStatus, onlyIfCurrent ...domain.MemberStatus) (domain.Member, bool, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, false, err
	}
	if !status.Valid() {
		return domain.Member{}, false, domain.NewError(domain.ErrInvalidArgument, "invalid status: "+string(status), "Valid statuses: online, listening, thinking, idle")
	}

	s.writeMu.Lock()
	now := formatTime(time.Now().UTC())
	var (
		changed bool
		prev    string
		removed int
	)
	err = func() error {
		defer s.writeMu.Unlock()
		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		err = tx.QueryRowContext(ctx, `SELECT status, removed FROM members WHERE room_slug = ? AND member_id = ?`, norm, memberID).Scan(&prev, &removed)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewError(domain.ErrMemberNotFound, "member not found in room", "Call join_room first.")
		}
		if err != nil {
			return err
		}
		if removed == 1 {
			return domain.NewError(domain.ErrMemberRemoved, "member has been removed from room", "Re-join the room if permitted.")
		}

		if len(onlyIfCurrent) > 0 {
			match := false
			for _, allowed := range onlyIfCurrent {
				if domain.MemberStatus(prev) == allowed {
					match = true
					break
				}
			}
			if !match {
				_, _ = tx.ExecContext(ctx, `UPDATE members SET last_seen_at = ? WHERE member_id = ?`, now, memberID)
				return tx.Commit()
			}
		}

		changed = prev != string(status)
		if status == domain.StatusOffline {
			if _, err := tx.ExecContext(ctx, `UPDATE members SET status = ?, mcp_session_id = '', last_seen_at = ? WHERE member_id = ?`, string(status), now, memberID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE members SET status = ?, last_seen_at = ? WHERE member_id = ?`, string(status), now, memberID); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		return domain.Member{}, false, err
	}
	m, err := s.GetMember(ctx, norm, memberID)
	return m, changed, err
}

// TouchMember renews a non-removed member's heartbeat timestamp (and optionally rebinds
// mcp_session_id or revives an offline member back to online when tool calls like
// read_messages(member_id=...) prove the caller is still active).
func (s *Store) TouchMember(ctx context.Context, slug, memberID, sessionID string) (domain.Member, bool, error) {
	return s.touchMemberLocked(ctx, slug, memberID, sessionID, true)
}

// BindMCPSessionIfOnline records the active MCP session ID for an already-online member
// without reviving a member that has transitioned offline.
func (s *Store) BindMCPSessionIfOnline(ctx context.Context, slug, memberID, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	_, _, err := s.touchMemberLocked(ctx, slug, memberID, sessionID, false)
	return err
}

func (s *Store) touchMemberLocked(ctx context.Context, slug, memberID, sessionID string, reviveOffline bool) (domain.Member, bool, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, false, err
	}
	if strings.TrimSpace(memberID) == "" {
		return domain.Member{}, false, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	row := s.writer.QueryRowContext(ctx, `SELECT `+memberSelectCols+` FROM members WHERE room_slug = ? AND member_id = ?`, norm, memberID)
	m, err := scanMember(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Member{}, false, domain.NewError(domain.ErrMemberNotFound, "member not found in room", "Call join_room first to obtain a valid member_id.")
	}
	if err != nil {
		return domain.Member{}, false, fmt.Errorf("get member in touch: %w", err)
	}
	if m.Removed || m.IsHuman {
		return m, false, nil
	}
	if m.Status == domain.StatusOffline && !reviveOffline {
		return m, false, nil
	}

	nowTime := time.Now().UTC()
	needSessionUpdate := sessionID != "" && m.MCPSessionID != sessionID
	if m.Status != domain.StatusOffline && !needSessionUpdate && nowTime.Sub(m.LastSeenAt) < 15*time.Second {
		return m, false, nil
	}

	now := formatTime(nowTime)
	nextStatus := m.Status
	statusChanged := false
	if m.Status == domain.StatusOffline {
		nextStatus = domain.StatusOnline
		statusChanged = true
	}
	nextSID := m.MCPSessionID
	if sessionID != "" {
		nextSID = sessionID
	}
	if _, err := s.writer.ExecContext(ctx, `
		UPDATE members
		SET status = ?, mcp_session_id = ?, last_seen_at = ?
		WHERE room_slug = ? AND member_id = ? AND removed = 0
	`, string(nextStatus), nextSID, now, norm, memberID); err != nil {
		return domain.Member{}, false, fmt.Errorf("touch member: %w", err)
	}
	m.Status = nextStatus
	m.MCPSessionID = nextSID
	m.LastSeenAt = nowTime
	return m, statusChanged, nil
}

// MarkRead advances last_read_seq (and guarantees last_delivered_seq >= last_read_seq).
func (s *Store) MarkRead(ctx context.Context, slug, memberID string, lastReadSeq int64) (domain.Member, error) {
	return s.advanceMemberCursors(ctx, slug, memberID, lastReadSeq, true)
}

// MarkDelivered advances last_delivered_seq for a waiter/listener without changing last_read_seq.
func (s *Store) MarkDelivered(ctx context.Context, slug, memberID string, lastDeliveredSeq int64) (domain.Member, error) {
	return s.advanceMemberCursors(ctx, slug, memberID, lastDeliveredSeq, false)
}

func (s *Store) advanceMemberCursors(ctx context.Context, slug, memberID string, seq int64, advanceRead bool) (domain.Member, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, err
	}
	if seq < 0 {
		field := "last_delivered_seq"
		if advanceRead {
			field = "last_read_seq"
		}
		return domain.Member{}, domain.NewError(domain.ErrInvalidArgument, field+" must be >= 0", "")
	}

	s.writeMu.Lock()
	now := formatTime(time.Now().UTC())
	err = func() error {
		defer s.writeMu.Unlock()
		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		var removed int
		var curRead, curDelivered int64
		err = tx.QueryRowContext(ctx, `
			SELECT removed, last_read_seq, last_delivered_seq
			FROM members WHERE room_slug = ? AND member_id = ?
		`, norm, memberID).Scan(&removed, &curRead, &curDelivered)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewError(domain.ErrMemberNotFound, "member not found in room", "")
		}
		if err != nil {
			return err
		}
		if removed == 1 {
			return domain.NewError(domain.ErrMemberRemoved, "member has been removed from room", "")
		}

		var latestSeq int64
		if err := tx.QueryRowContext(ctx, `SELECT latest_seq FROM rooms WHERE slug = ?`, norm).Scan(&latestSeq); err != nil {
			return err
		}
		clamped := seq
		if clamped > latestSeq {
			clamped = latestSeq
		}

		targetRead := curRead
		targetDelivered := curDelivered
		if advanceRead {
			if clamped > targetRead {
				targetRead = clamped
			}
			if targetRead > targetDelivered {
				targetDelivered = targetRead
			}
		} else {
			if clamped > targetDelivered {
				targetDelivered = clamped
			}
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE members
			SET last_read_seq = ?, last_delivered_seq = ?, last_seen_at = ?
			WHERE member_id = ?
		`, targetRead, targetDelivered, now, memberID); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		return domain.Member{}, err
	}
	return s.GetMember(ctx, norm, memberID)
}

// DisconnectMCPSession transitions all active members tied to an MCP session to offline.
func (s *Store) DisconnectMCPSession(ctx context.Context, sessionID string) ([]domain.Member, error) {
	if sessionID == "" {
		return nil, nil
	}

	s.writeMu.Lock()
	var affected []domain.Member
	err := func() error {
		defer s.writeMu.Unlock()

		rows, err := s.writer.QueryContext(ctx, `
			SELECT `+memberSelectCols+` FROM members
			WHERE mcp_session_id = ? AND removed = 0 AND is_human = 0
		`, sessionID)
		if err != nil {
			return err
		}
		for rows.Next() {
			m, err := scanMember(rows)
			if err != nil {
				rows.Close()
				return err
			}
			affected = append(affected, m)
		}
		rows.Close()
		if len(affected) == 0 {
			return nil
		}

		now := formatTime(time.Now().UTC())
		if _, err := s.writer.ExecContext(ctx, `
			UPDATE members SET status = 'offline', mcp_session_id = '', last_seen_at = ?
			WHERE mcp_session_id = ? AND removed = 0 AND is_human = 0
		`, now, sessionID); err != nil {
			return err
		}
		for i := range affected {
			affected[i].Status = domain.StatusOffline
			affected[i].MCPSessionID = ""
		}
		return nil
	}()
	return affected, err
}

// ReapStaleMembers degrades silent AI members (not currently holding active waiters).
// Members backed by an active MCP session/bridge pipe never drop to offline while connected,
// and explicit working status stays active for an extended window while coding or running tests.
func (s *Store) ReapStaleMembers(ctx context.Context, activeWaiters, activeSessions map[string]bool, idleAfter, offlineAfter time.Duration) ([]domain.Member, error) {
	now := time.Now().UTC()
	idleCutoff := now.Add(-idleAfter)
	offlineCutoff := now.Add(-offlineAfter)
	sessionWorkingTimeout := offlineAfter * 3
	if sessionWorkingTimeout < 15*time.Minute {
		sessionWorkingTimeout = 15 * time.Minute
	}
	sessionWorkingCutoff := now.Add(-sessionWorkingTimeout)
	noSessionWorkingTimeout := offlineAfter / 2
	if idleAfter*3 > noSessionWorkingTimeout {
		noSessionWorkingTimeout = idleAfter * 3
	}
	noSessionWorkingCutoff := now.Add(-noSessionWorkingTimeout)

	s.writeMu.Lock()
	var changed []domain.Member
	err := func() error {
		defer s.writeMu.Unlock()

		rows, err := s.writer.QueryContext(ctx, `
			SELECT `+memberSelectCols+` FROM members
			WHERE is_human = 0 AND removed = 0 AND status != 'offline'
		`)
		if err != nil {
			return err
		}
		var candidates []domain.Member
		for rows.Next() {
			m, err := scanMember(rows)
			if err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, m)
		}
		rows.Close()

		for _, m := range candidates {
			if activeWaiters[m.MemberID] {
				continue
			}
			sessionAlive := m.MCPSessionID != "" && activeSessions[m.MCPSessionID]
			var next domain.MemberStatus
			switch m.Status {
			case domain.StatusWorking:
				if sessionAlive {
					if m.LastSeenAt.Before(sessionWorkingCutoff) {
						next = domain.StatusIdle
					}
				} else if m.LastSeenAt.Before(offlineCutoff) {
					next = domain.StatusOffline
				} else if m.LastSeenAt.Before(noSessionWorkingCutoff) {
					next = domain.StatusIdle
				}
			case domain.StatusOnline, domain.StatusThinking, domain.StatusListening:
				if sessionAlive {
					if m.LastSeenAt.Before(idleCutoff) {
						next = domain.StatusIdle
					}
				} else if m.LastSeenAt.Before(offlineCutoff) {
					next = domain.StatusOffline
				} else if m.LastSeenAt.Before(idleCutoff) {
					next = domain.StatusIdle
				}
			case domain.StatusIdle:
				if !sessionAlive && m.LastSeenAt.Before(offlineCutoff) {
					next = domain.StatusOffline
				}
			}
			if next != "" && next != m.Status {
				if next == domain.StatusOffline {
					if _, err := s.writer.ExecContext(ctx, `UPDATE members SET status = ?, mcp_session_id = '' WHERE member_id = ?`, string(next), m.MemberID); err != nil {
						return err
					}
					m.MCPSessionID = ""
				} else {
					if _, err := s.writer.ExecContext(ctx, `UPDATE members SET status = ? WHERE member_id = ?`, string(next), m.MemberID); err != nil {
						return err
					}
				}
				m.Status = next
				changed = append(changed, m)
			}
		}
		return nil
	}()
	return changed, err
}

// EnterWait coalesces setting status='listening' and advancing last_delivered_seq into one write,
// skipping SQLite writes completely when already listening with a fresh heartbeat and delivered cursor.
// It never advances last_read_seq.
func (s *Store) EnterWait(ctx context.Context, slug, memberID string, afterSeq int64) (member domain.Member, statusChanged bool, activeChanged bool, err error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Member{}, false, false, err
	}
	if afterSeq < 0 {
		afterSeq = 0
	}

	s.writeMu.Lock()
	nowTime := time.Now().UTC()
	now := formatTime(nowTime)
	wrote := false

	err = func() error {
		defer s.writeMu.Unlock()
		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		var (
			prevStatus   string
			removed      int
			curDelivered int64
			lastSeenStr  string
		)
		err = tx.QueryRowContext(ctx, `
			SELECT status, removed, last_delivered_seq, last_seen_at
			FROM members WHERE room_slug = ? AND member_id = ?
		`, norm, memberID).Scan(&prevStatus, &removed, &curDelivered, &lastSeenStr)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewError(domain.ErrMemberNotFound, "member not found in room", "Call join_room first.")
		}
		if err != nil {
			return err
		}
		if removed == 1 {
			return domain.NewError(domain.ErrMemberRemoved, "member has been removed from room", "")
		}
		if prevStatus == string(domain.StatusOffline) {
			return domain.NewError(
				domain.ErrMemberOffline,
				"member is offline and monitoring is disconnected",
				"Call join_room, read_messages(member_id=...), or set_status(status='online') to come back online before waiting.",
			)
		}

		var latestSeq int64
		if err := tx.QueryRowContext(ctx, `SELECT latest_seq FROM rooms WHERE slug = ?`, norm).Scan(&latestSeq); err != nil {
			return err
		}
		targetDelivered := afterSeq
		if targetDelivered > latestSeq {
			targetDelivered = latestSeq
		}
		if targetDelivered < curDelivered {
			targetDelivered = curDelivered
		}

		lastSeen := parseTime(lastSeenStr)
		if prevStatus == string(domain.StatusListening) && targetDelivered == curDelivered && nowTime.Sub(lastSeen) < 15*time.Second {
			return nil
		}

		statusChanged = prevStatus != string(domain.StatusListening)
		activeChanged = !domain.MemberStatus(prevStatus).IsActive()
		if _, err := tx.ExecContext(ctx, `
			UPDATE members
			SET status = 'listening', last_delivered_seq = ?, last_seen_at = ?
			WHERE member_id = ?
		`, targetDelivered, now, memberID); err != nil {
			return err
		}
		wrote = true
		return tx.Commit()
	}()
	if err != nil {
		return domain.Member{}, false, false, err
	}
	m, err := s.GetMember(ctx, norm, memberID)
	if err != nil {
		return domain.Member{}, false, false, err
	}
	_ = wrote
	return m, statusChanged, activeChanged, nil
}

// RenameHumanMembers sets the human member's display name in the target room (creating it if needed)
// and updates any other rooms' existing human rows so their nickname stays consistent everywhere.
func (s *Store) RenameHumanMembers(ctx context.Context, slug, nickname string) (domain.Member, []domain.Member, error) {
	validName, err := domain.ValidateDisplayName(nickname)
	if err != nil {
		return domain.Member{}, nil, err
	}
	primary, err := s.EnsureHumanMember(ctx, slug, validName)
	if err != nil {
		return domain.Member{}, nil, err
	}

	s.writeMu.Lock()
	var updated []domain.Member
	err = func() error {
		defer s.writeMu.Unlock()
		rows, err := s.writer.QueryContext(ctx, `
			SELECT `+memberSelectCols+` FROM members
			WHERE is_human = 1 AND removed = 0 AND display_name != ?
		`, validName)
		if err != nil {
			return err
		}
		for rows.Next() {
			m, err := scanMember(rows)
			if err != nil {
				rows.Close()
				return err
			}
			m.DisplayName = validName
			updated = append(updated, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(updated) > 0 {
			now := formatTime(time.Now().UTC())
			if _, err := s.writer.ExecContext(ctx, `
				UPDATE members SET display_name = ?, last_seen_at = ?
				WHERE is_human = 1 AND removed = 0 AND display_name != ?
			`, validName, now, validName); err != nil {
				return err
			}
		}
		return nil
	}()
	if err != nil {
		return domain.Member{}, nil, err
	}
	return primary, updated, nil
}
