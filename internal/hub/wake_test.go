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
