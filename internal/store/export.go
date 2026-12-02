package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
)

// ExportRoomMarkdown renders a room's metadata, bound participants, decisions summary,
// and full conversation log into a clean Markdown document.
func (s *Store) ExportRoomMarkdown(ctx context.Context, slug string) (string, error) {
	room, err := s.GetRoom(ctx, slug)
	if err != nil {
		return "", err
	}
	members, err := s.ListMembers(ctx, room.Slug, true)
	if err != nil {
		return "", err
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT `+messageSelectCols+` FROM messages
		WHERE room_slug = ?
		ORDER BY seq ASC
	`, room.Slug)
	if err != nil {
		return "", fmt.Errorf("export messages: %w", err)
	}
	defer rows.Close()

	var msgs []domain.Message
	var decisions []domain.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return "", err
		}
		msgs = append(msgs, m)
		if m.IsDecision {
			decisions = append(decisions, m)
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	s.hydrateMessageQuestions(ctx, msgs)

	memberMap := make(map[string]domain.Member, len(members))
	for _, m := range members {
		memberMap[m.MemberID] = m
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# #%s — %s\n\n", room.Slug, room.Title)
	if room.Topic != "" {
		fmt.Fprintf(&b, "> **Topic / Brief:** %s\n\n", strings.ReplaceAll(room.Topic, "\n", "\n> "))
	}
	fmt.Fprintf(&b, "- **Exported At:** %s\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- **Messages:** %d (Latest Seq: `#%d`)\n", len(msgs), room.LatestSeq)
	fmt.Fprintf(&b, "- **Status:** paused=`%v`, auto_turns=`%d/%d`\n\n", room.Paused, room.AutoTurnsUsed, room.MaxAutoTurns)

	b.WriteString("## Participants & Session Bindings\n\n")
	if len(members) == 0 {
		b.WriteString("_No participants recorded._\n\n")
	} else {
		b.WriteString("| Display Name | Role | Client | Conversation Ref | Workspace | Status |\n")
		b.WriteString("| :--- | :--- | :--- | :--- | :--- | :--- |\n")
		for _, m := range members {
			status := string(m.Status)
			if m.Removed {
				status = "removed"
			} else if m.Muted {
				status += " (muted)"
			}
			fmt.Fprintf(&b, "| %s | %s | `%s` | `%s` | `%s` | %s |\n",
				escapeTableCell(m.DisplayName),
				escapeTableCell(m.Role),
				escapeTableCell(m.ClientType),
				escapeTableCell(m.ConversationRef),
				escapeTableCell(m.Workspace),
				status,
			)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Decisions\n\n")
	if len(decisions) == 0 {
		b.WriteString("_No messages marked as Decision yet._\n\n")
	} else {
		for _, d := range decisions {
			fmt.Fprintf(&b, "### Decision #%d — %s (%s)\n\n%s\n\n",
				d.Seq, d.AuthorName, d.CreatedAt.Format("2006-01-02 15:04:05 UTC"), d.Content)
		}
	}

	b.WriteString("## Transcript\n\n")
	if len(msgs) == 0 {
		b.WriteString("_No messages in this room._\n")
		return b.String(), nil
	}

	for _, m := range msgs {
		ts := m.CreatedAt.Format("2006-01-02 15:04:05 UTC")
		badges := make([]string, 0, 3)
		if m.AuthorIsHuman {
			badges = append(badges, "HUMAN")
		} else if mem, ok := memberMap[m.MemberID]; ok && mem.ClientType != "" && mem.ClientType != "unknown" {
			badges = append(badges, mem.ClientType)
		}
		if m.Kind != domain.KindChat {
			badges = append(badges, strings.ToUpper(string(m.Kind)))
		}
		if m.IsDecision && m.Kind != domain.KindDecision {
			badges = append(badges, "DECISION")
		}
		if m.CommitSHA != "" {
			badges = append(badges, "commit:"+m.CommitSHA)
		}
		if m.Question != nil {
			badges = append(badges, "QUESTION:"+string(m.Question.Status))
		}
		if m.ReviewStatus != "" {
			badges = append(badges, "review:"+string(m.ReviewStatus))
		}
		badgeStr := ""
		if len(badges) > 0 {
			badgeStr = " `[" + strings.Join(badges, " · ") + "]`"
		}
		replyStr := ""
		if m.ReplyToSeq != nil {
			replyStr = fmt.Sprintf(" _(reply to #%d)_", *m.ReplyToSeq)
		}

		fmt.Fprintf(&b, "### #%d · %s%s · %s%s\n\n%s\n",
			m.Seq, m.AuthorName, badgeStr, ts, replyStr, m.Content)
		if len(m.Attachments) > 0 {
			if strings.TrimSpace(m.Content) != "" {
				b.WriteString("\n")
			}
			for _, att := range m.Attachments {
				fmt.Fprintf(&b, "- Attachment: `%s` (%s, %d bytes) — `%s`\n", att.Name, att.Kind, att.Size, att.LocalPath)
			}
		}
		b.WriteString("\n---\n\n")
	}

	return b.String(), nil
}

func escapeTableCell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	if s == "" {
		return "-"
	}
	return s
}
