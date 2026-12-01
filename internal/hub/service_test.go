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
