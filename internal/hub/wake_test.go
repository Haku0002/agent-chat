package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
	"github.com/agent-chat/agent-chat/internal/store"
)

func TestBuildAntigravityArgsAvoidBareDashPTrap(t *testing.T) {
	wakeArgs, passStdin := buildResumeCommandArgs(
		"antigravity",
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"--leading-dash\nsecond line",
		`{"permissions":{"allow":["mcp(agent-chat)"]}}`,
	)
	if passStdin {
		t.Fatalf("expected antigravity resume args not to require stdin prompt")
	}
	wantWake := []string{
		"--output-format", "json",
		`--settings={"permissions":{"allow":["mcp(agent-chat)"]}}`,
		"--resume=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"--print=--leading-dash\nsecond line",
	}
	if !reflect.DeepEqual(wakeArgs, wantWake) {
		t.Fatalf("unexpected wake args:\ngot:  %#v\nwant: %#v", wakeArgs, wantWake)
	}

	summonArgs := buildAntigravityPrintArgs("", "join room prompt", "", true)
	wantSummon := []string{
		"--output-format", "json",
		"--dangerously-skip-permissions",
		"--print=join room prompt",
	}
	if !reflect.DeepEqual(summonArgs, wantSummon) {
		t.Fatalf("unexpected summon args:\ngot:  %#v\nwant: %#v", summonArgs, wantSummon)
	}
}

func TestBuildAntigravityMCPSettingsPreservesAndRespectsRestrictions(t *testing.T) {
	t.Run("missing settings creates allowlist", func(t *testing.T) {
		home := t.TempDir()
		encoded := buildAntigravityMCPSettings(home)
		if encoded == "" {
			t.Fatalf("expected non-empty settings JSON")
		}
		var parsed struct {
			Permissions struct {
				Allow []string `json:"allow"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal([]byte(encoded), &parsed); err != nil {
			t.Fatalf("unmarshal settings JSON: %v", err)
		}
		if !containsExactRule(parsed.Permissions.Allow, "mcp(agent-chat)") ||
			!containsExactRule(parsed.Permissions.Allow, "mcp(agent-chat/*)") {
			t.Fatalf("expected agent-chat MCP allow rules, got %#v", parsed.Permissions.Allow)
		}
	})

	t.Run("preserves existing deny and ask for other tools", func(t *testing.T) {
		home := t.TempDir()
		cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cliDir, 0o755); err != nil {
			t.Fatal(err)
		}
		orig := `{"permissions":{"allow":["command(git)"],"ask":["write_file(C:/**)"],"deny":["command(rm)"]}}`
		if err := os.WriteFile(filepath.Join(cliDir, "settings.json"), []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		encoded := buildAntigravityMCPSettings(home)
		if encoded == "" {
			t.Fatalf("expected merged settings JSON")
		}
		var parsed struct {
			Permissions map[string][]string `json:"permissions"`
		}
		if err := json.Unmarshal([]byte(encoded), &parsed); err != nil {
			t.Fatal(err)
		}
		if !containsExactRule(parsed.Permissions["deny"], "command(rm)") ||
			!containsExactRule(parsed.Permissions["ask"], "write_file(C:/**)") ||
			!containsExactRule(parsed.Permissions["allow"], "command(git)") ||
			!containsExactRule(parsed.Permissions["allow"], "mcp(agent-chat)") {
			t.Fatalf("expected preserved rules + mcp(agent-chat), got %#v", parsed.Permissions)
		}
	})

	t.Run("respects explicit mcp deny or ask", func(t *testing.T) {
		for _, ruleType := range []string{"deny", "ask"} {
			home := t.TempDir()
			cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
			if err := os.MkdirAll(cliDir, 0o755); err != nil {
				t.Fatal(err)
			}
			body := `{"permissions":{"` + ruleType + `":["mcp(agent-chat)"]}}`
			if err := os.WriteFile(filepath.Join(cliDir, "settings.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if encoded := buildAntigravityMCPSettings(home); encoded != "" {
				t.Fatalf("expected empty override when %s restricts mcp(agent-chat), got %s", ruleType, encoded)
			}
		}
	})
}

func TestParseAntigravityJSONOutcomeAndDesktopDiagnostic(t *testing.T) {
	home := t.TempDir()
	sessionID := "11111111-2222-3333-4444-555555555555"
	appConvDir := filepath.Join(home, ".gemini", "antigravity", "conversations")
	if err := os.MkdirAll(appConvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appConvDir, sessionID+".db"), []byte("app"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Clean success
	if err := parseAntigravityJSONOutcome(`{"status":"SUCCESS","response":"OK"}`, "", nil, sessionID, home); err != nil {
		t.Fatalf("expected nil on success, got %v", err)
	}

	// Silent permission denial (exit 0 with denied_actions)
	err := parseAntigravityJSONOutcome(
		`{"status":"SUCCESS","denied_actions":[{"action":"mcp","display_name":"McpTool"}]}`,
		"tool required mcp permission",
		nil,
		sessionID,
		home,
	)
	if err == nil || !strings.Contains(err.Error(), "mcp") {
		t.Fatalf("expected denied_actions error mentioning mcp, got %v", err)
	}

	// Desktop-app-only not_found diagnostic
	err = parseAntigravityJSONOutcome(
		`{"status":"ERROR","error":"failed to send message: not_found: trajectory not found"}`,
		"",
		errors.New("exit status 1"),
		sessionID,
		home,
	)
	if err == nil || !strings.Contains(err.Error(), "~/.gemini/antigravity") {
		t.Fatalf("expected Desktop App vs CLI explanation, got %v", err)
	}

	// Once imported into agy CLI store, desktop-only diagnostic clears.
	cliConvDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(cliConvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cliConvDir, sessionID+".db"), []byte("cli"), 0o600); err != nil {
		t.Fatal(err)
	}
	if diag := diagnoseAntigravityDesktopSession(sessionID, home); diag != "" {
		t.Fatalf("expected empty diagnostic once imported into cli store, got %s", diag)
	}
}

func TestWakeMemberDesktopPreflightAndWakeFailedEvent(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "hub.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// 1. Real-home desktop-app-only session blocks auto_wake=true and explains WakeMember cleanly.
	fakeHome := t.TempDir()
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("HOME", fakeHome)
	appSessionID := "22222222-3333-4444-5555-666666666666"
	appConvDir := filepath.Join(fakeHome, ".gemini", "antigravity", "conversations")
	if err := os.MkdirAll(appConvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appConvDir, appSessionID+".db"), []byte("app"), 0o600); err != nil {
		t.Fatal(err)
	}

	svcNoMock := NewService(st)
	joinedApp, err := svcNoMock.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Antigravity-IDE",
		Role:            "IDE Agent",
		ClientType:      "antigravity",
		ConversationRef: appSessionID,
	})
	if err != nil {
		t.Fatalf("join antigravity IDE agent: %v", err)
	}
	_, _ = svcNoMock.SetStatus(ctx, "general", joinedApp.Member.MemberID, domain.StatusIdle)

	autoTrue := true
	if _, err := svcNoMock.UpdateMember(ctx, "general", joinedApp.Member.MemberID, domain.UpdateMemberInput{
		AutoWake: &autoTrue,
	}); err == nil {
		t.Fatalf("expected UpdateMember(auto_wake=true) to reject desktop-app-only antigravity session")
	}

	wakeRes, err := svcNoMock.WakeMember(ctx, domain.WakeMemberInput{
		Room:     "general",
		MemberID: joinedApp.Member.MemberID,
	})
	if err != nil {
		t.Fatalf("expected structured preflight result instead of error, got %v", err)
	}
	if wakeRes.Woken || wakeRes.Status != "desktop_app_session" {
		t.Fatalf("expected status=desktop_app_session, got %+v", wakeRes)
	}

	// 2. Async resume failure emits member.wake_failed WSEvent so Web UI alerts the user.
	svcMock := NewService(st, WithResumeRunner(func(rCtx context.Context, harness string, room domain.Room, member domain.Member, prompt string) (int, func() error, error) {
		return 4321, func() error {
			return errors.New("agy denied action(s) [mcp]: headless run denied mcp")
		}, nil
	}))
	subID, evCh := svcMock.broker.SubscribeEvents()
	defer svcMock.broker.UnsubscribeEvents(subID)

	joinedCLI, err := svcMock.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Agy-CLI",
		Role:            "CLI Agent",
		ClientType:      "antigravity",
		ConversationRef: "33333333-4444-5555-6666-777777777777",
	})
	if err != nil {
		t.Fatalf("join agy CLI agent: %v", err)
	}
	_, _ = svcMock.SetStatus(ctx, "general", joinedCLI.Member.MemberID, domain.StatusIdle)

	res, err := svcMock.WakeMember(ctx, domain.WakeMemberInput{
		Room:     "general",
		MemberID: joinedCLI.Member.MemberID,
	})
	if err != nil || !res.Woken {
		t.Fatalf("expected mock WakeMember launch to succeed, got res=%+v err=%v", res, err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-evCh:
			if ev.Type == "member.wake_failed" {
				payload, ok := ev.Payload.(map[string]any)
				if !ok || payload["member_id"] != joinedCLI.Member.MemberID {
					t.Fatalf("unexpected member.wake_failed payload: %#v", ev.Payload)
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for member.wake_failed event")
		}
	}
}

func TestOfflineDisconnectsWaitersAndBlocksAutoWake(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "offline.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	wokeCount := 0
	svc := NewService(
		st,
		WithWakeTimings(30*time.Millisecond, 30*time.Millisecond),
		WithResumeRunner(func(rCtx context.Context, harness string, room domain.Room, member domain.Member, prompt string) (int, func() error, error) {
			wokeCount++
			return 999, func() error { return nil }, nil
		}),
	)

	joined, err := svc.JoinRoom(ctx, domain.JoinRoomInput{
		Room:            "general",
		AgentName:       "Codex-Worker",
		Role:            "worker",
		ClientType:      "codex",
		ConversationRef: "44444444-5555-6666-7777-888888888888",
		AutoWake:        true,
	})
	if err != nil {
		t.Fatalf("join codex worker: %v", err)
	}

	// 1. Active WaitForMessages waiter must exit immediately with RoomEventOffline when SetStatus(offline) is called,
	//    without reverting status back to idle/online.
	waitCh := make(chan domain.WaitForMessagesResult, 1)
	waitErrCh := make(chan error, 1)
	go func() {
		res, wErr := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
			Room:       "general",
			MemberID:   joined.Member.MemberID,
			AfterSeq:   0,
			TimeoutSec: 15,
		})
		waitCh <- res
		waitErrCh <- wErr
	}()

	// Wait until member is actively listening.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m, gErr := st.GetMember(ctx, "general", joined.Member.MemberID)
		if gErr == nil && m.Status == domain.StatusListening {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	offMember, err := svc.SetStatus(ctx, "general", joined.Member.MemberID, domain.StatusOffline)
	if err != nil {
		t.Fatalf("SetStatus(offline): %v", err)
	}
	if offMember.Status != domain.StatusOffline {
		t.Fatalf("expected status=offline, got %s", offMember.Status)
	}

	select {
	case res := <-waitCh:
		wErr := <-waitErrCh
		if wErr != nil {
			t.Fatalf("expected clean WaitForMessages termination on offline, got %v", wErr)
		}
		if res.RoomEvent != domain.RoomEventOffline || len(res.Messages) != 0 {
			t.Fatalf("expected room_event=offline with empty messages, got %+v", res)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("WaitForMessages did not terminate immediately on SetStatus(offline)")
	}

	// Wait past the 250ms WaitForMessages defer window to verify status stays offline.
	time.Sleep(350 * time.Millisecond)
	cur, err := st.GetMember(ctx, "general", joined.Member.MemberID)
	if err != nil || cur.Status != domain.StatusOffline {
		t.Fatalf("expected status to remain offline after waiter cleanup, got %+v err=%v", cur, err)
	}

	// 2. Subsequent WaitForMessages while offline must reject with ERR_MEMBER_OFFLINE.
	if _, err := svc.WaitForMessages(ctx, domain.WaitForMessagesInput{
		Room:       "general",
		MemberID:   joined.Member.MemberID,
		AfterSeq:   0,
		TimeoutSec: 1,
	}); err == nil {
		t.Fatalf("expected WaitForMessages while offline to fail with MEMBER_OFFLINE")
	} else if de, ok := domain.AsError(err); !ok || de.Code != domain.ErrMemberOffline {
		t.Fatalf("expected ErrMemberOffline, got %v", err)
	}

	// 3. Human posting notes + @Codex-Worker while offline MUST NOT trigger auto_wake.
	if _, err := svc.PostHumanMessage(ctx, "general", "Haku", "Offline note 1 for later", domain.KindChat, nil, nil, "", "", nil); err != nil {
		t.Fatalf("post note 1: %v", err)
	}
	if _, err := svc.PostHumanMessage(ctx, "general", "Haku", "@Codex-Worker note 2 while offline", domain.KindChat, nil, nil, "", "", nil); err != nil {
		t.Fatalf("post note 2: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if wokeCount != 0 {
		t.Fatalf("expected 0 auto-wakes while offline, got %d", wokeCount)
	}

	// 4. WakeMember without force=true must respect offline status.
	wakeRes, err := svc.WakeMember(ctx, domain.WakeMemberInput{
		Room:     "general",
		MemberID: joined.Member.MemberID,
	})
	if err != nil || wakeRes.Woken || wakeRes.Status != "offline" {
		t.Fatalf("expected non-forced WakeMember on offline to return status=offline, got res=%+v err=%v", wakeRes, err)
	}

	// 5. When the member later comes back online via ReadMessages(member_id=...), unread notes remain intact.
	unreadRes, err := svc.ReadMessages(ctx, domain.ReadMessagesInput{
		Room:     "general",
		MemberID: joined.Member.MemberID,
		MarkRead: true,
	})
	if err != nil || len(unreadRes.Messages) != 2 {
		t.Fatalf("expected both offline notes unread on return, got count=%d err=%v", len(unreadRes.Messages), err)
	}
	revived, err := st.GetMember(ctx, "general", joined.Member.MemberID)
	if err != nil || revived.Status != domain.StatusOnline {
		t.Fatalf("expected member revived to online after ReadMessages, got %+v err=%v", revived, err)
	}
}
