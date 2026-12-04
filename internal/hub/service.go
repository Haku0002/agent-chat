package hub

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/store"
)

// Service is the single state coordinator for AgentChat, orchestrating SQLite persistence,
// in-memory waiter wakeups, presence lifecycles, and live WebSocket broadcasts.
type Service struct {
	store  *store.Store
	broker *EventBroker

	mu      sync.RWMutex
	hubURL  string
	exePath string

	waiterMu     sync.Mutex
	waiterCounts map[string]int

	wakeMu         sync.Mutex
	wakeInFlight   map[string]bool
	wakePendingSeq map[string]int64
	wakeLastRun    map[string]time.Time
	wakeTimers     map[string]*time.Timer
	wakeDebounce   time.Duration
	wakeCooldown   time.Duration
	resumeRunner   ResumeRunner

	typingMu sync.Mutex
	typing   map[string]map[string]domain.TypingEvent

	sessionMu              sync.RWMutex
	activeSessionsProvider func() map[string]bool

	idleAfter    time.Duration
	offlineAfter time.Duration
}

func (s *Service) SetActiveSessionsProvider(fn func() map[string]bool) {
	s.sessionMu.Lock()
	s.activeSessionsProvider = fn
	s.sessionMu.Unlock()
}

func (s *Service) snapshotActiveSessions() map[string]bool {
	s.sessionMu.RLock()
	fn := s.activeSessionsProvider
	s.sessionMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn()
}

func (s *Service) SetRuntimeInfo(hubURL, exePath string) {
	s.mu.Lock()
	s.hubURL = hubURL
	s.exePath = exePath
	s.mu.Unlock()
}

type Option func(*Service)

func WithPresenceTimeouts(idleAfter, offlineAfter time.Duration) Option {
	return func(s *Service) {
		if idleAfter > 0 {
			s.idleAfter = idleAfter
		}
		if offlineAfter > 0 {
			s.offlineAfter = offlineAfter
		}
	}
}

func NewService(st *store.Store, opts ...Option) *Service {
	svc := &Service{
		store:          st,
		broker:         NewEventBroker(),
		waiterCounts:   make(map[string]int),
		wakeInFlight:   make(map[string]bool),
		wakePendingSeq: make(map[string]int64),
		wakeLastRun:    make(map[string]time.Time),
		wakeTimers:     make(map[string]*time.Timer),
		wakeDebounce:   4 * time.Second,
		wakeCooldown:   15 * time.Second,
		typing:         make(map[string]map[string]domain.TypingEvent),
		idleAfter:      3 * time.Minute,
		offlineAfter:   20 * time.Minute,
	}
	for _, o := range opts {
		o(svc)
	}
	return svc
}

func (s *Service) Broker() *EventBroker {
	return s.broker
}

// StartPresenceReaper periodically degrades silent AI members without active waiters to idle/offline.
func (s *Service) StartPresenceReaper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.reapOnce(ctx)
			}
		}
	}()
}

func (s *Service) reapOnce(ctx context.Context) {
	s.pruneExpiredTyping()
	active := s.snapshotActiveWaiters()
	sessions := s.snapshotActiveSessions()
	changed, err := s.store.ReapStaleMembers(ctx, active, sessions, s.idleAfter, s.offlineAfter)
	if err != nil || len(changed) == 0 {
		return
	}
	roomsTouched := make(map[string]struct{})
	for _, m := range changed {
		if m.Status == domain.StatusOffline {
			s.onMemberWentOffline(m)
		}
		s.emit("member.updated", m.RoomSlug, m)
		roomsTouched[m.RoomSlug] = struct{}{}
		if !m.Status.IsActive() {
			s.onMemberBecameIdle(ctx, m)
		}
	}
	for slug := range roomsTouched {
		if r, err := s.store.GetRoom(ctx, slug); err == nil {
			s.emit("room.updated", slug, r)
		}
	}
}

func (s *Service) enterWait(memberID string) int {
	s.waiterMu.Lock()
	defer s.waiterMu.Unlock()
	s.waiterCounts[memberID]++
	return s.waiterCounts[memberID]
}

func (s *Service) leaveWait(memberID string) int {
	s.waiterMu.Lock()
	defer s.waiterMu.Unlock()
	if s.waiterCounts[memberID] <= 1 {
		delete(s.waiterCounts, memberID)
		return 0
	}
	s.waiterCounts[memberID]--
	return s.waiterCounts[memberID]
}

func (s *Service) isWaiting(memberID string) bool {
	s.waiterMu.Lock()
	defer s.waiterMu.Unlock()
	return s.waiterCounts[memberID] > 0
}

func (s *Service) snapshotActiveWaiters() map[string]bool {
	s.waiterMu.Lock()
	defer s.waiterMu.Unlock()
	out := make(map[string]bool, len(s.waiterCounts))
	for id, c := range s.waiterCounts {
		if c > 0 {
			out[id] = true
		}
	}
	return out
}

func (s *Service) emit(evType, roomSlug string, payload any) {
	s.broker.Broadcast(domain.WSEvent{
		Type:     evType,
		RoomSlug: roomSlug,
		TS:       time.Now().UTC(),
		Payload:  payload,
	})
}

// --- Rooms ---

func (s *Service) ListRooms(ctx context.Context, includeArchived bool) ([]domain.Room, error) {
	return s.store.ListRooms(ctx, includeArchived)
}

func (s *Service) ListRoomsWithMatch(ctx context.Context, includeArchived bool, callerWorkspace string) (domain.ListRoomsResult, error) {
	rooms, err := s.store.ListRooms(ctx, includeArchived)
	if err != nil {
		return domain.ListRoomsResult{}, err
	}
	return domain.MatchRoomsForWorkspace(rooms, callerWorkspace), nil
}

func (s *Service) GetRoom(ctx context.Context, slug string) (domain.Room, error) {
	return s.store.GetRoom(ctx, slug)
}

func (s *Service) CreateRoom(ctx context.Context, in domain.CreateRoomInput) (domain.Room, error) {
	r, err := s.store.CreateRoom(ctx, in)
	if err != nil {
		return domain.Room{}, err
	}
	s.emit("room.created", r.Slug, r)
	return r, nil
}

func (s *Service) UpdateRoom(ctx context.Context, slug string, in domain.UpdateRoomInput) (domain.Room, error) {
	r, ev, err := s.store.UpdateRoom(ctx, slug, in)
	if err != nil {
		return domain.Room{}, err
	}
	s.emit("room.updated", r.Slug, r)
	if ev != "" {
		s.broker.NotifyRoom(r.Slug, WaitSignal{
			IsControl: true,
			Event:     ev,
		})
	}
	return r, nil
}

func (s *Service) DeleteRoom(ctx context.Context, slug string) error {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return err
	}
	if err := s.store.DeleteRoom(ctx, norm); err != nil {
		return err
	}
	s.emit("room.deleted", norm, map[string]string{"slug": norm})
	return nil
}

// --- Members & Presence ---

func summarizeRooms(rooms []domain.Room, excludeSlug string) []domain.RoomSummary {
	out := make([]domain.RoomSummary, 0, len(rooms))
	for _, r := range rooms {
		if r.Slug == excludeSlug {
			continue
		}
		out = append(out, domain.RoomSummary{
			Slug:       r.Slug,
			Title:      r.Title,
			Workspace:  r.Workspace,
			Workspaces: r.Workspaces,
		})
	}
	return out
}

func (s *Service) JoinRoom(ctx context.Context, in domain.JoinRoomInput) (domain.JoinRoomResult, error) {
	verifiedByCode := false
	if strings.TrimSpace(in.JoinCode) != "" {
		codeRoom, err := s.store.GetRoomByJoinCode(ctx, in.JoinCode)
		if err != nil {
			return domain.JoinRoomResult{}, err
		}
		if strings.TrimSpace(in.Room) != "" {
			normSlug, err := domain.ValidateSlug(in.Room)
			if err != nil {
				return domain.JoinRoomResult{}, err
			}
			if normSlug != codeRoom.Slug {
				de := domain.NewError(
					domain.ErrRoomMismatch,
					fmt.Sprintf("join_code %s belongs to #%s (%s), not #%s", codeRoom.JoinCode, codeRoom.Slug, codeRoom.Title, normSlug),
					fmt.Sprintf("Call join_room(room=%q, join_code=%q, ...) to enter the room matching this join code.", codeRoom.Slug, codeRoom.JoinCode),
				)
				de.Details = map[string]any{
					"target_room":    normSlug,
					"resolved_room":  codeRoom.Slug,
					"resolved_title": codeRoom.Title,
					"join_code":      codeRoom.JoinCode,
				}
				return domain.JoinRoomResult{}, de
			}
		} else {
			in.Room = codeRoom.Slug
		}
		verifiedByCode = true
	}

	if strings.TrimSpace(in.Room) == "" {
		return domain.JoinRoomResult{}, domain.NewError(
			domain.ErrInvalidArgument,
			"room or join_code is required",
			"Call list_rooms(workspace=...) first to find the matching room, or pass join_code from the Web UI.",
		)
	}

	targetRoom, err := s.store.GetRoom(ctx, in.Room)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	in.Room = targetRoom.Slug

	var (
		joinWarning      string
		otherActiveRooms []domain.RoomSummary
	)

	if !in.IsHuman && !in.Force && !verifiedByCode {
		rebinding, rErr := s.store.HasRebindableMember(ctx, targetRoom.Slug, in)
		if rErr != nil {
			return domain.JoinRoomResult{}, rErr
		}
		if !rebinding {
			activeRooms, lErr := s.store.ListRooms(ctx, false)
			if lErr != nil {
				return domain.JoinRoomResult{}, lErr
			}
			callerWS := strings.TrimSpace(in.Workspace)
			targetScore, _ := domain.ScoreRoomForWorkspace(targetRoom, callerWS)
			matchRes := domain.MatchRoomsForWorkspace(activeRooms, callerWS)
			allSummaries := summarizeRooms(activeRooms, "")
			otherSummaries := summarizeRooms(activeRooms, targetRoom.Slug)

			var recRoom *domain.Room
			if matchRes.RecommendedRoom != "" && matchRes.RecommendedRoom != targetRoom.Slug {
				for i := range activeRooms {
					if activeRooms[i].Slug == matchRes.RecommendedRoom {
						recRoom = &activeRooms[i]
						break
					}
				}
			}

			// Guard A: target room has an explicit bound workspace.
			if strings.TrimSpace(targetRoom.Workspace) != "" {
				if callerWS == "" {
					de := domain.NewError(
						domain.ErrRoomMismatch,
						fmt.Sprintf("room #%s (%s) is bound to workspace %q; pass your workspace path or join_code to enter", targetRoom.Slug, targetRoom.Title, targetRoom.Workspace),
						fmt.Sprintf("Pass workspace=%q, pass the room's join_code, or set force=true if you intentionally want to join #%s from another workspace.", targetRoom.Workspace, targetRoom.Slug),
					)
					de.Details = map[string]any{
						"target_room":      targetRoom.Slug,
						"target_title":     targetRoom.Title,
						"target_workspace": targetRoom.Workspace,
						"active_rooms":     allSummaries,
					}
					return domain.JoinRoomResult{}, de
				}
				if !domain.WorkspaceMatches(targetRoom.Workspace, callerWS) {
					hint := fmt.Sprintf("Pass the room's join_code or force=true if you intentionally want #%s from workspace %q.", targetRoom.Slug, callerWS)
					if recRoom != nil {
						hint = fmt.Sprintf("Call join_room(room=%q, workspace=%q, ...) to join matching room #%s (%s), or pass join_code / force=true to override.", recRoom.Slug, callerWS, recRoom.Slug, recRoom.Title)
					}
					de := domain.NewError(
						domain.ErrRoomMismatch,
						fmt.Sprintf("workspace %q does not match #%s (%s, bound to %q)", callerWS, targetRoom.Slug, targetRoom.Title, targetRoom.Workspace),
						hint,
					)
					details := map[string]any{
						"target_room":      targetRoom.Slug,
						"target_title":     targetRoom.Title,
						"target_workspace": targetRoom.Workspace,
						"caller_workspace": callerWS,
						"active_rooms":     allSummaries,
					}
					if recRoom != nil {
						details["recommended_room"] = recRoom.Slug
						details["recommended_title"] = recRoom.Title
						details["match_reason"] = matchRes.MatchReason
					}
					de.Details = details
					return domain.JoinRoomResult{}, de
				}
			}

			// Guard B: caller's workspace strongly matches a different active room while target room does not.
			if callerWS != "" && targetScore == 0 && recRoom != nil {
				recScore, recReason := domain.ScoreRoomForWorkspace(*recRoom, callerWS)
				if recScore >= 90 || (recScore >= 50 && (targetRoom.Slug == domain.DefaultRoomSlug || len(targetRoom.Workspaces) > 0)) {
					de := domain.NewError(
						domain.ErrRoomMismatch,
						fmt.Sprintf("wrong room? workspace %q matches #%s (%s) via %s, not #%s (%s)", callerWS, recRoom.Slug, recRoom.Title, recReason, targetRoom.Slug, targetRoom.Title),
						fmt.Sprintf("Call join_room(room=%q, workspace=%q, ...) to join the matching room, or pass join_code / force=true if you intentionally want #%s.", recRoom.Slug, callerWS, targetRoom.Slug),
					)
					de.Details = map[string]any{
						"target_room":       targetRoom.Slug,
						"target_title":      targetRoom.Title,
						"caller_workspace":  callerWS,
						"recommended_room":  recRoom.Slug,
						"recommended_title": recRoom.Title,
						"match_reason":      recReason,
						"active_rooms":      allSummaries,
					}
					return domain.JoinRoomResult{}, de
				}
			}

			// Guard C: soft warning when entering #general as a brand-new member while other active rooms exist and workspace did not match #general.
			if targetRoom.Slug == domain.DefaultRoomSlug && len(otherSummaries) > 0 && targetScore == 0 {
				otherNames := make([]string, 0, len(otherSummaries))
				for _, o := range otherSummaries {
					otherNames = append(otherNames, fmt.Sprintf("#%s (%s)", o.Slug, o.Title))
				}
				joinWarning = fmt.Sprintf(
					"Multiple active rooms exist (%s). Verify you intended #%s (%s) before introducing yourself; pass workspace or join_code on join_room to avoid entering the wrong room.",
					strings.Join(otherNames, ", "), targetRoom.Slug, targetRoom.Title,
				)
				otherActiveRooms = otherSummaries
			}
		}
	}

	if in.AutoWake && !in.IsHuman {
		if err := s.validateAutoWakeConfig(in.ClientType, in.ConversationRef); err != nil {
			return domain.JoinRoomResult{}, err
		}
	}

	res, err := s.store.JoinRoom(ctx, in)
	if err != nil {
		return domain.JoinRoomResult{}, err
	}
	res.JoinWarning = joinWarning
	res.OtherActiveRooms = otherActiveRooms
	s.emit("member.joined", res.Room.Slug, res.Member)
	s.emit("room.updated", res.Room.Slug, res.Room)
	return res, nil
}

func (s *Service) LeaveRoom(ctx context.Context, slug, memberID string) (domain.Member, error) {
	m, err := s.store.LeaveRoom(ctx, slug, memberID)
	if err != nil {
		return domain.Member{}, err
	}
	s.onMemberWentOffline(m)
	s.emit("member.updated", m.RoomSlug, m)
	if r, err := s.store.GetRoom(ctx, m.RoomSlug); err == nil {
		s.emit("room.updated", r.Slug, r)
	}
	s.onMemberBecameIdle(ctx, m)
	return m, nil
}

func (s *Service) WhoIsOnline(ctx context.Context, slug string) (domain.Room, []domain.Member, error) {
	room, err := s.store.GetRoom(ctx, slug)
	if err != nil {
		return domain.Room{}, nil, err
	}
	members, err := s.store.ListMembers(ctx, room.Slug, false)
	if err != nil {
		return domain.Room{}, nil, err
	}
	return room, members, nil
}

func (s *Service) UpdateMember(ctx context.Context, slug, memberID string, in domain.UpdateMemberInput) (domain.Member, error) {
	if in.AutoWake != nil && *in.AutoWake {
		cur, gErr := s.store.GetMember(ctx, slug, memberID)
		if gErr != nil {
			return domain.Member{}, gErr
		}
		effClient := cur.ClientType
		if in.ClientType != nil {
			effClient = domain.NormalizeClientType(*in.ClientType)
		}
		effRef := cur.ConversationRef
		if in.ConversationRef != nil {
			effRef = strings.TrimSpace(*in.ConversationRef)
		}
		if err := s.validateAutoWakeConfig(effClient, effRef); err != nil {
			return domain.Member{}, err
		}
	}
	m, ev, err := s.store.UpdateMember(ctx, slug, memberID, in)
	if err != nil {
		return domain.Member{}, err
	}
	s.emit("member.updated", m.RoomSlug, m)
	if ev != "" {
		s.broker.NotifyRoom(m.RoomSlug, WaitSignal{
			IsControl:      true,
			Event:          ev,
			TargetMemberID: m.MemberID,
		})
	}
	return m, nil
}

func (s *Service) RemoveMember(ctx context.Context, slug, memberID string) (domain.Member, error) {
	m, err := s.store.RemoveMember(ctx, slug, memberID)
	if err != nil {
		return domain.Member{}, err
	}
	s.ClearTyping(m.RoomSlug, m.MemberID)
	s.cancelMemberPendingWake(m.MemberID)
	s.emit("member.removed", m.RoomSlug, m)
	if r, err := s.store.GetRoom(ctx, m.RoomSlug); err == nil {
		s.emit("room.updated", r.Slug, r)
	}
	s.broker.NotifyRoom(m.RoomSlug, WaitSignal{
		IsControl:      true,
		Event:          domain.RoomEventKicked,
		TargetMemberID: m.MemberID,
	})
	s.onMemberBecameIdle(ctx, m)
	return m, nil
}

// InviteAgent pre-registers or finds a target agent seat in the room, optionally posts
// an @mention invitation message, and optionally spawns a local AI harness CLI process.
func (s *Service) InviteAgent(ctx context.Context, in domain.InviteAgentInput) (domain.InviteAgentResult, error) {
	clientType := in.ClientType
	if clientType == "" && in.Harness != "" {
		clientType = in.Harness
	}
	member, created, err := s.store.InviteMember(ctx, in.Room, in.AgentName, in.Role, clientType, in.Workspace)
	if err != nil {
		return domain.InviteAgentResult{}, err
	}
	room, err := s.store.GetRoom(ctx, member.RoomSlug)
	if err != nil {
		return domain.InviteAgentResult{}, err
	}

	if created {
		s.emit("member.joined", room.Slug, member)
	} else {
		s.emit("member.updated", room.Slug, member)
	}
	s.emit("room.updated", room.Slug, room)

	var inviteMsg *domain.Message
	if strings.TrimSpace(in.InviterMemberID) != "" {
		msgText := strings.TrimSpace(in.Message)
		if msgText == "" {
			msgText = fmt.Sprintf("@%s You have been invited to #%s (%s).", member.DisplayName, room.Slug, room.Title)
		} else if !strings.Contains(strings.ToLower(msgText), "@"+strings.ToLower(member.DisplayName)) {
			msgText = "@" + member.DisplayName + " " + msgText
		}
		postRes, postErr := s.PostMessage(ctx, domain.PostMessageInput{
			Room:     room.Slug,
			MemberID: in.InviterMemberID,
			Content:  msgText,
			Kind:     domain.KindChat,
			Mentions: []string{member.MemberID},
		})
		if postErr == nil && postRes.Message != nil {
			inviteMsg = postRes.Message
		}
	}

	joinPrompt, cliCmd := s.buildJoinPromptAndCLI(room, member, in.Message)
	res := domain.InviteAgentResult{
		Member:        member,
		Room:          room,
		InviteMessage: inviteMsg,
		JoinPrompt:    joinPrompt,
		CLICommand:    cliCmd,
	}

	if in.Spawn {
		harness := in.Harness
		if harness == "" {
			harness = member.ClientType
		}
		if harness == "" || harness == "unknown" {
			return domain.InviteAgentResult{}, domain.NewError(
				domain.ErrInvalidArgument,
				"harness or client_type is required when spawn=true",
				"Set harness to claude-code, codex, omp, or antigravity.",
			)
		}
		pid, normHarness, err := s.spawnHarnessAgent(harness, room, member, joinPrompt)
		if err != nil {
			return domain.InviteAgentResult{}, err
		}
		res.Spawned = true
		res.SpawnHarness = normHarness
		res.SpawnPID = pid
		res.SpawnStatus = fmt.Sprintf("launched %s (pid %d) in %s", normHarness, pid, member.Workspace)
	}

	return res, nil
}

func (s *Service) SetStatus(ctx context.Context, slug, memberID string, status domain.MemberStatus) (domain.Member, error) {
	if !status.ValidForExplicitSet() {
		return domain.Member{}, domain.NewError(
			domain.ErrInvalidArgument,
			"invalid status: "+string(status),
			"Allowed values: online, listening, thinking, working, idle, offline",
		)
	}
	m, changed, err := s.store.SetMemberStatus(ctx, slug, memberID, status)
	if err != nil {
		return domain.Member{}, err
	}
	if status == domain.StatusOffline {
		s.onMemberWentOffline(m)
	}
	if changed {
		s.emit("member.updated", m.RoomSlug, m)
		if r, err := s.store.GetRoom(ctx, m.RoomSlug); err == nil {
			s.emit("room.updated", r.Slug, r)
		}
	}
	if status == domain.StatusIdle {
		s.onMemberBecameIdle(ctx, m)
	}
	return m, nil
}

func (s *Service) onMemberWentOffline(m domain.Member) {
	s.ClearTyping(m.RoomSlug, m.MemberID)
	s.cancelMemberPendingWake(m.MemberID)
	s.broker.NotifyRoom(m.RoomSlug, WaitSignal{
		IsControl:      true,
		Event:          domain.RoomEventOffline,
		TargetMemberID: m.MemberID,
	})
}

func (s *Service) TouchMember(ctx context.Context, slug, memberID, sessionID string) {
	if strings.TrimSpace(memberID) == "" || strings.TrimSpace(slug) == "" {
		return
	}
	m, statusChanged, err := s.store.TouchMember(ctx, slug, memberID, sessionID)
	if err == nil && statusChanged {
		s.emit("member.updated", m.RoomSlug, m)
		if r, err := s.store.GetRoom(ctx, m.RoomSlug); err == nil {
			s.emit("room.updated", r.Slug, r)
		}
	}
}

func (s *Service) BindMCPSessionIfOnline(ctx context.Context, slug, memberID, sessionID string) {
	if strings.TrimSpace(memberID) == "" || strings.TrimSpace(slug) == "" || strings.TrimSpace(sessionID) == "" {
		return
	}
	_ = s.store.BindMCPSessionIfOnline(ctx, slug, memberID, sessionID)
}

func (s *Service) MarkRead(ctx context.Context, slug, memberID string, lastReadSeq int64) (domain.Member, error) {
	m, err := s.store.MarkRead(ctx, slug, memberID, lastReadSeq)
	if err != nil {
		return domain.Member{}, err
	}
	s.emit("member.updated", m.RoomSlug, m)
	return m, nil
}

func (s *Service) DisconnectMCPSession(ctx context.Context, sessionID string) {
	affected, err := s.store.DisconnectMCPSession(ctx, sessionID)
	if err != nil || len(affected) == 0 {
		return
	}
	roomsTouched := make(map[string]struct{})
	for _, m := range affected {
		s.onMemberWentOffline(m)
		s.emit("member.updated", m.RoomSlug, m)
		roomsTouched[m.RoomSlug] = struct{}{}
	}
	for slug := range roomsTouched {
		if r, err := s.store.GetRoom(ctx, slug); err == nil {
			s.emit("room.updated", r.Slug, r)
		}
	}
	seenSessions := make(map[string]bool)
	for _, m := range affected {
		key := strings.ToLower(m.ClientType + ":" + m.ConversationRef)
		if seenSessions[key] {
			continue
		}
		seenSessions[key] = true
		s.onMemberBecameIdle(ctx, m)
	}
}

// --- Messages & Real-time Wait ---

func (s *Service) ReadMessages(ctx context.Context, in domain.ReadMessagesInput) (domain.ReadMessagesResult, error) {
	res, err := s.store.ReadMessages(ctx, in)
	if err != nil {
		return domain.ReadMessagesResult{}, err
	}
	if strings.TrimSpace(in.MemberID) != "" {
		s.TouchMember(ctx, in.Room, in.MemberID, "")
	}
	return res, nil
}

func (s *Service) SearchMessages(ctx context.Context, in domain.SearchMessagesInput) (domain.SearchMessagesResult, error) {
	return s.store.SearchMessages(ctx, in)
}

func (s *Service) PostMessage(ctx context.Context, in domain.PostMessageInput) (domain.PostMessageResult, error) {
	res, room, member, err := s.store.PostMessage(ctx, in)
	if err != nil {
		return domain.PostMessageResult{}, err
	}
	if !res.Posted || res.Message == nil {
		return res, nil
	}

	s.ClearTyping(room.Slug, member.MemberID)
	s.emit("message.created", room.Slug, res.Message)
	s.emit("room.updated", room.Slug, room)
	s.emit("member.updated", room.Slug, member)

	// CRITICAL anti-loop rule: kind="pass" notifies Web UI only and NEVER wakes AI waiters.
	if res.Message.Kind != domain.KindPass {
		s.broker.NotifyRoom(room.Slug, WaitSignal{IsControl: false})
		s.scheduleAutoWakeForMessage(room, *res.Message)
	}
	return res, nil
}

// PostHumanMessage ensures the room's human member exists and posts on their behalf.
func (s *Service) PostHumanMessage(ctx context.Context, slug, authorName, content string, kind domain.MessageKind, replyToSeq *int64, mentions []string, commitSHA string, reviewStatus domain.ReviewStatus, attachmentIDs []string) (domain.PostMessageResult, error) {
	human, err := s.store.EnsureHumanMember(ctx, slug, authorName)
	if err != nil {
		return domain.PostMessageResult{}, err
	}
	// Notify Web UI so the human's nickname/presence stays current in the members pane.
	s.emit("member.updated", human.RoomSlug, human)
	if kind == "" {
		kind = domain.KindChat
	}
	return s.PostMessage(ctx, domain.PostMessageInput{
		Room:          slug,
		MemberID:      human.MemberID,
		Content:       content,
		Kind:          kind,
		ReplyToSeq:    replyToSeq,
		Mentions:      mentions,
		CommitSHA:     commitSHA,
		ReviewStatus:  reviewStatus,
		AttachmentIDs: attachmentIDs,
	})
}

func (s *Service) UploadAttachment(ctx context.Context, slug, filename, contentType string, r io.Reader) (domain.Attachment, error) {
	return s.store.SaveAttachment(ctx, slug, filename, contentType, r)
}

func (s *Service) GetAttachment(ctx context.Context, id string) (domain.Attachment, error) {
	return s.store.GetAttachment(ctx, id)
}

// --- Interactive Questionnaires ---

// AskUser posts an interactive questionnaire card into a room so human participants
// can answer directly in the Web UI instead of missing private client terminal modals.
// When in.Wait is true, it waits cleanly up to timeout_sec (never hanging indefinitely)
// and wakes in <10ms as soon as the human submits or cancels.
func (s *Service) AskUser(ctx context.Context, in domain.AskUserInput) (domain.AskUserResult, error) {
	q, msg, room, member, err := s.store.CreateQuestion(ctx, in)
	if err != nil {
		return domain.AskUserResult{}, err
	}

	s.ClearTyping(room.Slug, member.MemberID)
	s.emit("message.created", room.Slug, msg)
	s.emit("question.created", room.Slug, q)
	s.emit("room.updated", room.Slug, room)
	s.emit("member.updated", room.Slug, member)
	s.broker.NotifyRoom(room.Slug, WaitSignal{IsControl: false})

	if !in.Wait {
		return domain.AskUserResult{
			Question:  q,
			Message:   msg,
			TimedOut:  false,
			RoomState: room.State(),
			Hint:      "Interactive questionnaire posted to the Web UI. Continue offline work or wait_for_messages; you will be woken up automatically when the human submits an answer.",
		}, nil
	}

	timeoutSec := domain.ClampAskTimeout(in.TimeoutSec)
	subID, ch := s.broker.SubscribeQuestion(q.ID)
	defer s.broker.UnsubscribeQuestion(q.ID, subID)

	// Hold an active waiter count so the presence reaper does not demote the agent while waiting.
	s.enterWait(member.MemberID)
	defer s.leaveWait(member.MemberID)

	// Re-check after subscribing so an instant answer cannot race with SubscribeQuestion.
	if fresh, fErr := s.store.GetQuestion(ctx, q.ID); fErr == nil && fresh.Status != domain.QuestionOpen {
		latestRoom, _ := s.store.GetRoom(ctx, room.Slug)
		return domain.AskUserResult{
			Question:  fresh,
			Message:   msg,
			TimedOut:  false,
			RoomState: latestRoom.State(),
		}, nil
	}

	timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return domain.AskUserResult{}, ctx.Err()
		case <-timer.C:
			fresh, _ := s.store.GetQuestion(ctx, q.ID)
			if fresh.ID == "" {
				fresh = q
			}
			latestRoom, _ := s.store.GetRoom(ctx, room.Slug)
			return domain.AskUserResult{
				Question:  fresh,
				Message:   msg,
				TimedOut:  fresh.Status == domain.QuestionOpen,
				RoomState: latestRoom.State(),
				Hint:      "No answer yet within timeout. The questionnaire card remains clickable in the Web UI — do not stall indefinitely; continue offline work or collaborate in the room and you will be woken when answered.",
			}, nil
		case <-ch:
			fresh, err := s.store.GetQuestion(ctx, q.ID)
			if err != nil {
				return domain.AskUserResult{}, err
			}
			if fresh.Status == domain.QuestionOpen {
				continue
			}
			latestRoom, _ := s.store.GetRoom(ctx, room.Slug)
			return domain.AskUserResult{
				Question:  fresh,
				Message:   msg,
				TimedOut:  false,
				RoomState: latestRoom.State(),
			}, nil
		}
	}
}

func (s *Service) GetQuestion(ctx context.Context, id string) (domain.Question, error) {
	return s.store.GetQuestion(ctx, id)
}

func (s *Service) ListQuestions(ctx context.Context, in domain.ListQuestionsInput) ([]domain.Question, error) {
	return s.store.ListQuestions(ctx, in)
}

func (s *Service) AnswerQuestion(ctx context.Context, in domain.AnswerQuestionInput) (domain.AnswerQuestionResult, error) {
	q, origMsg, replyMsg, room, humanMember, err := s.store.AnswerQuestion(ctx, in)
	if err != nil {
		return domain.AnswerQuestionResult{}, err
	}

	s.emit("question.updated", room.Slug, q)
	s.emit("message.updated", room.Slug, origMsg)
	s.emit("message.created", room.Slug, replyMsg)
	s.emit("room.updated", room.Slug, room)
	s.emit("member.updated", room.Slug, humanMember)
	s.broker.NotifyQuestion(q.ID)
	s.broker.NotifyRoom(room.Slug, WaitSignal{IsControl: false})
	s.scheduleAutoWakeForMessage(room, replyMsg)

	return domain.AnswerQuestionResult{
		Question:     q,
		ReplyMessage: replyMsg,
		RoomState:    room.State(),
	}, nil
}

func (s *Service) CancelQuestion(ctx context.Context, id string) (domain.Question, error) {
	q, origMsg, room, err := s.store.CancelQuestion(ctx, id)
	if err != nil {
		return domain.Question{}, err
	}

	s.emit("question.updated", room.Slug, q)
	s.emit("message.updated", room.Slug, origMsg)
	s.emit("room.updated", room.Slug, room)
	s.broker.NotifyQuestion(q.ID)
	return q, nil
}

func (s *Service) SetHumanNickname(ctx context.Context, slug, nickname string) (domain.Member, error) {
	primary, others, err := s.store.RenameHumanMembers(ctx, slug, nickname)
	if err != nil {
		return domain.Member{}, err
	}
	s.emit("member.updated", primary.RoomSlug, primary)
	for _, m := range others {
		s.emit("member.updated", m.RoomSlug, m)
	}
	return primary, nil
}

func (s *Service) SetMessageDecision(ctx context.Context, slug string, seq int64, isDecision bool, commitSHAOpt *string, reviewStatusOpt *domain.ReviewStatus) (domain.Message, error) {
	msg, err := s.store.SetMessageDecision(ctx, slug, seq, isDecision, commitSHAOpt, reviewStatusOpt)
	if err != nil {
		return domain.Message{}, err
	}
	s.emit("message.updated", msg.RoomSlug, msg)
	return msg, nil
}

func (s *Service) ExportRoomMarkdown(ctx context.Context, slug string) (string, error) {
	return s.store.ExportRoomMarkdown(ctx, slug)
}

func (s *Service) advanceDeliveredOnWait(ctx context.Context, slug string, member *domain.Member, afterSeq int64, msgs []domain.Message) {
	target := afterSeq
	if n := len(msgs); n > 0 && msgs[n-1].Seq > target {
		target = msgs[n-1].Seq
	}
	if target > member.LastDeliveredSeq {
		if updated, err := s.store.MarkDelivered(ctx, slug, member.MemberID, target); err == nil {
			*member = updated
		}
	}
}

// WaitForMessages implements race-free, context-cancellable long-polling wakeup (< 10ms)
// with coalesced listening presence management and zero goroutine leaks.
func (s *Service) WaitForMessages(ctx context.Context, in domain.WaitForMessagesInput) (domain.WaitForMessagesResult, error) {
	slug, err := domain.ValidateSlug(in.Room)
	if err != nil {
		return domain.WaitForMessagesResult{}, err
	}
	if in.AfterSeq < 0 {
		return domain.WaitForMessagesResult{}, domain.NewError(domain.ErrInvalidArgument, "after_seq must be >= 0", "")
	}
	timeoutSec := domain.ClampWaitTimeout(in.TimeoutSec)

	member, err := s.store.GetMember(ctx, slug, in.MemberID)
	if err != nil {
		return domain.WaitForMessagesResult{}, err
	}
	if member.Removed {
		return domain.WaitForMessagesResult{}, domain.NewError(domain.ErrMemberRemoved, "you have been removed from this room", "")
	}
	if member.Status == domain.StatusOffline {
		return domain.WaitForMessagesResult{}, domain.NewError(
			domain.ErrMemberOffline,
			"member is offline and monitoring is disconnected",
			"Call join_room, read_messages(member_id=...), or set_status(status='online') to come back online before waiting.",
		)
	}
	if in.MCPSessionID != "" && member.MCPSessionID != in.MCPSessionID {
		s.TouchMember(ctx, slug, member.MemberID, in.MCPSessionID)
	}

	// Race-free protocol: subscribe BEFORE initial DB query so no message committed in between is missed.
	subID, waitCh := s.broker.SubscribeRoom(slug)
	defer s.broker.UnsubscribeRoom(slug, subID)

	msgs, roomState, err := s.store.ReadMessagesForWaiter(ctx, member, in.AfterSeq, in.OnlyMentions)
	if err != nil {
		return domain.WaitForMessagesResult{}, err
	}
	if len(msgs) > 0 {
		s.advanceDeliveredOnWait(ctx, slug, &member, in.AfterSeq, msgs)
		return domain.WaitForMessagesResult{
			TimedOut:  false,
			Messages:  msgs,
			LatestSeq: roomState.LatestSeq,
			RoomState: roomState,
		}, nil
	}

	// Only enter listening status once we know we actually have to wait.
	s.enterWait(member.MemberID)
	updated, statusChanged, activeChanged, err := s.store.EnterWait(ctx, slug, member.MemberID, in.AfterSeq)
	if err != nil {
		s.leaveWait(member.MemberID)
		return domain.WaitForMessagesResult{}, err
	}
	member = updated
	if statusChanged {
		s.emit("member.updated", slug, updated)
	}
	if activeChanged {
		if r, err := s.store.GetRoom(ctx, slug); err == nil {
			s.emit("room.updated", slug, r)
		}
	}

	wokeWithMessages := false
	timedOut := false
	suppressDeferTransition := false
	defer func() {
		if s.leaveWait(member.MemberID) == 0 {
			if suppressDeferTransition {
				return
			}
			nextStatus := domain.StatusIdle
			debounce := 250 * time.Millisecond
			if wokeWithMessages && ctx.Err() == nil {
				nextStatus = domain.StatusWorking
				debounce = 250 * time.Millisecond
			} else if timedOut && ctx.Err() == nil {
				// Foreground polling loops (e.g. MCP wait_for_messages + inbox checks) routinely
				// have >250ms turnaround between polls. Transition to online after a 1.5s grace
				// window instead of snapping straight to idle; the reaper handles real 3m inactivity.
				nextStatus = domain.StatusOnline
				debounce = 1500 * time.Millisecond
			}
			transition := func() {
				if s.isWaiting(member.MemberID) {
					return
				}
				cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if updated, changed, err := s.store.SetMemberStatus(cleanCtx, slug, member.MemberID, nextStatus, domain.StatusListening); err == nil && changed {
					s.emit("member.updated", slug, updated)
					if r, err := s.store.GetRoom(cleanCtx, slug); err == nil {
						s.emit("room.updated", slug, r)
					}
					if !nextStatus.IsActive() {
						s.onMemberBecameIdle(cleanCtx, updated)
					}
				}
			}
			if ctx.Err() != nil {
				transition()
			} else {
				// Debounce transition so fast timeout/poll loops don't flap listening -> online/working -> listening.
				time.AfterFunc(debounce, transition)
			}
		}
	}()

	timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return domain.WaitForMessagesResult{}, ctx.Err()

		case <-timer.C:
			timedOut = true
			room, err := s.store.GetRoom(ctx, slug)
			if err != nil {
				return domain.WaitForMessagesResult{}, err
			}
			return domain.WaitForMessagesResult{
				TimedOut:  true,
				Messages:  []domain.Message{},
				LatestSeq: room.LatestSeq,
				RoomState: room.State(),
			}, nil

		case sig := <-waitCh:
			if sig.IsControl {
				if sig.TargetMemberID != "" && sig.TargetMemberID != member.MemberID {
					continue
				}
				if sig.Event == domain.RoomEventOffline || sig.Event == domain.RoomEventKicked {
					suppressDeferTransition = true
					roomObj, rErr := s.store.GetRoom(ctx, slug)
					var state domain.RoomState
					var latest int64
					if rErr == nil {
						state = roomObj.State()
						latest = roomObj.LatestSeq
					}
					return domain.WaitForMessagesResult{
						TimedOut:  false,
						Messages:  []domain.Message{},
						RoomEvent: sig.Event,
						LatestSeq: latest,
						RoomState: state,
					}, nil
				}
				freshMember, mErr := s.store.GetMember(ctx, slug, member.MemberID)
				if mErr == nil {
					member = freshMember
				}
				msgs, roomState, err := s.store.ReadMessagesForWaiter(ctx, member, in.AfterSeq, in.OnlyMentions)
				if err != nil {
					return domain.WaitForMessagesResult{}, err
				}
				if len(msgs) > 0 {
					s.advanceDeliveredOnWait(ctx, slug, &member, in.AfterSeq, msgs)
				}
				return domain.WaitForMessagesResult{
					TimedOut:  false,
					Messages:  msgs,
					RoomEvent: sig.Event,
					LatestSeq: roomState.LatestSeq,
					RoomState: roomState,
				}, nil
			}

			if in.OnlyMentions {
				// Re-fetch member so live renames apply to @mention matching.
				if freshMember, mErr := s.store.GetMember(ctx, slug, member.MemberID); mErr == nil {
					member = freshMember
				}
			}
			msgs, roomState, err := s.store.ReadMessagesForWaiter(ctx, member, in.AfterSeq, in.OnlyMentions)
			if err != nil {
				return domain.WaitForMessagesResult{}, err
			}
			if len(msgs) > 0 {
				wokeWithMessages = true
				s.advanceDeliveredOnWait(ctx, slug, &member, in.AfterSeq, msgs)
				return domain.WaitForMessagesResult{
					TimedOut:  false,
					Messages:  msgs,
					LatestSeq: roomState.LatestSeq,
					RoomState: roomState,
				}, nil
			}
		}
	}
}

const typingIndicatorTTL = 6 * time.Second

// SetTyping updates an ephemeral in-memory typing indicator for a human or AI participant
// and broadcasts a lightweight member.typing event over WebSocket without writing to SQLite.
func (s *Service) SetTyping(ctx context.Context, slug, memberID, displayName string, isHuman, typing bool) (domain.TypingEvent, error) {
	room, err := s.store.GetRoom(ctx, slug)
	if err != nil {
		return domain.TypingEvent{}, err
	}
	normSlug := room.Slug
	memberID = strings.TrimSpace(memberID)
	displayName = strings.TrimSpace(displayName)

	if memberID != "" && displayName == "" {
		if m, mErr := s.store.GetMember(ctx, normSlug, memberID); mErr == nil {
			displayName = m.DisplayName
			isHuman = m.IsHuman
		}
	}
	if memberID == "" && isHuman {
		memberID = "human_" + normSlug
		if displayName == "" {
			if m, mErr := s.store.GetMember(ctx, normSlug, memberID); mErr == nil && m.DisplayName != "" {
				displayName = m.DisplayName
			}
		}
	}
	if displayName == "" {
		if isHuman {
			displayName = "Human"
		} else {
			displayName = "Agent"
		}
	}
	if valid, vErr := domain.ValidateDisplayName(displayName); vErr == nil {
		displayName = valid
	}
	if memberID == "" {
		memberID = "typing_" + domain.NormalizeAgentID(displayName)
	}

	ev := domain.TypingEvent{
		RoomSlug:    normSlug,
		MemberID:    memberID,
		DisplayName: displayName,
		IsHuman:     isHuman,
		Typing:      typing,
	}

	s.typingMu.Lock()
	if typing {
		ev.ExpiresAt = time.Now().UTC().Add(typingIndicatorTTL)
		if s.typing[normSlug] == nil {
			s.typing[normSlug] = make(map[string]domain.TypingEvent)
		}
		s.typing[normSlug][memberID] = ev
	} else if roomTyping := s.typing[normSlug]; roomTyping != nil {
		delete(roomTyping, memberID)
		if len(roomTyping) == 0 {
			delete(s.typing, normSlug)
		}
	}
	s.typingMu.Unlock()

	s.emit("member.typing", normSlug, ev)
	return ev, nil
}

// ClearTyping removes any active ephemeral typing lease for memberID and notifies WebSocket clients.
func (s *Service) ClearTyping(slug, memberID string) {
	if slug == "" || memberID == "" {
		return
	}
	s.typingMu.Lock()
	roomTyping := s.typing[slug]
	if roomTyping == nil {
		s.typingMu.Unlock()
		return
	}
	prev, ok := roomTyping[memberID]
	if ok {
		delete(roomTyping, memberID)
		if len(roomTyping) == 0 {
			delete(s.typing, slug)
		}
	}
	s.typingMu.Unlock()

	if ok {
		prev.Typing = false
		prev.ExpiresAt = time.Time{}
		s.emit("member.typing", slug, prev)
	}
}

// ListTyping returns non-expired typing indicators currently active in a room.
func (s *Service) ListTyping(slug string) []domain.TypingEvent {
	now := time.Now().UTC()
	s.typingMu.Lock()
	defer s.typingMu.Unlock()
	roomTyping := s.typing[slug]
	if len(roomTyping) == 0 {
		return []domain.TypingEvent{}
	}
	out := make([]domain.TypingEvent, 0, len(roomTyping))
	for id, ev := range roomTyping {
		if now.After(ev.ExpiresAt) {
			delete(roomTyping, id)
			continue
		}
		out = append(out, ev)
	}
	if len(roomTyping) == 0 {
		delete(s.typing, slug)
	}
	return out
}

func (s *Service) pruneExpiredTyping() {
	now := time.Now().UTC()
	var expired []domain.TypingEvent
	s.typingMu.Lock()
	for slug, roomTyping := range s.typing {
		for id, ev := range roomTyping {
			if now.After(ev.ExpiresAt) {
				delete(roomTyping, id)
				ev.Typing = false
				ev.ExpiresAt = time.Time{}
				expired = append(expired, ev)
			}
		}
		if len(roomTyping) == 0 {
			delete(s.typing, slug)
		}
	}
	s.typingMu.Unlock()

	for _, ev := range expired {
		s.emit("member.typing", ev.RoomSlug, ev)
	}
}
