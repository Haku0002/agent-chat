package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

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

	// Renaming a member via UpdateMember must not cause JoinRoom to spawn a duplicate member
	// or overwrite the custom display_name when the same conversation_ref reconnects.
	newName := "Hydrogen-ChatDev"
	renamed, _, err := s.UpdateMember(ctx, "general", j3.Member.MemberID, domain.UpdateMemberInput{
		DisplayName: &newName,
	})
	if err != nil {
		t.Fatalf("rename j3: %v", err)
	}
	if renamed.DisplayName != "Hydrogen-ChatDev" || renamed.AgentID != "hydrogen-chatdev" {
		t.Fatalf("expected renamed member Hydrogen-ChatDev, got %+v", renamed)
	}
	j3RejoinByConv, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Antigravity-Lead",
		Role:            "reviewer",
		ClientType:      "antigravity",
		ConversationRef: "conv-999",
		Workspace:       "C:/repo/worktree-2",
	})
	if err != nil {
		t.Fatalf("rejoin renamed by convRef: %v", err)
	}
	if j3RejoinByConv.Member.MemberID != j3.Member.MemberID {
		t.Fatalf("expected rebind to renamed member %s, got duplicate %s", j3.Member.MemberID, j3RejoinByConv.Member.MemberID)
	}
	if j3RejoinByConv.Member.DisplayName != "Hydrogen-ChatDev" || j3RejoinByConv.Member.AgentID != "hydrogen-chatdev" {
		t.Fatalf("expected custom display_name/agent_id preserved on convRef rebind, got %+v", j3RejoinByConv.Member)
	}
	j3RejoinByID, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		MemberID:        j3.Member.MemberID,
		AgentName:       "Antigravity-Lead",
		Role:            "reviewer",
		ClientType:      "antigravity",
		ConversationRef: "conv-999",
	})
	if err != nil {
		t.Fatalf("rejoin renamed by memberID: %v", err)
	}
	if j3RejoinByID.Member.DisplayName != "Hydrogen-ChatDev" || j3RejoinByID.Member.AgentID != "hydrogen-chatdev" {
		t.Fatalf("expected custom display_name/agent_id preserved on member_id rebind, got %+v", j3RejoinByID.Member)
	}
	membersAfterRename, err := s.ListMembers(ctx, "general", false)
	if err != nil {
		t.Fatalf("list members after rename rebind: %v", err)
	}
	if len(membersAfterRename) != 2 {
		t.Fatalf("expected exactly 2 members (no duplicate), got %d: %+v", len(membersAfterRename), membersAfterRename)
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
		if m.Status != domain.StatusIdle {
			t.Fatalf("expected recently active AI member %s to gracefully enter idle after restart, got %s", m.MemberID, m.Status)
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

func TestWorkingStatusMigrationAndSessionHeartbeatReaping(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-migrate.db")

	// Seed a legacy database whose members.status CHECK constraint lacks 'working' and has FK message data.
	rawDB, err := sql.Open("sqlite", dbPath+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	legacyDDL := `
CREATE TABLE rooms (
    slug TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    topic TEXT NOT NULL DEFAULT '',
    paused INTEGER NOT NULL DEFAULT 0,
    max_auto_turns INTEGER NOT NULL DEFAULT 12,
    auto_turns_used INTEGER NOT NULL DEFAULT 0,
    latest_seq INTEGER NOT NULL DEFAULT 1,
    human_last_read_seq INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE members (
    member_id TEXT PRIMARY KEY,
    room_slug TEXT NOT NULL REFERENCES rooms(slug) ON DELETE CASCADE,
    agent_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    is_human INTEGER NOT NULL DEFAULT 0,
    role TEXT NOT NULL DEFAULT '',
    client_type TEXT NOT NULL DEFAULT 'unknown',
    conversation_ref TEXT NOT NULL DEFAULT '',
    workspace TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'online' CHECK (status IN ('online', 'listening', 'thinking', 'idle', 'offline')),
    muted INTEGER NOT NULL DEFAULT 0,
    removed INTEGER NOT NULL DEFAULT 0,
    last_read_seq INTEGER NOT NULL DEFAULT 0,
    mcp_session_id TEXT NOT NULL DEFAULT '',
    joined_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL
);
CREATE TABLE messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    room_slug TEXT NOT NULL REFERENCES rooms(slug) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    member_id TEXT NOT NULL REFERENCES members(member_id),
    author_name TEXT NOT NULL,
    author_is_human INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL DEFAULT 'chat',
    content TEXT NOT NULL,
    reply_to_seq INTEGER,
    mentions_json TEXT NOT NULL DEFAULT '[]',
    is_decision INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);`
	oldTS := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano)
	if _, err := rawDB.Exec(legacyDDL); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO rooms (slug, title, created_at, updated_at) VALUES ('general', 'General', ?, ?)`, oldTS, oldTS); err != nil {
		t.Fatalf("seed legacy room: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO members (member_id, room_slug, agent_id, display_name, status, mcp_session_id, joined_at, last_seen_at) VALUES ('mem_legacy_1', 'general', 'codex', 'Codex-Reviewer', 'idle', 'sess_alive', ?, ?)`, oldTS, oldTS); err != nil {
		t.Fatalf("seed legacy member: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO messages (room_slug, seq, member_id, author_name, content, created_at) VALUES ('general', 1, 'mem_legacy_1', 'Codex-Reviewer', 'Legacy message preserved', ?)`, oldTS); err != nil {
		t.Fatalf("seed legacy message: %v", err)
	}
	_ = rawDB.Close()

	// Re-open with store.Open -> migrates schema safely preserving all rows.
	s, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	defer func() { _ = s.Close() }()

	msgs, err := s.ReadMessages(ctx, domain.ReadMessagesInput{Room: "general", Limit: 10})
	if err != nil || len(msgs.Messages) != 1 || msgs.Messages[0].Content != "Legacy message preserved" {
		t.Fatalf("expected legacy message preserved, got %+v err=%v", msgs, err)
	}

	// Note Open() resets status='offline', mcp_session_id=''; verify StatusWorking now succeeds!
	// Wait: test active session protection + TouchMember revival too.
	jLive, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "LiveCoder",
		ConversationRef: "live-coder-conv",
		MCPSessionID:    "sess_live_bridge",
	})
	if err != nil {
		t.Fatalf("join live coder: %v", err)
	}
	mWork, changed, err := s.SetMemberStatus(ctx, "general", jLive.Member.MemberID, domain.StatusWorking)
	if err != nil || !changed || mWork.Status != domain.StatusWorking {
		t.Fatalf("set working status failed: m=%+v changed=%v err=%v", mWork, changed, err)
	}

	// Reaping with active session present MUST NOT drop active coder to offline even if idleAfter/offlineAfter are tiny!
	// Note workingTimeout has a 15m floor, so working stays working within 15m; even if it later became idle, live session never marks offline.
	reaped, err := s.ReapStaleMembers(ctx, nil, map[string]bool{"sess_live_bridge": true}, 1*time.Millisecond, 2*time.Millisecond)
	if err != nil {
		t.Fatalf("reap with live session: %v", err)
	}
	for _, r := range reaped {
		if r.MemberID == jLive.Member.MemberID {
			t.Fatalf("expected active session working member not to be reaped, got %+v", r)
		}
	}

	// Once MCP session closes (not in activeSessions), stale member reaps to offline after offlineAfter.
	time.Sleep(10 * time.Millisecond)
	reapedOff, err := s.ReapStaleMembers(ctx, nil, nil, 1*time.Millisecond, 2*time.Millisecond)
	if err != nil {
		t.Fatalf("reap dead session: %v", err)
	}
	var gotOffline bool
	for _, r := range reapedOff {
		if r.MemberID == jLive.Member.MemberID && r.Status == domain.StatusOffline {
			gotOffline = true
		}
	}
	if !gotOffline {
		t.Fatalf("expected disconnected member reaped to offline, got %+v", reapedOff)
	}

	// BindMCPSessionIfOnline must NOT revive an offline member.
	if err := s.BindMCPSessionIfOnline(ctx, "general", jLive.Member.MemberID, "sess_should_not_revive"); err != nil {
		t.Fatalf("BindMCPSessionIfOnline on offline member: %v", err)
	}
	stillOff, err := s.GetMember(ctx, "general", jLive.Member.MemberID)
	if err != nil || stillOff.Status != domain.StatusOffline || stillOff.MCPSessionID != "" {
		t.Fatalf("expected offline member unchanged by BindMCPSessionIfOnline, got %+v err=%v", stillOff, err)
	}

	// TouchMember revives offline member back to online & refreshes mcp_session_id.
	revived, revivedChanged, err := s.TouchMember(ctx, "general", jLive.Member.MemberID, "sess_rebound_2")
	if err != nil || !revivedChanged || revived.Status != domain.StatusOnline || revived.MCPSessionID != "sess_rebound_2" {
		t.Fatalf("touch member revival failed: m=%+v changed=%v err=%v", revived, revivedChanged, err)
	}
}

func TestDeliveredVsReadCursorsAndMigration(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)

	sender, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Claude",
		ConversationRef: "sender-conv",
	})
	if err != nil {
		t.Fatalf("join sender: %v", err)
	}

	// Post #1 and #2 before listener joins.
	for i := 1; i <= 2; i++ {
		if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
			Room:     "general",
			MemberID: sender.Member.MemberID,
			Content:  fmt.Sprintf("Pre-join msg #%d", i),
		}); err != nil {
			t.Fatalf("post #%d: %v", i, err)
		}
	}

	// Fresh join initializes both last_read_seq and last_delivered_seq to latest_seq (2).
	listener, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Codex-Listener",
		ConversationRef: "listener-conv",
	})
	if err != nil {
		t.Fatalf("join listener: %v", err)
	}
	if listener.Member.LastReadSeq != 2 || listener.Member.LastDeliveredSeq != 2 {
		t.Fatalf("expected fresh join cursors at 2, got read=%d delivered=%d", listener.Member.LastReadSeq, listener.Member.LastDeliveredSeq)
	}

	// Sender posts #3 and #4 while listener is offline/listening.
	for i := 3; i <= 4; i++ {
		if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
			Room:     "general",
			MemberID: sender.Member.MemberID,
			Content:  fmt.Sprintf("Unread msg #%d", i),
		}); err != nil {
			t.Fatalf("post #%d: %v", i, err)
		}
	}

	// EnterWait advances ONLY last_delivered_seq, never last_read_seq.
	mWait, _, _, err := s.EnterWait(ctx, "general", listener.Member.MemberID, 3)
	if err != nil {
		t.Fatalf("enter wait: %v", err)
	}
	if mWait.LastDeliveredSeq != 3 || mWait.LastReadSeq != 2 {
		t.Fatalf("expected EnterWait to advance only delivered=3 and keep read=2, got delivered=%d read=%d", mWait.LastDeliveredSeq, mWait.LastReadSeq)
	}

	// MarkDelivered advances ONLY last_delivered_seq, never last_read_seq.
	mDeliv, err := s.MarkDelivered(ctx, "general", listener.Member.MemberID, 4)
	if err != nil {
		t.Fatalf("mark delivered: %v", err)
	}
	if mDeliv.LastDeliveredSeq != 4 || mDeliv.LastReadSeq != 2 {
		t.Fatalf("expected MarkDelivered to advance only delivered=4 and keep read=2, got delivered=%d read=%d", mDeliv.LastDeliveredSeq, mDeliv.LastReadSeq)
	}

	// read_messages(member_id=...) without after_seq continues using last_read_seq (2).
	unreadRead, err := s.ReadMessages(ctx, domain.ReadMessagesInput{
		Room:            "general",
		MemberID:        listener.Member.MemberID,
		UseMemberCursor: true,
		MarkRead:        false,
	})
	if err != nil {
		t.Fatalf("read messages without mark_read: %v", err)
	}
	if unreadRead.AfterSeq != 2 || unreadRead.LastReadSeq != 2 || len(unreadRead.Messages) != 2 || unreadRead.Messages[0].Seq != 3 || unreadRead.Messages[1].Seq != 4 {
		t.Fatalf("unexpected cursor read when mark_read=false: %+v", unreadRead)
	}

	// JoinRoom reconnect uses last_read_seq (2) so listener-only messages stay unread.
	rejoin, err := s.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Codex-Listener",
		ConversationRef: "listener-conv",
	})
	if err != nil {
		t.Fatalf("rejoin listener: %v", err)
	}
	if rejoin.PreviousLastReadSeq != 2 || rejoin.UnreadCount != 2 || len(rejoin.UnreadMessages) != 2 {
		t.Fatalf("expected unread_messages=[#3,#4] on reconnect, got %+v", rejoin)
	}

	// MarkRead(3) advances last_read_seq to 3 while preserving higher last_delivered_seq=4.
	mRead3, err := s.MarkRead(ctx, "general", listener.Member.MemberID, 3)
	if err != nil {
		t.Fatalf("mark read 3: %v", err)
	}
	if mRead3.LastReadSeq != 3 || mRead3.LastDeliveredSeq != 4 {
		t.Fatalf("expected read=3 delivered=4, got read=%d delivered=%d", mRead3.LastReadSeq, mRead3.LastDeliveredSeq)
	}

	// read_messages(mark_read=true) advances last_read_seq to 4.
	consumed, err := s.ReadMessages(ctx, domain.ReadMessagesInput{
		Room:            "general",
		MemberID:        listener.Member.MemberID,
		UseMemberCursor: true,
		MarkRead:        true,
	})
	if err != nil || consumed.AfterSeq != 3 || consumed.LastReadSeq != 4 || len(consumed.Messages) != 1 || consumed.Messages[0].Seq != 4 {
		t.Fatalf("expected consumed=[#4] with last_read_seq=4, got %+v err=%v", consumed, err)
	}

	// MarkRead past last_delivered_seq also ensures last_delivered_seq >= last_read_seq.
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: sender.Member.MemberID,
		Content:  "Direct read msg #5",
	}); err != nil {
		t.Fatalf("post #5: %v", err)
	}
	mRead5, err := s.MarkRead(ctx, "general", listener.Member.MemberID, 5)
	if err != nil {
		t.Fatalf("mark read 5: %v", err)
	}
	if mRead5.LastReadSeq != 5 || mRead5.LastDeliveredSeq != 5 {
		t.Fatalf("expected MarkRead(5) to keep delivered >= read (5/5), got read=%d delivered=%d", mRead5.LastReadSeq, mRead5.LastDeliveredSeq)
	}

	// PostMessage advances both last_read_seq and last_delivered_seq to the new seq.
	if _, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: sender.Member.MemberID,
		Content:  "Msg #6",
	}); err != nil {
		t.Fatalf("post #6: %v", err)
	}
	_, _, mAfterPost, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: listener.Member.MemberID,
		Content:  "Reply #7",
	})
	if err != nil {
		t.Fatalf("post #7: %v", err)
	}
	if mAfterPost.LastReadSeq != 7 || mAfterPost.LastDeliveredSeq != 7 {
		t.Fatalf("expected PostMessage to advance both cursors to 7, got read=%d delivered=%d", mAfterPost.LastReadSeq, mAfterPost.LastDeliveredSeq)
	}

	res8, _, _, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: sender.Member.MemberID,
		Content:  "Unread peer message #8",
	})
	if err != nil || !res8.Posted || res8.CurrentSeq != 8 {
		t.Fatalf("post #8: res=%+v err=%v", res8, err)
	}
	exp7 := int64(7)
	res9, _, mStalePost, err := s.PostMessage(ctx, domain.PostMessageInput{
		Room:            "general",
		MemberID:        listener.Member.MemberID,
		Content:         "Stale non-abort reply #9",
		ExpectedLastSeq: &exp7,
		AbortIfStale:    false,
	})
	if err != nil {
		t.Fatalf("stale post #9: %v", err)
	}
	if !res9.Posted || !res9.Stale || res9.CurrentSeq != 9 || len(res9.MissedMessages) != 1 || res9.MissedMessages[0].Seq != 8 {
		t.Fatalf("unexpected stale post #9 result: %+v", res9)
	}
	if mStalePost.LastReadSeq != 7 || mStalePost.LastDeliveredSeq != 9 {
		t.Fatalf("expected stale non-abort PostMessage to keep last_read_seq=7 (at expected_last_seq) while last_delivered_seq=9, got read=%d delivered=%d", mStalePost.LastReadSeq, mStalePost.LastDeliveredSeq)
	}

	// Migration test: existing database with 'working' status check but missing last_delivered_seq.
	migPath := filepath.Join(t.TempDir(), "migrate-delivered.db")
	rawDB, err := sql.Open("sqlite", migPath+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open raw migrate db: %v", err)
	}
	preDeliveredDDL := `
CREATE TABLE rooms (
    slug TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    topic TEXT NOT NULL DEFAULT '',
    paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
    archived INTEGER NOT NULL DEFAULT 0 CHECK (archived IN (0, 1)),
    max_auto_turns INTEGER NOT NULL DEFAULT 12 CHECK (max_auto_turns >= 0),
    auto_turns_used INTEGER NOT NULL DEFAULT 0 CHECK (auto_turns_used >= 0),
    latest_seq INTEGER NOT NULL DEFAULT 8 CHECK (latest_seq >= 0),
    human_last_read_seq INTEGER NOT NULL DEFAULT 0 CHECK (human_last_read_seq >= 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE members (
    member_id TEXT PRIMARY KEY,
    room_slug TEXT NOT NULL REFERENCES rooms(slug) ON DELETE CASCADE,
    agent_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    is_human INTEGER NOT NULL DEFAULT 0 CHECK (is_human IN (0, 1)),
    role TEXT NOT NULL DEFAULT '',
    client_type TEXT NOT NULL DEFAULT 'unknown',
    conversation_ref TEXT NOT NULL DEFAULT '',
    workspace TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'online' CHECK (status IN ('online', 'listening', 'thinking', 'working', 'idle', 'offline')),
    muted INTEGER NOT NULL DEFAULT 0 CHECK (muted IN (0, 1)),
    removed INTEGER NOT NULL DEFAULT 0 CHECK (removed IN (0, 1)),
    last_read_seq INTEGER NOT NULL DEFAULT 0 CHECK (last_read_seq >= 0),
    mcp_session_id TEXT NOT NULL DEFAULT '',
    joined_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL
);`
	nowTS := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := rawDB.Exec(preDeliveredDDL); err != nil {
		t.Fatalf("seed pre-delivered schema: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO rooms (slug, title, latest_seq, created_at, updated_at) VALUES ('general', 'General', 8, ?, ?)`, nowTS, nowTS); err != nil {
		t.Fatalf("seed room: %v", err)
	}
	if _, err := rawDB.Exec(`INSERT INTO members (member_id, room_slug, agent_id, display_name, last_read_seq, joined_at, last_seen_at) VALUES ('mem_mig_1', 'general', 'claude', 'Claude', 5, ?, ?)`, nowTS, nowTS); err != nil {
		t.Fatalf("seed member: %v", err)
	}
	_ = rawDB.Close()

	migStore, err := store.Open(ctx, migPath)
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	migMember, err := migStore.GetMember(ctx, "general", "mem_mig_1")
	if err != nil {
		t.Fatalf("get migrated member: %v", err)
	}
	if migMember.LastReadSeq != 5 || migMember.LastDeliveredSeq != 5 {
		t.Fatalf("expected backfilled last_delivered_seq=5, got read=%d delivered=%d", migMember.LastReadSeq, migMember.LastDeliveredSeq)
	}
	if _, err := migStore.MarkDelivered(ctx, "general", "mem_mig_1", 8); err != nil {
		t.Fatalf("advance migrated delivered seq: %v", err)
	}
	_ = migStore.Close()

	// Reopening must not overwrite last_delivered_seq back to last_read_seq.
	migStore2, err := store.Open(ctx, migPath)
	if err != nil {
		t.Fatalf("reopen migrated store: %v", err)
	}
	defer func() { _ = migStore2.Close() }()
	migMember2, err := migStore2.GetMember(ctx, "general", "mem_mig_1")
	if err != nil {
		t.Fatalf("get reopened migrated member: %v", err)
	}
	if migMember2.LastReadSeq != 5 || migMember2.LastDeliveredSeq != 8 {
		t.Fatalf("expected reopen to preserve read=5 delivered=8, got read=%d delivered=%d", migMember2.LastReadSeq, migMember2.LastDeliveredSeq)
	}
}
