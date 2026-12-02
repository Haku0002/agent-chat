import assert from "node:assert/strict";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

interface TestCase {
  name: string;
  markdown: string;
  check: (html: string) => void;
}

const server = await createServer({
  server: { middlewareMode: true },
  appType: "custom",
  logLevel: "silent",
});

try {
  const mod = await server.ssrLoadModule("/src/components/MarkdownRenderer.tsx");
  const MarkdownRenderer = mod.MarkdownRenderer as React.ComponentType<{
    content: string;
    theme: "light" | "dark";
  }>;

  const renderHtml = (markdown: string): string =>
    renderToStaticMarkup(React.createElement(MarkdownRenderer, { content: markdown, theme: "dark" }));

  const cases: TestCase[] = [
    {
      name: "trailing fullwidth parens and CJK period",
      markdown: "见 https://example.com/blender/5-2）。",
      check: (html) => {
        assert.match(
          html,
          /<p>见 <a href="https:\/\/example\.com\/blender\/5-2"[^>]*>https:\/\/example\.com\/blender\/5-2<\/a>）。<\/p>/,
        );
      },
    },
    {
      name: "CJK paren followed directly by ASCII ticket ID",
      markdown: "参考 https://example.com/doc）D-048",
      check: (html) => {
        assert.match(
          html,
          /<p>参考 <a href="https:\/\/example\.com\/doc"[^>]*>https:\/\/example\.com\/doc<\/a>）D-048<\/p>/,
        );
      },
    },
    {
      name: "unmatched trailing ASCII paren before CJK",
      markdown: "（见 https://example.com/doc)）。",
      check: (html) => {
        assert.match(
          html,
          /<p>（见 <a href="https:\/\/example\.com\/doc"[^>]*>https:\/\/example\.com\/doc<\/a>\)）。<\/p>/,
        );
      },
    },
    {
      name: "balanced parens preserved inside URL path before CJK",
      markdown: "https://example.com/wiki/Foo_(bar)）。",
      check: (html) => {
        assert.match(
          html,
          /<a href="https:\/\/example\.com\/wiki\/Foo_\(bar\)"[^>]*>https:\/\/example\.com\/wiki\/Foo_\(bar\)<\/a>）。/,
        );
      },
    },
    {
      name: "balanced inner parens preserved while outer unmatched paren trimmed",
      markdown: "https://example.com/wiki/Foo_(bar))）。",
      check: (html) => {
        assert.match(
          html,
          /<a href="https:\/\/example\.com\/wiki\/Foo_\(bar\)"[^>]*>https:\/\/example\.com\/wiki\/Foo_\(bar\)<\/a>\)）。/,
        );
      },
    },
    {
      name: "balanced brackets preserved while trailing unmatched paren trimmed",
      markdown: "https://example.com/a[1])）。",
      check: (html) => {
        assert.match(
          html,
          /<a href="https:\/\/example\.com\/a%5B1%5D"[^>]*>https:\/\/example\.com\/a\[1\]<\/a>\)）。/,
        );
      },
    },
    {
      name: "unmatched trailing square and angle brackets trimmed",
      markdown: "https://example.com/doc]）。 和 https://example.com/doc>）。",
      check: (html) => {
        assert.match(
          html,
          /<a href="https:\/\/example\.com\/doc"[^>]*>https:\/\/example\.com\/doc<\/a>\]）。 和 <a href="https:\/\/example\.com\/doc"[^>]*>https:\/\/example\.com\/doc<\/a>&gt;）。/,
        );
      },
    },
    {
      name: "trailing ASCII period and unmatched paren before CJK trimmed",
      markdown: "https://example.com/doc).）。 和 https://example.com/doc.中文",
      check: (html) => {
        assert.match(
          html,
          /<a href="https:\/\/example\.com\/doc"[^>]*>https:\/\/example\.com\/doc<\/a>\)\.）。 和 <a href="https:\/\/example\.com\/doc"[^>]*>https:\/\/example\.com\/doc<\/a>\.中文/,
        );
      },
    },
    {
      name: "bare www autolink with CJK punctuation",
      markdown: "见 www.example.com/5-2）。",
      check: (html) => {
        assert.match(
          html,
          /<p>见 <a href="http:\/\/www\.example\.com\/5-2"[^>]*>www\.example\.com\/5-2<\/a>）。<\/p>/,
        );
      },
    },
    {
      name: "mention directly glued after CJK punctuation remains outside link and highlighted",
      markdown: "见 https://example.com/5-2）@verifier",
      check: (html) => {
        assert.match(
          html,
          /<a href="https:\/\/example\.com\/5-2"[^>]*>https:\/\/example\.com\/5-2<\/a>）<span class="mention-pill">@verifier<\/span>/,
        );
      },
    },
    {
      name: "multiple bare URLs separated by CJK enumeration comma",
      markdown: "参考 https://example.com/a、https://example.org/b）。",
      check: (html) => {
        assert.match(
          html,
          /<a href="https:\/\/example\.com\/a"[^>]*>https:\/\/example\.com\/a<\/a>、<a href="https:\/\/example\.org\/b"[^>]*>https:\/\/example\.org\/b<\/a>）。/,
        );
      },
    },
    {
      name: "explicit markdown links left untouched",
      markdown: "[说明](https://example.com/5-2) 与 [https://example.com/5-2）](https://example.com/5-2）) 与 <https://example.com/5-2>",
      check: (html) => {
        assert.match(html, /<a href="https:\/\/example\.com\/5-2"[^>]*>说明<\/a>/);
        assert.match(html, /<a href="https:\/\/example\.com\/5-2%EF%BC%89"[^>]*>https:\/\/example\.com\/5-2）<\/a>/);
        assert.match(html, /<a href="https:\/\/example\.com\/5-2"[^>]*>https:\/\/example\.com\/5-2<\/a>/);
      },
    },
    {
      name: "nested markdown containers (list, blockquote, bold, table)",
      markdown: [
        "- 列表 https://example.com/list）。",
        "",
        "> 引用 https://example.com/quote）。",
        "",
        "**粗体 https://example.com/bold）。**",
        "",
        "| 列 |",
        "| --- |",
        "| https://example.com/table）。 |",
      ].join("\n"),
      check: (html) => {
        for (const seg of ["list", "quote", "bold", "table"]) {
          assert.match(
            html,
            new RegExp(`<a href="https://example\\.com/${seg}"[^>]*>https://example\\.com/${seg}</a>`),
            `expected clean link for ${seg} in ${html}`,
          );
        }
      },
    },
    {
      name: "query string, port, fragment, and balanced braces preserved",
      markdown: "https://127.0.0.1:47291/path?a=1&b=2#sec）。 与 https://api.example.com/v1/users/{id}）。",
      check: (html) => {
        assert.match(
          html,
          /<a href="https:\/\/127\.0\.0\.1:47291\/path\?a=1&amp;b=2#sec"[^>]*>https:\/\/127\.0\.0\.1:47291\/path\?a=1&amp;b=2#sec<\/a>）。/,
        );
        assert.match(
          html,
          /<a href="https:\/\/api\.example\.com\/v1\/users\/%7Bid%7D"[^>]*>https:\/\/api\.example\.com\/v1\/users\/\{id\}<\/a>）。/,
        );
      },
    },
    {
      name: "all common fullwidth and CJK punctuation delimiters trimmed cleanly",
      markdown: [
        "https://example.com/1，说明",
        "https://example.com/2；说明",
        "https://example.com/3：说明",
        "https://example.com/4！",
        "https://example.com/5？",
        "【https://example.com/6】",
        "《https://example.com/7》",
        "「https://example.com/8」",
        "『https://example.com/9』",
        "“https://example.com/10”",
        "‘https://example.com/11’",
      ].join(" "),
      check: (html) => {
        for (let i = 1; i <= 11; i++) {
          assert.match(
            html,
            new RegExp(`<a href="https://example\\.com/${i}"[^>]*>https://example\\.com/${i}</a>`),
            `expected clean link /${i} in ${html}`,
          );
        }
      },
    },
    {
      name: "CJK @mention highlights full nickname and stops before CJK punctuation",
      markdown: "请 @Haku-主管不是主人，以及 @Hydrogen-ChatDev。",
      check: (html) => {
        assert.match(
          html,
          /<span class="mention-pill">@Haku-主管不是主人<\/span>，以及 <span class="mention-pill">@Hydrogen-ChatDev<\/span>。/,
        );
      },
    },
    {
      name: "inline code and fenced code @mentions are not wrapped in mention pills",
      markdown: "示例 `@all` 和 `@mention` 不会高亮。\n\n```bash\n@Haku-主管不是主人 @all\n```",
      check: (html) => {
        assert.doesNotMatch(html, /class="mention-pill/);
        assert.match(html, /<code[^>]*>@all<\/code>/);
        assert.match(html, /<code[^>]*>@mention<\/code>/);
      },
    },
    {
      name: "email address is not highlighted as a mention pill",
      markdown: "联系 dev@example.com 并同步 @Codex-Reviewer.",
      check: (html) => {
        assert.doesNotMatch(html, /@example\.com<\/span>/);
        assert.match(html, /<span class="mention-pill">@Codex-Reviewer<\/span>\./);
      },
    },
  ];

  for (const tc of cases) {
    const html = renderHtml(tc.markdown);
    tc.check(html);
    console.log(`PASS: ${tc.name}`);
  }
  const domainMod = await server.ssrLoadModule("/src/types/domain.ts");
  const parsedTyping = domainMod.parseWSEvent({
    type: "member.typing",
    room_slug: "general",
    ts: "2026-12-01T13:00:00Z",
    payload: {
      room_slug: "general",
      member_id: "human_general",
      display_name: "Haku-主管不是主人",
      is_human: true,
      typing: true,
      expires_at: "2026-12-01T13:00:06Z",
    },
  });
  assert.ok(parsedTyping && parsedTyping.type === "member.typing" && parsedTyping.payload.typing === true);
  console.log("PASS: parseWSEvent preserves member.typing events");

  const parsedQuestion = domainMod.parseWSEvent({
    type: "question.created",
    room_slug: "general",
    ts: "2026-12-02T07:45:00Z",
    payload: {
      id: "qst_test123",
      room_slug: "general",
      message_seq: 12,
      member_id: "mem_1",
      author_name: "Claude-Lead",
      title: "Choose strategy",
      items: [{ id: "q1", prompt: "Pick one", options: [{ id: "opt_1", label: "A" }], allow_custom: true }],
      status: "open",
      created_at: "2026-12-02T07:45:00Z",
    },
  });
  assert.ok(parsedQuestion && parsedQuestion.type === "question.created" && parsedQuestion.payload.id === "qst_test123");
  console.log("PASS: parseWSEvent preserves question.created events");

  const humanIds = new Set(["human_general"]);
  const humanNames = ["haku"];
  assert.strictEqual(
    domainMod.isMessageMentioningHuman(
      { seq: 10, room_slug: "general", member_id: "mem_1", author_name: "Claude", author_is_human: false, kind: "chat", content: "@Haku hi", mentions: ["human_general"], is_decision: false, created_at: "" },
      humanIds,
      humanNames,
    ),
    true,
  );
  assert.strictEqual(
    domainMod.isMessageMentioningHuman(
      { seq: 11, room_slug: "general", member_id: "mem_1", author_name: "Claude", author_is_human: false, kind: "chat", content: "old nick", mentions: ["haku-主管不是主人"], is_decision: false, created_at: "" },
      humanIds,
      humanNames,
    ),
    true,
  );
  assert.strictEqual(
    domainMod.isMessageMentioningHuman(
      { seq: 12, room_slug: "general", member_id: "human_general", author_name: "Haku", author_is_human: true, kind: "chat", content: "@all", mentions: ["all"], is_decision: false, created_at: "" },
      humanIds,
      humanNames,
    ),
    false,
  );
  console.log("PASS: isMessageMentioningHuman matches human_id, @all, and renamed nickname prefixes");
  console.log(`All ${cases.length + 3} Web UI verification cases passed.`);
} finally {
  await server.close();
}
