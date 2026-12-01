package store_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/store"
)

func openTestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "agentroom.db")
	s, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Close()
	})
	return s, dbPath
}

func TestBootstrapAndRoomCRUD(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	rooms, err := s.ListRooms(ctx, false)
	if err != nil {
		t.Fatalf("list rooms: %v", err)
	}
	if len(rooms) != 1 || rooms[0].Slug != "general" {
		t.Fatalf("expected seeded #general room, got %+v", rooms)
	}

	maxTurns := 4
	r, err := s.CreateRoom(ctx, domain.CreateRoomInput{
		Slug:         "#arch-review",
		Title:        "Architecture Discussion",
		Topic:        "Discuss renderer pipeline",
		MaxAutoTurns: &maxTurns,
	})
	if err != nil {
		t.Fatalf("create room: %v", err)
	}
	if r.Slug != "arch-review" || r.MaxAutoTurns != 4 {
		t.Fatalf("unexpected room: %+v", r)
	}

	// Duplicate slug fails with ROOM_ALREADY_EXISTS.
	_, err = s.CreateRoom(ctx, domain.CreateRoomInput{
		Slug:  "arch-review",
		Title: "Dup",
	})
	de, ok := domain.AsError(err)
	if !ok || de.Code != domain.ErrRoomAlreadyExists {
		t.Fatalf("expected ROOM_ALREADY_EXISTS, got %v", err)
	}
}

func TestMemberRebindingAndPresenceRecoveryOnRestart(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "restart.db")
	s, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	j1, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Antigravity-Lead",
		Role:            "architect",
		ClientType:      "antigravity",
		ConversationRef: "conv-123",
		Workspace:       "C:/repo/app",
	})
	if err != nil {
		t.Fatalf("join 1: %v", err)
	}

	// Same agent_name + conversation_ref rebinds to exact same member_id.
	j2, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Antigravity-Lead",
		Role:            "lead-architect",
		ClientType:      "antigravity",
		ConversationRef: "conv-123",
		Workspace:       "C:/repo/app",
	})
	if err != nil {
		t.Fatalf("join 2: %v", err)
	}
	if j2.Member.MemberID != j1.Member.MemberID {
		t.Fatalf("expected rebind to %s, got %s", j1.Member.MemberID, j2.Member.MemberID)
	}
	if j2.Member.Role != "lead-architect" {
		t.Fatalf("expected updated role, got %s", j2.Member.Role)
	}

	// Different conversation_ref allocates a distinct member_id.
	j3, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Antigravity-Lead",
		Role:            "reviewer",
		ClientType:      "antigravity",
		ConversationRef: "conv-999",
		Workspace:       "C:/repo/worktree-2",
	})
	if err != nil {
		t.Fatalf("join 3: %v", err)
	}
	if j3.Member.MemberID == j1.Member.MemberID {
		t.Fatalf("expected distinct member_id for distinct conversation_ref")
	}

	// Post a message and mark as decision before restart.
	postRes, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: j1.Member.MemberID,
		Content:  "Adopt pure Go SQLite WAL.",
		Kind:     domain.KindDecision,
	})
	if err != nil || !postRes.Posted {
		t.Fatalf("post before restart: res=%+v err=%v", postRes, err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Reopen simulates Hub restart.
	s2, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = s2.Close() }()

	members, err := s2.ListMembers(ctx, "general", false)
	if err != nil {
		t.Fatalf("list members after restart: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("expected 2 persisted members, got %d", len(members))
	}
	for _, m := range members {
		if m.Status != domain.StatusOffline {
			t.Fatalf("expected AI member %s to reset to offline after restart, got %s", m.MemberID, m.Status)
		}
		if m.ConversationRef == "" || m.Workspace == "" {
			t.Fatalf("expected bindings preserved after restart, got %+v", m)
		}
	}

	msgs, err := s2.ReadMessages(ctx, domain.ReadMessagesInput{Room: "general"})
	if err != nil {
		t.Fatalf("read messages after restart: %v", err)
	}
	if len(msgs.Messages) != 1 || !msgs.Messages[0].IsDecision || msgs.Messages[0].Seq != 1 {
		t.Fatalf("unexpected messages after restart: %+v", msgs.Messages)
	}
}

func TestConcurrentPostMessageAtomicMonotonicSeq(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	// Allow unlimited turns for stress test.
	zero := 0
	if _, _, err := s.UpdateRoom(ctx, "general", domain.UpdateRoomInput{MaxAutoTurns: &zero}); err != nil {
		t.Fatalf("set unlimited turns: %v", err)
	}

	a1, err := s.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Claude", ConversationRef: "c1"})
	if err != nil {
		t.Fatalf("join a1: %v", err)
	}
	a2, err := s.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c2"})
	if err != nil {
		t.Fatalf("join a2: %v", err)
	}

	const total = 40
	var wg sync.WaitGroup
	errs := make(chan error, total)
	seqs := make(chan int64, total)

	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			mid := a1.Member.MemberID
			if idx%2 == 1 {
				mid = a2.Member.MemberID
			}
			res, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
				Room:     "general",
				MemberID: mid,
				Content:  fmt.Sprintf("concurrent msg %d", idx),
			})
			if err != nil {
				errs <- err
				return
			}
			seqs <- res.Message.Seq
		}(i)
	}
	wg.Wait()
	close(errs)
	close(seqs)

	for err := range errs {
		t.Fatalf("concurrent post failed: %v", err)
	}

	seen := make(map[int64]bool, total)
	for seq := range seqs {
		if seen[seq] {
			t.Fatalf("duplicate seq assigned: %d", seq)
		}
		seen[seq] = true
	}
	for i := int64(1); i <= total; i++ {
		if !seen[i] {
			t.Fatalf("missing seq %d in 1..%d", i, total)
		}
	}
}

func TestOptimisticConcurrencyExpectedLastSeq(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	agent, err := s.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c1"})
	if err != nil {
		t.Fatalf("join agent: %v", err)
	}
	human, err := s.EnsureHumanMember(ctx, "general", "Owner")
	if err != nil {
		t.Fatalf("ensure human: %v", err)
	}

	// Agent posts #1 cleanly at expected_last_seq=0.
	exp0 := int64(0)
	r1, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:            "general",
		MemberID:        agent.Member.MemberID,
		Content:         "Initial proposal",
		Kind:            domain.KindProposal,
		ExpectedLastSeq: &exp0,
		AbortIfStale:    true,
	})
	if err != nil || !r1.Posted || r1.Stale || r1.CurrentSeq != 1 {
		t.Fatalf("unexpected r1: %+v err=%v", r1, err)
	}

	// Human interjects #2 while agent is thinking.
	_, _, _, err = s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: human.MemberID,
		Content:  "Hold on, switch to option B!",
	})
	if err != nil {
		t.Fatalf("human interject: %v", err)
	}

	// Agent tries posting with stale expected_last_seq=1 and abort_if_stale=true -> aborted with missed_messages.
	exp1 := int64(1)
	r2, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:            "general",
		MemberID:        agent.Member.MemberID,
		Content:         "Proceeding with option A...",
		ExpectedLastSeq: &exp1,
		AbortIfStale:    true,
	})
	if err != nil {
		t.Fatalf("stale abort returned error instead of structured result: %v", err)
	}
	if r2.Posted || !r2.Stale || !r2.HasHumanInterjection || len(r2.MissedMessages) != 1 || r2.MissedMessages[0].Seq != 2 {
		t.Fatalf("unexpected stale abort result: %+v", r2)
	}

	// Without abort_if_stale, it posts #3 AND returns missed_messages=[#2].
	r3, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:            "general",
		MemberID:        agent.Member.MemberID,
		Content:         "Acknowledged, posting anyway",
		ExpectedLastSeq: &exp1,
		AbortIfStale:    false,
	})
	if err != nil {
		t.Fatalf("stale non-abort failed: %v", err)
	}
	if !r3.Posted || !r3.Stale || r3.CurrentSeq != 3 || len(r3.MissedMessages) != 1 {
		t.Fatalf("unexpected stale non-abort result: %+v", r3)
	}
}

func TestGuardrailsPauseMuteMaxAutoTurnsAndPass(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	limit := 2
	if _, _, err := s.UpdateRoom(ctx, "general", domain.UpdateRoomInput{MaxAutoTurns: &limit}); err != nil {
		t.Fatalf("set max turns: %v", err)
	}

	a1, _ := s.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Claude", ConversationRef: "c1"})
	a2, _ := s.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c2"})
	human, _ := s.EnsureHumanMember(ctx, "general", "Owner")

	// AI posts 2 turns -> hits cap.
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: a1.Member.MemberID, Content: "Turn 1"}); err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: a2.Member.MemberID, Content: "Turn 2"}); err != nil {
		t.Fatalf("turn 2: %v", err)
	}

	// Pass does NOT fail even when capped and does not increment auto_turns_used.
	passRes, roomAfterPass, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: a1.Member.MemberID,
		Kind:     domain.KindPass,
		Content:  "Nothing to add",
	})
	if err != nil || !passRes.Posted || roomAfterPass.AutoTurnsUsed != 2 {
		t.Fatalf("pass failed or mutated auto_turns_used: res=%+v room=%+v err=%v", passRes, roomAfterPass, err)
	}

	// 3rd non-pass AI turn fails with AUTO_TURN_LIMIT_REACHED.
	_, _, _, err = s.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: a1.Member.MemberID, Content: "Turn 3"})
	de, ok := domain.AsError(err)
	if !ok || de.Code != domain.ErrAutoTurnLimitReached {
		t.Fatalf("expected AUTO_TURN_LIMIT_REACHED, got %v", err)
	}

	// Human message resets auto_turns_used to 0.
	_, roomAfterHuman, _, err := s.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: human.MemberID, Content: "Continue"})
	if err != nil || roomAfterHuman.AutoTurnsUsed != 0 {
		t.Fatalf("human post should reset turns: room=%+v err=%v", roomAfterHuman, err)
	}

	// Pause blocks AI, allows human while staying paused.
	paused := true
	_, ev, err := s.UpdateRoom(ctx, "general", domain.UpdateRoomInput{Paused: &paused})
	if err != nil || ev != domain.RoomEventPaused {
		t.Fatalf("pause room: ev=%s err=%v", ev, err)
	}
	_, _, _, err = s.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: a1.Member.MemberID, Content: "Blocked while paused"})
	if de, ok := domain.AsError(err); !ok || de.Code != domain.ErrRoomPaused {
		t.Fatalf("expected ROOM_PAUSED, got %v", err)
	}
	_, roomStillPaused, _, err := s.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: human.MemberID, Content: "Human summary while paused"})
	if err != nil || !roomStillPaused.Paused {
		t.Fatalf("human should be able to post while keeping room paused: room=%+v err=%v", roomStillPaused, err)
	}

	// Resume unblocks AI.
	unpaused := false
	_, ev, err = s.UpdateRoom(ctx, "general", domain.UpdateRoomInput{Paused: &unpaused})
	if err != nil || ev != domain.RoomEventResumed {
		t.Fatalf("resume room: ev=%s err=%v", ev, err)
	}

	// Mute a2 blocks a2 but allows a1.
	muted := true
	_, mev, err := s.UpdateMember(ctx, "general", a2.Member.MemberID, domain.UpdateMemberInput{Muted: &muted})
	if err != nil || mev != domain.RoomEventMuted {
		t.Fatalf("mute a2: ev=%s err=%v", mev, err)
	}
	_, _, _, err = s.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: a2.Member.MemberID, Content: "Muted post"})
	if de, ok := domain.AsError(err); !ok || de.Code != domain.ErrMemberMuted {
		t.Fatalf("expected MEMBER_MUTED, got %v", err)
	}
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: a1.Member.MemberID, Content: "a1 still allowed @Codex"}); err != nil {
		t.Fatalf("a1 should still post: %v", err)
	}

	// Markdown export contains key sections.
	md, err := s.ExportRoomMarkdown(ctx, "general")
	if err != nil {
		t.Fatalf("export markdown: %v", err)
	}
	for _, want := range []string{"# #general", "## Participants & Session Bindings", "## Decisions", "## Transcript", "Claude", "Codex"} {
		if !strings.Contains(md, want) {
			t.Fatalf("export missing %q:\n%s", want, md)
		}
	}
}

func TestReconnectUnreadCatchupCommitSearchAbortIfHumanAndRoomArchive(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	// 1. #general title can be renamed freely, while archiving #general is blocked.
	newTitle := "Main Lobby"
	updatedGen, _, err := s.UpdateRoom(ctx, "general", domain.UpdateRoomInput{Title: &newTitle})
	if err != nil || updatedGen.Title != "Main Lobby" {
		t.Fatalf("rename #general failed: room=%+v err=%v", updatedGen, err)
	}
	arch := true
	if _, _, err := s.UpdateRoom(ctx, "general", domain.UpdateRoomInput{Archived: &arch}); err == nil {
		t.Fatalf("expected error when archiving #general")
	}

	// Non-default room can be archived and filtered from ListRooms(includeArchived=false).
	_, err = s.CreateRoom(ctx, domain.CreateRoomInput{Slug: "sprint-done", Title: "Finished Sprint"})
	if err != nil {
		t.Fatalf("create sprint-done: %v", err)
	}
	archRoom, _, err := s.UpdateRoom(ctx, "sprint-done", domain.UpdateRoomInput{Archived: &arch})
	if err != nil || !archRoom.Archived {
		t.Fatalf("archive room failed: room=%+v err=%v", archRoom, err)
	}
	activeRooms, err := s.ListRooms(ctx, false)
	if err != nil || len(activeRooms) != 1 || activeRooms[0].Slug != "general" {
		t.Fatalf("expected only active #general, got %+v err=%v", activeRooms, err)
	}
	allRooms, err := s.ListRooms(ctx, true)
	if err != nil || len(allRooms) != 2 {
		t.Fatalf("expected 2 total rooms including archived, got %+v err=%v", allRooms, err)
	}

	// 2. Human nickname customization defaults cleanly and updates across rooms.
	h1, err := s.EnsureHumanMember(ctx, "general", "")
	if err != nil || h1.DisplayName != "Human" {
		t.Fatalf("expected default human name 'Human', got %+v err=%v", h1, err)
	}
	hRenamed, _, err := s.RenameHumanMembers(ctx, "general", "Haku")
	if err != nil || hRenamed.DisplayName != "Haku" || hRenamed.MemberID != h1.MemberID {
		t.Fatalf("rename human failed: %+v err=%v", hRenamed, err)
	}

	// 3. Reconnect catch-up: agent joins, leaves cursor at seq 1, misses msgs 2..3, reconnects -> gets unread_messages!
	leadJoin1, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Antigravity-Lead",
		ConversationRef: "lead-conv",
	})
	if err != nil {
		t.Fatalf("lead join 1: %v", err)
	}
	revJoin, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Codex-Reviewer",
		ConversationRef: "rev-conv",
	})
	if err != nil {
		t.Fatalf("rev join: %v", err)
	}

	// Post #1 with commit SHA + pending review.
	p1, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:         "general",
		MemberID:     leadJoin1.Member.MemberID,
		Content:      "Adapter fixes ready for review.",
		Kind:         domain.KindProposal,
		CommitSHA:    "A1B2C3D4E5F6",
		ReviewStatus: domain.ReviewPending,
	})
	if err != nil || !p1.Posted || p1.Message.CommitSHA != "a1b2c3d4e5f6" {
		t.Fatalf("post with commit failed: %+v err=%v", p1, err)
	}
	if _, err := s.MarkRead(ctx, "general", leadJoin1.Member.MemberID, 1); err != nil {
		t.Fatalf("mark read 1: %v", err)
	}

	// Reviewer posts #2 approving commit a1b2c3d4e5f6; human posts #3.
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:         "general",
		MemberID:     revJoin.Member.MemberID,
		Content:      "Verified offline suite passes.",
		Kind:         domain.KindDecision,
		CommitSHA:    "a1b2c3d4e5f6",
		ReviewStatus: domain.ReviewApproved,
	}); err != nil {
		t.Fatalf("post #2: %v", err)
	}
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: hRenamed.MemberID,
		Content:  "Nice work, Haku approves.",
	}); err != nil {
		t.Fatalf("post #3: %v", err)
	}

	// Lead reconnects -> previous_last_read_seq=1, unread_count=2, unread_messages=[#2,#3].
	leadReconnect, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Antigravity-Lead",
		ConversationRef: "lead-conv",
	})
	if err != nil {
		t.Fatalf("lead reconnect: %v", err)
	}
	if leadReconnect.PreviousLastReadSeq != 1 || leadReconnect.UnreadCount != 2 || len(leadReconnect.UnreadMessages) != 2 {
		t.Fatalf("unexpected unread catchup on reconnect: %+v", leadReconnect)
	}
	if leadReconnect.UnreadMessages[0].Seq != 2 || leadReconnect.UnreadMessages[1].Seq != 3 {
		t.Fatalf("unexpected unread message seqs: %+v", leadReconnect.UnreadMessages)
	}

	// read_messages with member_id + mark_read=true resumes from cursor 1 and advances it to 3.
	readCur, err := s.ReadMessages(ctx, domain.ReadMessagesInput{
		Room:            "general",
		MemberID:        leadReconnect.Member.MemberID,
		UseMemberCursor: true,
		MarkRead:        true,
	})
	if err != nil || readCur.AfterSeq != 1 || len(readCur.Messages) != 2 {
		t.Fatalf("cursor read failed: %+v err=%v", readCur, err)
	}
	mAfterRead, err := s.GetMember(ctx, "general", leadReconnect.Member.MemberID)
	if err != nil || mAfterRead.LastReadSeq != 3 {
		t.Fatalf("expected last_read_seq=3 after mark_read, got %+v err=%v", mAfterRead, err)
	}

	// 4. abort_if_human gentle guard: allows peer AI message #4 at exp=3, aborts when human posts #5!
	exp3 := int64(3)
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: revJoin.Member.MemberID,
		Content:  "Peer AI update #4",
	}); err != nil {
		t.Fatalf("post #4: %v", err)
	}
	gentleOK, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:            "general",
		MemberID:        leadJoin1.Member.MemberID,
		Content:         "Continuing with AI update in context",
		ExpectedLastSeq: &exp3,
		AbortIfHuman:    true,
	})
	if err != nil || !gentleOK.Posted || !gentleOK.Stale || gentleOK.HasHumanInterjection || len(gentleOK.MissedMessages) != 1 {
		t.Fatalf("abort_if_human should allow peer AI stale post: %+v err=%v", gentleOK, err)
	}

	// Now human posts #6, so exp5 fails under abort_if_human.
	exp5 := gentleOK.CurrentSeq
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: hRenamed.MemberID,
		Content:  "Wait, check edge case",
	}); err != nil {
		t.Fatalf("post #6 human: %v", err)
	}
	gentleAbort, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:            "general",
		MemberID:        leadJoin1.Member.MemberID,
		Content:         "Should abort due to human",
		ExpectedLastSeq: &exp5,
		AbortIfHuman:    true,
	})
	if err != nil || gentleAbort.Posted || !gentleAbort.HasHumanInterjection || len(gentleAbort.MissedMessages) != 1 {
		t.Fatalf("abort_if_human should abort on human interjection: %+v err=%v", gentleAbort, err)
	}

	// 5. search_messages by commit_sha prefix & review_status.
	searchRes, err := s.SearchMessages(ctx, domain.SearchMessagesInput{
		CommitSHA:    "a1b2c3d",
		ReviewStatus: domain.ReviewApproved,
	})
	if err != nil || len(searchRes.Messages) != 1 || searchRes.Messages[0].Seq != 2 {
		t.Fatalf("commit search failed: %+v err=%v", searchRes, err)
	}
}
