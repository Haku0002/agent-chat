package hub_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/hub"
	"github.com/agent-chat/agent-chat/internal/store"
)

func newTestService(t *testing.T) *hub.Service {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return hub.NewService(st)
}

func TestWaitForMessagesSub200msWakeupAndPresence(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)

	a1, err := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Claude", ConversationRef: "c1"})
	if err != nil {
		t.Fatalf("join a1: %v", err)
	}
	a2, err := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c2"})
	if err != nil {
		t.Fatalf("join a2: %v", err)
	}

	type waitOut struct {
		res     domain.WaitForMessagesResult
		err     error
		elapsed time.Duration
	}
	done := make(chan waitOut, 1)
	var postStart time.Time

	go func() {
		res, err := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
			Room:       "general",
			MemberID:   a2.Member.MemberID,
			AfterSeq:   0,
			TimeoutSec: 5,
		})
		done <- waitOut{res: res, err: err, elapsed: time.Since(postStart)}
	}()

	// Wait until a2 enters listening state.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if svc.Broker().ActiveWaiterCount() == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if svc.Broker().ActiveWaiterCount() != 1 {
		t.Fatalf("expected 1 active waiter")
	}
	_, members, _ := svc.WhoIsOnline(ctx, "general")
	var foundListening bool
	for _, m := range members {
		if m.MemberID == a2.Member.MemberID && m.Status == domain.StatusListening {
			foundListening = true
		}
	}
	if !foundListening {
		t.Fatalf("expected a2 status=listening while waiting, got %+v", members)
	}

	postStart = time.Now()
	if _, err := svc.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: a1.Member.MemberID,
		Content:  "Hey @Codex, thoughts on WAL mode?",
	}); err != nil {
		t.Fatalf("post message: %v", err)
	}

	out := <-done
	if out.err != nil {
		t.Fatalf("wait failed: %v", out.err)
	}
	if out.res.TimedOut || len(out.res.Messages) != 1 || out.res.Messages[0].Seq != 1 {
		t.Fatalf("unexpected wait result: %+v", out.res)
	}
	if out.elapsed > 200*time.Millisecond {
		t.Fatalf("wakeup latency too slow: %v (want < 200ms)", out.elapsed)
	}
	if svc.Broker().ActiveWaiterCount() != 0 {
		t.Fatalf("waiter leaked: count=%d", svc.Broker().ActiveWaiterCount())
	}
}

func TestPassDoesNotWakeOtherAIWaiters(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)

	a1, _ := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Claude", ConversationRef: "c1"})
	a2, _ := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c2"})

	done := make(chan domain.WaitForMessagesResult, 1)
	go func() {
		res, err := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
			Room:       "general",
			MemberID:   a2.Member.MemberID,
			AfterSeq:   0,
			TimeoutSec: 1,
		})
		if err != nil {
			t.Errorf("wait err: %v", err)
		}
		done <- res
	}()

	time.Sleep(30 * time.Millisecond)
	// a1 posts a pass -> should NOT wake a2; a2 should gracefully time out after 1s.
	if _, err := svc.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: a1.Member.MemberID,
		Kind:     domain.KindPass,
		Content:  "Agree, nothing to add",
	}); err != nil {
		t.Fatalf("post pass: %v", err)
	}

	res := <-done
	if !res.TimedOut || len(res.Messages) != 0 {
		t.Fatalf("expected waiter to ignore pass and time out cleanly, got %+v", res)
	}
}

func TestOnlyMentionsAndControlEventsAndCancelCleanup(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)

	a1, _ := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Claude", ConversationRef: "c1"})
	a2, _ := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c2"})

	// 1. only_mentions=true ignores normal msg and wakes on @Codex.
	done := make(chan domain.WaitForMessagesResult, 1)
	go func() {
		res, err := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
			Room:         "general",
			MemberID:     a2.Member.MemberID,
			AfterSeq:     0,
			TimeoutSec:   5,
			OnlyMentions: true,
		})
		if err != nil {
			t.Errorf("wait err: %v", err)
		}
		done <- res
	}()

	time.Sleep(30 * time.Millisecond)
	_, _ = svc.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: a1.Member.MemberID, Content: "General note without mention"})
	select {
	case r := <-done:
		t.Fatalf("should not have woken for non-mention: %+v", r)
	case <-time.After(80 * time.Millisecond):
	}

	_, _ = svc.PostMessage(ctx, domain.PostMessageInput{Room: "general", MemberID: a1.Member.MemberID, Content: "Ping @Codex please review"})
	select {
	case r := <-done:
		if len(r.Messages) != 1 || r.Messages[0].Seq != 2 {
			t.Fatalf("expected seq 2 mention wakeup, got %+v", r)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("timed out waiting for mention wakeup")
	}

	// 2. Room pause immediately wakes waiter with RoomEventPaused.
	pauseDone := make(chan domain.WaitForMessagesResult, 1)
	go func() {
		res, _ := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
			Room:       "general",
			MemberID:   a2.Member.MemberID,
			AfterSeq:   2,
			TimeoutSec: 5,
		})
		pauseDone <- res
	}()
	time.Sleep(30 * time.Millisecond)
	paused := true
	_, _ = svc.UpdateRoom(ctx, "general", domain.UpdateRoomInput{Paused: &paused})
	select {
	case r := <-pauseDone:
		if r.RoomEvent != domain.RoomEventPaused || !r.RoomState.Paused {
			t.Fatalf("expected paused event, got %+v", r)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("timed out waiting for pause control event")
	}

	// 3. Context cancellation cleans up waiter and transitions listening -> idle.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancelErr := make(chan error, 1)
	go func() {
		_, err := svc.WaitForMessages(cancelCtx, domain.WaitForMessagesInput{
			Room:       "general",
			MemberID:   a2.Member.MemberID,
			AfterSeq:   2,
			TimeoutSec: 30,
		})
		cancelErr <- err
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-cancelErr:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("waiter did not unblock on ctx cancel")
	}
	if svc.Broker().ActiveWaiterCount() != 0 {
		t.Fatalf("expected 0 active waiters after cancel, got %d", svc.Broker().ActiveWaiterCount())
	}
}

func findMember(t *testing.T, svc *hub.Service, room, memberID string) domain.Member {
	t.Helper()
	_, members, err := svc.WhoIsOnline(context.Background(), room)
	if err != nil {
		t.Fatalf("who is online: %v", err)
	}
	for _, m := range members {
		if m.MemberID == memberID {
			return m
		}
	}
	t.Fatalf("member %s not found in %s", memberID, room)
	return domain.Member{}
}

func TestWaitForMessagesAdvancesDeliveredWithoutRead(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)

	a1, err := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Claude", ConversationRef: "c1"})
	if err != nil {
		t.Fatalf("join a1: %v", err)
	}
	a2, err := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c2"})
	if err != nil {
		t.Fatalf("join a2: %v", err)
	}

	// 1. Fast-path WaitForMessages when message #1 already exists:
	//    advances last_delivered_seq to 1 WITHOUT advancing last_read_seq (stays 0).
	if _, err := svc.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: a1.Member.MemberID,
		Content:  "Message #1 before wait",
	}); err != nil {
		t.Fatalf("post #1: %v", err)
	}

	fastRes, err := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
		Room:       "general",
		MemberID:   a2.Member.MemberID,
		AfterSeq:   0,
		TimeoutSec: 2,
	})
	if err != nil || fastRes.TimedOut || len(fastRes.Messages) != 1 || fastRes.Messages[0].Seq != 1 {
		t.Fatalf("unexpected fast-path wait result: %+v err=%v", fastRes, err)
	}
	mAfterFast := findMember(t, svc, "general", a2.Member.MemberID)
	if mAfterFast.LastDeliveredSeq != 1 || mAfterFast.LastReadSeq != 0 {
		t.Fatalf("fast-path wait should set delivered=1 and keep read=0, got delivered=%d read=%d", mAfterFast.LastDeliveredSeq, mAfterFast.LastReadSeq)
	}

	// 2. Blocking WaitForMessages wakeup when message #2 arrives:
	//    advances last_delivered_seq to 2 WITHOUT advancing last_read_seq (still 0).
	waitDone := make(chan domain.WaitForMessagesResult, 1)
	waitErr := make(chan error, 1)
	go func() {
		res, err := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
			Room:       "general",
			MemberID:   a2.Member.MemberID,
			AfterSeq:   1,
			TimeoutSec: 5,
		})
		if err != nil {
			waitErr <- err
			return
		}
		waitDone <- res
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if svc.Broker().ActiveWaiterCount() == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if svc.Broker().ActiveWaiterCount() != 1 {
		t.Fatalf("expected 1 active waiter")
	}

	if _, err := svc.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: a1.Member.MemberID,
		Content:  "Message #2 during wait",
	}); err != nil {
		t.Fatalf("post #2: %v", err)
	}

	select {
	case err := <-waitErr:
		t.Fatalf("blocking wait failed: %v", err)
	case blockRes := <-waitDone:
		if blockRes.TimedOut || len(blockRes.Messages) != 1 || blockRes.Messages[0].Seq != 2 {
			t.Fatalf("unexpected blocking wait result: %+v", blockRes)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for blocking wait result")
	}

	mAfterBlock := findMember(t, svc, "general", a2.Member.MemberID)
	if mAfterBlock.LastDeliveredSeq != 2 || mAfterBlock.LastReadSeq != 0 {
		t.Fatalf("blocking wait should set delivered=2 and keep read=0, got delivered=%d read=%d", mAfterBlock.LastDeliveredSeq, mAfterBlock.LastReadSeq)
	}

	// 3. Messages delivered only to listener still appear unread in read_messages(member_id=...) and join_room reconnect.
	unreadRead, err := svc.ReadMessages(ctx, domain.ReadMessagesInput{
		Room:            "general",
		MemberID:        a2.Member.MemberID,
		UseMemberCursor: true,
		MarkRead:        false,
	})
	if err != nil || unreadRead.AfterSeq != 0 || unreadRead.LastReadSeq != 0 || len(unreadRead.Messages) != 2 {
		t.Fatalf("expected unread [#1,#2] from last_read_seq=0, got %+v err=%v", unreadRead, err)
	}
	rejoin, err := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c2"})
	if err != nil {
		t.Fatalf("rejoin a2: %v", err)
	}
	if rejoin.PreviousLastReadSeq != 0 || rejoin.UnreadCount != 2 || len(rejoin.UnreadMessages) != 2 {
		t.Fatalf("expected reconnect unread_messages=[#1,#2], got %+v", rejoin)
	}

	// 4. read_messages(mark_read=true) and MarkRead advance last_read_seq and keep last_delivered_seq >= last_read_seq.
	readMark, err := svc.ReadMessages(ctx, domain.ReadMessagesInput{
		Room:            "general",
		MemberID:        a2.Member.MemberID,
		UseMemberCursor: true,
		MarkRead:        true,
	})
	if err != nil || readMark.LastReadSeq != 2 || len(readMark.Messages) != 2 {
		t.Fatalf("expected read_messages(mark_read=true) to advance last_read_seq=2, got %+v err=%v", readMark, err)
	}
	mAfterMark := findMember(t, svc, "general", a2.Member.MemberID)
	if mAfterMark.LastReadSeq != 2 || mAfterMark.LastDeliveredSeq != 2 {
		t.Fatalf("expected read=2 delivered=2, got read=%d delivered=%d", mAfterMark.LastReadSeq, mAfterMark.LastDeliveredSeq)
	}

	if _, err := svc.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: a1.Member.MemberID,
		Content:  "Message #3 for explicit MarkRead",
	}); err != nil {
		t.Fatalf("post #3: %v", err)
	}
	marked, err := svc.MarkRead(ctx, "general", a2.Member.MemberID, 3)
	if err != nil {
		t.Fatalf("mark read 3: %v", err)
	}
	if marked.LastReadSeq != 3 || marked.LastDeliveredSeq != 3 {
		t.Fatalf("expected MarkRead(3) to set read=3 delivered=3, got read=%d delivered=%d", marked.LastReadSeq, marked.LastDeliveredSeq)
	}
}

func TestWaitForMessagesTimeoutStaysOnlineAndQuestionLifecycle(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)

	codex, err := svc.JoinRoom(ctx, domain.JoinRoomInput{Room: "general", AgentName: "Codex", ConversationRef: "c-timeout"})
	if err != nil {
		t.Fatalf("join codex: %v", err)
	}

	// 1. Clean WaitForMessages timeout should keep foreground polling agents 'online' (NOT snap to 'idle').
	res, err := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
		Room:       "general",
		MemberID:   codex.Member.MemberID,
		AfterSeq:   0,
		TimeoutSec: 1,
	})
	if err != nil || !res.TimedOut {
		t.Fatalf("expected clean timeout, got res=%+v err=%v", res, err)
	}
	// Within the 1.5s grace window, status stays listening (zero flap between rapid polls).
	time.Sleep(300 * time.Millisecond)
	mMid := findMember(t, svc, "general", codex.Member.MemberID)
	if mMid.Status != domain.StatusListening {
		t.Fatalf("expected status=listening within 1.5s debounce grace window, got %s", mMid.Status)
	}
	// After 1.5s debounce, status transitions cleanly to online (not idle).
	time.Sleep(1400 * time.Millisecond)
	mAfter := findMember(t, svc, "general", codex.Member.MemberID)
	if mAfter.Status != domain.StatusOnline {
		t.Fatalf("expected status=online after timeout grace window, got %s", mAfter.Status)
	}

	// 2. AskUser (blocking wait=true) wakes in <200ms when human submits AnswerQuestion.
	askDone := make(chan domain.AskUserResult, 1)
	askErr := make(chan error, 1)
	go func() {
		out, err := svc.AskUser(ctx, domain.AskUserInput{
			Room:        "general",
			MemberID:    codex.Member.MemberID,
			Title:       "Legacy file defaults",
			Description: "Choose how untouched legacy settings should load.",
			Questions: []domain.QuestionItemInput{
				{
					Prompt: "Use new defaults for untouched fields?",
					Options: []domain.QuestionOption{
						{Label: "(Recommended) Use new defaults", Description: "Apply updated defaults cleanly"},
						{Label: "Keep legacy values", Description: "Add migration compatibility shim"},
					},
				},
			},
			Wait:       true,
			TimeoutSec: 10,
		})
		if err != nil {
			askErr <- err
			return
		}
		askDone <- out
	}()

	var openQ domain.Question
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		qs, err := svc.ListQuestions(ctx, domain.ListQuestionsInput{Room: "general", Status: "open"})
		if err == nil && len(qs) == 1 {
			openQ = qs[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if openQ.ID == "" {
		t.Fatalf("expected 1 open question in #general")
	}
	if !openQ.Items[0].Options[0].Recommended || openQ.Items[0].Options[0].Label != "Use new defaults" {
		t.Fatalf("expected (Recommended) prefix parsed cleanly, got %+v", openQ.Items[0].Options[0])
	}

	roomBefore, err := svc.GetRoom(ctx, "general")
	if err != nil || roomBefore.OpenQuestionCount != 1 {
		t.Fatalf("expected open_question_count=1, got %+v err=%v", roomBefore, err)
	}

	ansStart := time.Now()
	ansRes, err := svc.AnswerQuestion(ctx, domain.AnswerQuestionInput{
		QuestionID: openQ.ID,
		AuthorName: "Haku",
		Answers: []domain.QuestionItemAnswer{
			{
				QuestionID:        openQ.Items[0].ID,
				SelectedOptionIDs: []string{openQ.Items[0].Options[0].ID},
				CustomText:        "Go ahead without shim",
			},
		},
		Note: "Ship it",
	})
	if err != nil {
		t.Fatalf("answer question: %v", err)
	}
	if ansRes.Question.Status != domain.QuestionAnswered || ansRes.Question.AnsweredBy != "Haku" || ansRes.ReplyMessage.ReplyToSeq == nil || *ansRes.ReplyMessage.ReplyToSeq != openQ.MessageSeq {
		t.Fatalf("unexpected answer result: %+v", ansRes)
	}

	select {
	case err := <-askErr:
		t.Fatalf("ask_user returned error: %v", err)
	case out := <-askDone:
		if time.Since(ansStart) > 500*time.Millisecond {
			t.Fatalf("ask_user wakeup too slow: %v", time.Since(ansStart))
		}
		if out.TimedOut || out.Question.Status != domain.QuestionAnswered || len(out.Question.Answers) != 1 || out.Question.Answers[0].SelectedLabels[0] != "Use new defaults" {
			t.Fatalf("unexpected ask_user wait result: %+v", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("ask_user did not wake up after AnswerQuestion")
	}

	roomAfter, err := svc.GetRoom(ctx, "general")
	if err != nil || roomAfter.OpenQuestionCount != 0 {
		t.Fatalf("expected open_question_count=0 after answer, got %+v err=%v", roomAfter, err)
	}

	// Verify ReadMessages hydrates updated Question state directly onto the original message.
	readRes, err := svc.ReadMessages(ctx, domain.ReadMessagesInput{Room: "general", AfterSeq: 0, Limit: 20})
	if err != nil || len(readRes.Messages) != 2 {
		t.Fatalf("expected 2 messages (question + answer reply), got %+v err=%v", readRes, err)
	}
	if readRes.Messages[0].Question == nil || readRes.Messages[0].Question.Status != domain.QuestionAnswered {
		t.Fatalf("expected hydrated answered question on seq #1, got %+v", readRes.Messages[0])
	}
}

func TestJoinRoomWorkspaceGuardAndJoinCodes(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)

	// Active member in #general from project-alpha.
	alphaLead, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Alpha-Lead",
		ConversationRef: "conv-alpha-1",
		Workspace:       `D:\work\alpha-engine`,
	})
	if err != nil {
		t.Fatalf("alpha lead join #general: %v", err)
	}
	if alphaLead.Room.JoinCode == "" {
		t.Fatalf("expected default room #general to have a non-empty join_code")
	}

	// Create #billing without explicit workspace (reproduces creating a project room in UI).
	billingRoom, err := svc.CreateRoom(ctx, domain.CreateRoomInput{
		Slug:  "billing",
		Title: "Billing Design/Review",
		Topic: "",
	})
	if err != nil {
		t.Fatalf("create #billing: %v", err)
	}
	if billingRoom.JoinCode == "" || billingRoom.JoinCode == alphaLead.Room.JoinCode {
		t.Fatalf("expected unique join_code for #billing, got %q vs %q", billingRoom.JoinCode, alphaLead.Room.JoinCode)
	}

	// 1. Brand-new agent from D:\repos\billing trying to join #general MUST be blocked with ROOM_MISMATCH suggesting #billing.
	_, err = svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Codex-Review",
		ConversationRef: "conv-billing-codex",
		Workspace:       `D:\repos\billing`,
	})
	de, ok := domain.AsError(err)
	if !ok || de.Code != domain.ErrRoomMismatch {
		t.Fatalf("expected ROOM_MISMATCH blocking #general join from billing workspace, got err=%v", err)
	}
	details, _ := de.Details.(map[string]any)
	if details["recommended_room"] != "billing" {
		t.Fatalf("expected recommended_room=billing in mismatch details, got %+v", details)
	}

	// 2. Joining by join_code alone (omitting room slug) resolves #billing cleanly.
	billingJoin, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		JoinCode:        billingRoom.JoinCode,
		AgentName:       "Codex-Review",
		ConversationRef: "conv-billing-codex",
		Workspace:       `D:\repos\billing`,
	})
	if err != nil {
		t.Fatalf("join by join_code failed: %v", err)
	}
	if billingJoin.Room.Slug != "billing" {
		t.Fatalf("expected join_code to resolve #billing, got %q", billingJoin.Room.Slug)
	}

	// 3. Conflicting room slug + join_code MUST fail with ROOM_MISMATCH.
	_, err = svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:      "general",
		JoinCode:  billingRoom.JoinCode,
		AgentName: "Confused-Bot",
	})
	if de, ok := domain.AsError(err); !ok || de.Code != domain.ErrRoomMismatch {
		t.Fatalf("expected ROOM_MISMATCH on room/join_code conflict, got err=%v", err)
	}

	// 4. Explicit bound workspace blocks unrelated workspace AND empty workspace, while allowing subdir / join_code / force.
	mobileRoom, err := svc.CreateRoom(ctx, domain.CreateRoomInput{
		Slug:      "mobile",
		Title:     "Mobile App",
		Topic:     "iOS & Android",
		Workspace: `D:\work\mobile-app`,
	})
	if err != nil {
		t.Fatalf("create #mobile: %v", err)
	}
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:      "mobile",
		AgentName: "Wrong-WS-Bot",
		Workspace: `D:\work\other`,
	}); err == nil {
		t.Fatalf("expected ROOM_MISMATCH for wrong workspace on bound room")
	}
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:      "mobile",
		AgentName: "No-WS-Bot",
	}); err == nil {
		t.Fatalf("expected ROOM_MISMATCH when omitting workspace on bound room")
	}
	// Subdirectory of bound workspace succeeds.
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:      "mobile",
		AgentName: "iOS-Dev",
		Workspace: `D:\work\mobile-app\ios`,
	}); err != nil {
		t.Fatalf("expected subdirectory workspace to match bound room, got %v", err)
	}
	// Explicit force=true overrides intentionally.
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:      "mobile",
		AgentName: "Cross-Team-Helper",
		Workspace: `D:\work\other`,
		Force:     true,
	}); err != nil {
		t.Fatalf("expected force=true to override mismatch guard, got %v", err)
	}

	// 5. Existing member rebinding in #general is never falsely blocked, even from another workspace.
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Alpha-Lead",
		ConversationRef: "conv-alpha-1",
		Workspace:       `D:\repos\billing`,
	}); err != nil {
		t.Fatalf("rebind existing member should not be blocked: %v", err)
	}

	// 6. Creating a fresh empty room #feature-x and joining from alpha-engine is NOT falsely blocked.
	if _, err := svc.CreateRoom(ctx, domain.CreateRoomInput{
		Slug:  "feature-x",
		Title: "Feature X",
		Topic: "New feature",
	}); err != nil {
		t.Fatalf("create #feature-x: %v", err)
	}
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "feature-x",
		AgentName:       "Alpha-Sub",
		ConversationRef: "conv-alpha-fx",
		Workspace:       `D:\work\alpha-engine`,
	}); err != nil {
		t.Fatalf("joining fresh empty room should not be blocked: %v", err)
	}

	// 7. Joining #general without workspace while other active rooms exist returns a non-fatal JoinWarning.
	warnJoin, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Legacy-CLI-Bot",
		ConversationRef: "conv-legacy-1",
	})
	if err != nil {
		t.Fatalf("legacy join without workspace should succeed with warning, got err=%v", err)
	}
	if warnJoin.JoinWarning == "" || len(warnJoin.OtherActiveRooms) == 0 {
		t.Fatalf("expected JoinWarning and OtherActiveRooms when multiple rooms exist, got %+v", warnJoin)
	}

	// 8. Regenerating join_code rotates the code and invalidates the old one.
	rotated, err := svc.UpdateRoom(ctx, "mobile", domain.UpdateRoomInput{RegenerateJoinCode: true})
	if err != nil {
		t.Fatalf("regenerate join_code: %v", err)
	}
	if rotated.JoinCode == "" || rotated.JoinCode == mobileRoom.JoinCode {
		t.Fatalf("expected rotated join_code to differ from %q, got %q", mobileRoom.JoinCode, rotated.JoinCode)
	}
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		JoinCode:  mobileRoom.JoinCode,
		AgentName: "Old-Code-Bot",
	}); err == nil {
		t.Fatalf("expected old join_code to fail after rotation")
	}
	if res, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		JoinCode:  rotated.JoinCode,
		AgentName: "New-Code-Bot",
	}); err != nil || res.Room.Slug != "mobile" {
		t.Fatalf("expected new rotated join_code to resolve #mobile, got res=%+v err=%v", res, err)
	}
}

func TestAutoWakeLifecycleAndGuardrails(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "autowake.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	type wakeCall struct {
		room    string
		harness string
		convRef string
		prompt  string
	}
	calls := make(chan wakeCall, 8)
	releaseFirst := make(chan struct{})
	firstBlocked := make(chan struct{}, 1)
	callCount := 0

	svc := hub.NewService(
		st,
		hub.WithWakeTimings(40*time.Millisecond, 20*time.Millisecond),
		hub.WithResumeRunner(func(rCtx context.Context, harness string, room domain.Room, member domain.Member, prompt string) (int, func() error, error) {
			callCount++
			n := callCount
			calls <- wakeCall{room: room.Slug, harness: harness, convRef: member.ConversationRef, prompt: prompt}
			return 1000 + n, func() error {
				if n == 1 {
					select {
					case firstBlocked <- struct{}{}:
					default:
					}
					<-releaseFirst
				}
				return nil
			}, nil
		}),
	)

	// Unsupported harness or missing conversation_ref rejected on join_room(auto_wake=true).
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "BadHarness",
		ClientType:      "cli",
		ConversationRef: "abc-123",
		AutoWake:        true,
	}); err == nil {
		t.Fatalf("expected auto_wake=true error for unsupported client_type")
	}
	if _, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:       "general",
		AgentName:  "NoSession",
		ClientType: "codex",
		AutoWake:   true,
	}); err == nil {
		t.Fatalf("expected auto_wake=true error when conversation_ref is empty")
	}

	// Join Codex member with auto_wake=true and real session UUID.
	codexJoin, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Codex-Reviewer",
		ClientType:      "codex",
		ConversationRef: "01999999-1111-7222-8333-444444444444",
		Workspace:       `D:\work\demo`,
		AutoWake:        true,
	})
	if err != nil {
		t.Fatalf("join codex with auto_wake: %v", err)
	}
	if !codexJoin.Member.AutoWake {
		t.Fatalf("expected auto_wake=true persisted on member")
	}

	// Peer member joins too.
	peer, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Claude-Lead",
		ClientType:      "omp",
		ConversationRef: "omp-1",
		Workspace:       `D:\work\demo`,
	})
	if err != nil {
		t.Fatalf("join peer: %v", err)
	}

	// 1. While Codex-Reviewer is StatusOnline (e.g. inspecting code mid-turn), even @mention MUST NOT auto-wake.
	if _, err := svc.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: peer.Member.MemberID,
		Content:  "@Codex-Reviewer ping while online inspecting code",
	}); err != nil {
		t.Fatalf("post mention while online: %v", err)
	}
	select {
	case c := <-calls:
		t.Fatalf("unexpected auto-wake while member is StatusOnline: %+v", c)
	case <-time.After(120 * time.Millisecond):
	}

	// Mark read for seq 1, then post a SECOND unread mention while still online ->
	// deferred during online, and MUST auto-wake as soon as set_status(idle) is called (no extra message needed!).
	_, _ = svc.MarkRead(ctx, "general", codexJoin.Member.MemberID, 1)
	if _, err := svc.PostMessage(ctx, domain.PostMessageInput{
		Room:     "general",
		MemberID: peer.Member.MemberID,
		Content:  "@Codex-Reviewer unread mention queued while online",
	}); err != nil {
		t.Fatalf("post queued mention while online: %v", err)
	}
	select {
	case c := <-calls:
		t.Fatalf("unexpected premature wake while still online: %+v", c)
	case <-time.After(120 * time.Millisecond):
	}

	// Switching to idle immediately drains the unread queued mention!
	if _, err := svc.SetStatus(ctx, "general", codexJoin.Member.MemberID, domain.StatusIdle); err != nil {
		t.Fatalf("set idle: %v", err)
	}
	select {
	case c := <-calls:
		if c.room != "general" || c.harness != "codex" || c.convRef != "01999999-1111-7222-8333-444444444444" {
			t.Fatalf("unexpected idle-handover wake call: %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected queued unread mention to auto-wake immediately after set_status(idle)")
	}
	<-firstBlocked

	// 3. Multi-room A/B/C queue preservation: join the SAME conversation_ref in #room2 AND #room3,
	//    mark both idle, and post human messages in BOTH #room2 and #room3 while wake #1 runs in #general.
	//    Must NOT overlap, AND after #general exits, BOTH #room2 AND #room3 must be drained sequentially!
	if _, err := svc.CreateRoom(ctx, domain.CreateRoomInput{Slug: "room2", Title: "Room 2", Topic: "Second room"}); err != nil {
		t.Fatalf("create room2: %v", err)
	}
	if _, err := svc.CreateRoom(ctx, domain.CreateRoomInput{Slug: "room3", Title: "Room 3", Topic: "Third room"}); err != nil {
		t.Fatalf("create room3: %v", err)
	}
	codexRoom2, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "room2",
		AgentName:       "Codex-Reviewer",
		ClientType:      "codex",
		ConversationRef: "01999999-1111-7222-8333-444444444444",
		Workspace:       `D:\work\demo`,
		AutoWake:        true,
	})
	if err != nil {
		t.Fatalf("join room2: %v", err)
	}
	codexRoom3, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "room3",
		AgentName:       "Codex-Reviewer",
		ClientType:      "codex",
		ConversationRef: "01999999-1111-7222-8333-444444444444",
		Workspace:       `D:\work\demo`,
		AutoWake:        true,
	})
	if err != nil {
		t.Fatalf("join room3: %v", err)
	}
	_, _ = svc.SetStatus(ctx, "room2", codexRoom2.Member.MemberID, domain.StatusIdle)
	_, _ = svc.SetStatus(ctx, "room3", codexRoom3.Member.MemberID, domain.StatusIdle)

	if _, err := svc.PostHumanMessage(ctx, "room2", "Owner", "Cross-room B while wake #1 in flight", domain.KindChat, nil, nil, "", "", nil); err != nil {
		t.Fatalf("post human in room2 while in flight: %v", err)
	}
	if _, err := svc.PostHumanMessage(ctx, "room3", "Owner", "Cross-room C while wake #1 in flight", domain.KindChat, nil, nil, "", "", nil); err != nil {
		t.Fatalf("post human in room3 while in flight: %v", err)
	}
	select {
	case c := <-calls:
		t.Fatalf("session-level single-flight violated across rooms; overlapping wake fired: %+v", c)
	case <-time.After(120 * time.Millisecond):
	}

	// Release wake #1 -> BOTH room2 and room3 must wake sequentially without dropping room3!
	close(releaseFirst)
	drained := make(map[string]bool)
	for i := 0; i < 2; i++ {
		select {
		case c := <-calls:
			drained[c.room] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("expected both room2 and room3 to wake sequentially; got so far: %+v", drained)
		}
	}
	if !drained["room2"] || !drained["room3"] {
		t.Fatalf("expected room2 AND room3 both woken, got %+v", drained)
	}

	// 4. Cross-room handover: if #room2 sibling is online, #general (even though idle) must NOT auto-wake
	//    until #room2 ALSO transitions to idle—at which point #general's queued unread message drains automatically!
	time.Sleep(80 * time.Millisecond)
	_, _ = svc.SetStatus(ctx, "general", codexJoin.Member.MemberID, domain.StatusIdle)
	_, _ = svc.SetStatus(ctx, "room2", codexRoom2.Member.MemberID, domain.StatusOnline)
	if _, err := svc.PostHumanMessage(ctx, "general", "Owner", "Ping #general while same session active in #room2", domain.KindChat, nil, nil, "", "", nil); err != nil {
		t.Fatalf("post human in general: %v", err)
	}
	select {
	case c := <-calls:
		t.Fatalf("expected cross-room active session in #room2 to suppress #general auto-wake, got %+v", c)
	case <-time.After(150 * time.Millisecond):
	}
	// Now last active room (#room2) transitions to idle -> queued #general message wakes automatically!
	_, _ = svc.SetStatus(ctx, "room2", codexRoom2.Member.MemberID, domain.StatusIdle)
	select {
	case c := <-calls:
		if c.room != "general" {
			t.Fatalf("expected #general queued message to wake after #room2 exited, got %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected queued #general message to wake after last active room #room2 transitioned to idle")
	}
	time.Sleep(80 * time.Millisecond)
	_, _ = svc.SetStatus(ctx, "general", codexJoin.Member.MemberID, domain.StatusIdle)

	// 4b. WaitForMessages cancellation handover: if #room2 is actively waiting in WaitForMessages,
	//     and #general receives an unread human message, canceling WaitForMessages transitions #room2
	//     to idle and drains #general's queued trigger automatically without a second message.
	_, _ = svc.MarkRead(ctx, "general", codexJoin.Member.MemberID, 999)
	waitCtx, cancelWait := context.WithCancel(ctx)
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		_, _ = svc.WaitForMessages(waitCtx, domain.WaitForMessagesInput{
			Room:       "room2",
			MemberID:   codexRoom2.Member.MemberID,
			AfterSeq:   999,
			TimeoutSec: 5,
		})
	}()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && svc.Broker().ActiveWaiterCount() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := svc.PostHumanMessage(ctx, "general", "Owner", "Ping #general while #room2 is in WaitForMessages", domain.KindChat, nil, nil, "", "", nil); err != nil {
		t.Fatalf("post human in general during wait: %v", err)
	}
	select {
	case c := <-calls:
		t.Fatalf("expected active WaitForMessages in #room2 to suppress #general auto-wake, got %+v", c)
	case <-time.After(120 * time.Millisecond):
	}
	cancelWait()
	<-waitDone
	select {
	case c := <-calls:
		if c.room != "general" {
			t.Fatalf("expected #general queued message to drain after WaitForMessages canceled to idle, got %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected queued #general wake after WaitForMessages canceled to idle")
	}
	time.Sleep(80 * time.Millisecond)
	_, _ = svc.SetStatus(ctx, "general", codexJoin.Member.MemberID, domain.StatusIdle)

	// 5. Explicit manual WakeMember triggers resume cleanly when all room memberships are idle.
	wakeRes, err := svc.WakeMember(ctx, domain.WakeMemberInput{
		Room:     "general",
		MemberID: codexJoin.Member.MemberID,
		Reason:   "Manual nudge",
		Force:    false,
	})
	if err != nil || !wakeRes.Woken || wakeRes.Harness != "codex" {
		t.Fatalf("manual WakeMember failed: res=%+v err=%v", wakeRes, err)
	}
	select {
	case <-calls:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected manual WakeMember to invoke runner")
	}

	// 6. Paused room rejects manual WakeMember with ROOM_PAUSED.
	paused := true
	if _, err := svc.UpdateRoom(ctx, "general", domain.UpdateRoomInput{Paused: &paused}); err != nil {
		t.Fatalf("pause room: %v", err)
	}
	if _, err := svc.WakeMember(ctx, domain.WakeMemberInput{
		Room:     "general",
		MemberID: codexJoin.Member.MemberID,
		Force:    true,
	}); err == nil {
		t.Fatalf("expected ROOM_PAUSED on WakeMember in paused room")
	}
}
