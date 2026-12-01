package domain

import (
	"reflect"
	"testing"
)

func TestResolveMentionsUnicodeAndMarkdownCodeExclusion(t *testing.T) {
	members := []Member{
		{MemberID: "human_general", AgentID: "human", DisplayName: "Haku-主管不是主人", IsHuman: true},
		{MemberID: "mem_codex", AgentID: "codex-reviewer", DisplayName: "Codex-Reviewer"},
		{MemberID: "mem_hydro", AgentID: "hydrogen-chatdev", DisplayName: "Hydrogen-ChatDev"},
		{MemberID: "mem_bot", AgentID: "bot", DisplayName: "Bot"},
	}

	cases := []struct {
		name    string
		content string
		want    []string
	}{
		{
			name:    "cjk display name resolves to human_general",
			content: "@Haku-主管不是主人 你好，请看下进展",
			want:    []string{"human_general"},
		},
		{
			name:    "cjk display name terminated cleanly by cjk punctuation",
			content: "请（@Haku-主管不是主人），以及@Hydrogen-ChatDev。",
			want:    []string{"human_general", "mem_hydro"},
		},
		{
			name:    "glued cjk prose after ascii handle resolves to member",
			content: "@Codex-Reviewer的反馈很准确，@all各位同步一下",
			want:    []string{"mem_codex", "all"},
		},
		{
			name:    "ascii suffix does not falsely match shorter prefix member",
			content: "ping @Bot2 please",
			want:    []string{"bot2"},
		},
		{
			name:    "inline code spans excluded from mention extraction",
			content: "正文没有点名，只是提到 `@all`、``@Hydrogen-ChatDev`` 和 `@mention` 示例。",
			want:    []string{},
		},
		{
			name:    "fenced code blocks excluded from mention extraction",
			content: "说明如下：\n```bash\nagent-chat send --content \"@all @Codex-Reviewer @Haku-主管不是主人\"\n```\n以及波浪线：\n~~~\n@all\n~~~\n真实点名：@Hydrogen-ChatDev",
			want:    []string{"mem_hydro"},
		},
		{
			name:    "unclosed stray backtick does not swallow later real mention",
			content: "这里漏了一个 ` 反引号，但后面的 @Haku-主管不是主人 仍应识别。",
			want:    []string{"human_general"},
		},
		{
			name:    "email address ignored and trailing sentence dot trimmed",
			content: "联系 dev@example.com，顺便同步 @Codex-Reviewer.",
			want:    []string{"mem_codex"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveMentions(tc.content, nil, members)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ResolveMentions(%q) = %#v, want %#v", tc.content, got, tc.want)
			}
		})
	}
}
