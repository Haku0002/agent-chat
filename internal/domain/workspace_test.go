package domain

import (
	"strings"
	"testing"
)

func TestJoinCodeFormatAndNormalize(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 64; i++ {
		code := NewJoinCode()
		if len(code) != JoinCodeLength {
			t.Fatalf("expected join code len %d, got %q", JoinCodeLength, code)
		}
		if strings.ContainsAny(code, "01OIL") {
			t.Fatalf("join code %q contains ambiguous char", code)
		}
		seen[code] = true
	}
	if len(seen) < 60 {
		t.Fatalf("expected high entropy join codes, got only %d distinct out of 64", len(seen))
	}

	norm, err := ValidateJoinCode(" #k7m-2p9 ")
	if err != nil || norm != "K7M2P9" {
		t.Fatalf("expected K7M2P9, got %q err=%v", norm, err)
	}
	if _, err := ValidateJoinCode("ab"); err == nil {
		t.Fatalf("expected short join code error")
	}
	if _, err := ValidateJoinCode("K7M$99"); err == nil {
		t.Fatalf("expected invalid symbol join code error")
	}
}

func TestWorkspaceNormalizationAndMatching(t *testing.T) {
	if !WorkspaceMatches(`D:\repos\billing`, `d:/repos/billing/`) {
		t.Fatalf("expected case/slash normalized workspace match")
	}
	if !WorkspaceMatches(`D:\repos\billing`, `D:\repos\billing\packages\core`) {
		t.Fatalf("expected subdirectory workspace match")
	}
	if WorkspaceMatches(`D:\repos\billing`, `D:\repos\billing-v2`) {
		t.Fatalf("sibling folder prefix must NOT match")
	}
	if got := WorkspaceBasename(`D:\repos\billing\`); got != "billing" {
		t.Fatalf("expected basename billing, got %q", got)
	}
	if got := WorkspaceBasename(`C:\work\Agent_Chat`); got != "agent-chat" {
		t.Fatalf("expected basename agent-chat, got %q", got)
	}
}

func TestMatchRoomsForWorkspace(t *testing.T) {
	rooms := []Room{
		{
			Slug:       "general",
			Title:      "Main Engine",
			Workspaces: []string{`D:\work\engine`},
		},
		{
			Slug:  "billing",
			Title: "Billing Design/Review",
		},
		{
			Slug:      "mobile",
			Title:     "Mobile App",
			Workspace: `D:\work\mobile-app`,
		},
		{
			Slug:      "archived-billing",
			Title:     "Old Billing",
			Workspace: `D:\repos\billing`,
			Archived:  true,
		},
	}

	// Folder basename matches #billing slug (archived room ignored).
	resBilling := MatchRoomsForWorkspace(rooms, `D:\repos\billing`)
	if resBilling.RecommendedRoom != "billing" || resBilling.Ambiguous || resBilling.MatchReason != "slug_matches_folder" {
		t.Fatalf("unexpected billing match: %+v", resBilling)
	}

	// Explicit workspace nested path beats everything.
	resMob := MatchRoomsForWorkspace(rooms, `D:\work\mobile-app\ios`)
	if resMob.RecommendedRoom != "mobile" || resMob.Ambiguous || resMob.MatchReason != "explicit_workspace_nested" {
		t.Fatalf("unexpected mobile match: %+v", resMob)
	}

	// Member workspace matches #general.
	resEng := MatchRoomsForWorkspace(rooms, `D:\work\engine`)
	if resEng.RecommendedRoom != "general" || resEng.Ambiguous || resEng.MatchReason != "member_workspace_exact" {
		t.Fatalf("unexpected engine match: %+v", resEng)
	}

	// Unrelated workspace across multiple rooms -> ambiguous=true, no blind #general recommendation.
	resOther := MatchRoomsForWorkspace(rooms, `D:\work\brand-new-project`)
	if resOther.RecommendedRoom != "" || !resOther.Ambiguous {
		t.Fatalf("expected ambiguous=true with no recommended room, got %+v", resOther)
	}
}
