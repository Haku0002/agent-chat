import React, { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import remarkMath from "remark-math";
import rehypeKatex from "rehype-katex";
import rehypeHighlight from "rehype-highlight";
import type { Components } from "react-markdown";
import type { ThemeMode } from "../types/domain";

interface MermaidBlockProps {
  chart: string;
  theme: ThemeMode;
}

let mermaidLoader: Promise<typeof import("mermaid")> | null = null;
let mermaidRenderQueue: Promise<void> = Promise.resolve();

function loadMermaid() {
  if (!mermaidLoader) {
    mermaidLoader = import("mermaid");
  }
  return mermaidLoader;
}

function enqueueMermaidRender(
  renderId: string,
  chart: string,
  theme: ThemeMode,
): Promise<string> {
  const job = mermaidRenderQueue.then(async () => {
    const mod = await loadMermaid();
    const mermaid = mod.default;
    mermaid.initialize({
      startOnLoad: false,
      securityLevel: "strict",
      theme: theme === "dark" ? "dark" : "default",
      fontFamily: '"Inter", "Segoe UI", -apple-system, sans-serif',
      flowchart: {
        useMaxWidth: true,
      },
      sequence: {
        useMaxWidth: true,
      },
    });
    const result = await mermaid.render(renderId, chart.trim());
    return result.svg;
  });
  mermaidRenderQueue = job.then(
    () => undefined,
    () => undefined,
  );
  return job;
}

function fitMermaidSvg(container: HTMLDivElement): void {
  const svg = container.querySelector("svg");
  if (!svg) return;

  // Remove empty foreignObjects (e.g. blank edge labels) that inflate Mermaid's viewBox to 2000px.
  for (const fo of Array.from(svg.querySelectorAll("foreignObject"))) {
    const hasContent = (fo.textContent ?? "").trim().length > 0 || fo.querySelector("img, svg") !== null;
    if (!hasContent) {
      fo.remove();
    }
  }

  const ctm = svg.getScreenCTM();
  if (!ctm) return;
  let inv: DOMMatrix;
  try {
    inv = ctm.inverse();
  } catch {
    return;
  }

  let minX = Number.POSITIVE_INFINITY;
  let minY = Number.POSITIVE_INFINITY;
  let maxX = Number.NEGATIVE_INFINITY;
  let maxY = Number.NEGATIVE_INFINITY;

  const elements = svg.querySelectorAll(
    "rect, circle, ellipse, polygon, path, line, polyline, text, foreignObject",
  );
  for (const el of Array.from(elements)) {
    if (el.closest("defs, marker, clipPath, mask")) continue;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 0 && rect.height <= 0) continue;

    const corners = [
      new DOMPoint(rect.left, rect.top).matrixTransform(inv),
      new DOMPoint(rect.right, rect.top).matrixTransform(inv),
      new DOMPoint(rect.left, rect.bottom).matrixTransform(inv),
      new DOMPoint(rect.right, rect.bottom).matrixTransform(inv),
    ];
    for (const pt of corners) {
      if (pt.x < minX) minX = pt.x;
      if (pt.y < minY) minY = pt.y;
      if (pt.x > maxX) maxX = pt.x;
      if (pt.y > maxY) maxY = pt.y;
    }
  }

  if (!Number.isFinite(minX) || !Number.isFinite(maxX) || maxX <= minX || maxY <= minY) {
    return;
  }

  const pad = 16;
  const vbX = Math.floor(minX - pad);
  const vbY = Math.floor(minY - pad);
  const vbW = Math.ceil(maxX - minX + pad * 2);
  const vbH = Math.ceil(maxY - minY + pad * 2);

  svg.setAttribute("viewBox", `${vbX} ${vbY} ${vbW} ${vbH}`);
  svg.setAttribute("width", "100%");
  svg.removeAttribute("height");
  svg.style.maxWidth = `${vbW}px`;
  svg.style.height = "auto";
}

const MermaidBlock: React.FC<MermaidBlockProps> = ({ chart, theme }) => {
  const reactId = useId().replace(/[^a-zA-Z0-9]/g, "");
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [svg, setSvg] = useState<string>("");
  const [error, setError] = useState<string>("");

  useEffect(() => {
    let active = true;
    setError("");
    const renderId = `mmd_${reactId}_${Date.now()}`;
    enqueueMermaidRender(renderId, chart, theme)
      .then((renderedSvg) => {
        if (active) {
          setSvg(renderedSvg);
        }
      })
      .catch((err: unknown) => {
        if (active) {
          setError(err instanceof Error ? err.message : "Failed to render Mermaid diagram");
        }
      });
    return () => {
      active = false;
    };
  }, [chart, theme, reactId]);

  useLayoutEffect(() => {
    const el = containerRef.current;
    if (!el || !svg) return;
    el.innerHTML = svg;
    fitMermaidSvg(el);
  }, [svg]);

  if (error) {
    return (
      <div className="mermaid-box">
        <div style={{ color: "var(--signal-paused)", fontSize: 12, marginBottom: 6 }}>
          Mermaid syntax error: {error}
        </div>
        <pre>
          <code>{chart}</code>
        </pre>
      </div>
    );
  }

  if (!svg) {
    return (
      <div className="mermaid-box" style={{ color: "var(--ink-tertiary)", fontSize: 12 }}>
        Rendering diagram...
      </div>
    );
  }

  return <div ref={containerRef} className="mermaid-box" />;
};

const MENTION_SPLIT_RE = /(?<![a-zA-Z0-9._-])(@[\p{L}\p{N}](?:[\p{L}\p{N}._-]{0,62}[\p{L}\p{N}_-])?)/gu;

interface MdastPosition {
  start?: { offset?: number };
  end?: { offset?: number };
}

interface MdastNode {
  type: string;
  value?: string;
  url?: string;
  title?: string | null;
  children?: MdastNode[];
  position?: MdastPosition;
}

const BARE_AUTOLINK_PREFIX_RE = /^(?:https?:\/\/|www\.)/i;
const NON_ASCII_OR_WS_RE = /[^\x21-\x7e]/;
const VALID_BARE_URL_RE =
  /^(?:https?:\/\/(?:localhost|[a-zA-Z0-9_-]+(?:\.[a-zA-Z0-9-]+)+)|www\.[a-zA-Z0-9_-]+(?:\.[a-zA-Z0-9-]+)+)(?::\d+)?(?:[/?#]|$)/i;
const TRAILING_PUNCT_RE = /^[!"',.:;?]/;
const EMBEDDED_URL_CANDIDATE_RE = /(https?:\/\/|www\.)([^\t\n\r ]+)/gi;
const CLOSING_TO_OPENING: Record<string, string> = {
  ")": "(",
  "]": "[",
  ">": "<",
  "}": "{",
};

function countChar(str: string, ch: string): number {
  let count = 0;
  for (let i = 0; i < str.length; i++) {
    if (str[i] === ch) count++;
  }
  return count;
}

function isBareAutolink(node: MdastNode): { child: MdastNode; isWww: boolean } | null {
  if (node.type !== "link" || node.title != null || !Array.isArray(node.children) || node.children.length !== 1) {
    return null;
  }
  const child = node.children[0];
  if (!child || child.type !== "text" || typeof child.value !== "string" || typeof node.url !== "string") {
    return null;
  }
  // Explicit `[label](url)` and `<url>` links wrap their label with syntax tokens,
  // whereas GFM bare autolinks share the exact byte span of their single text child.
  if (node.position && child.position) {
    if (
      node.position.start?.offset !== child.position.start?.offset ||
      node.position.end?.offset !== child.position.end?.offset
    ) {
      return null;
    }
  }

  const text = child.value;
  if (!BARE_AUTOLINK_PREFIX_RE.test(text)) {
    return null;
  }

  const url = node.url;
  const isWww = /^www\./i.test(text);
  if (url === text) {
    return { child, isWww: false };
  }
  if (isWww && url === `http://${text}`) {
    return { child, isWww: true };
  }
  try {
    const decoded = decodeURI(url);
    if (decoded === text) {
      return { child, isWww: false };
    }
    if (isWww && decoded === `http://${text}`) {
      return { child, isWww: true };
    }
  } catch {
    return null;
  }
  return null;
}

function splitBareAutolinkSuffix(
  rawText: string,
  trimTrailingPunctOnAsciiEnd = false,
): { cleanText: string; suffix: string } | null {
  const nonAsciiIdx = rawText.search(NON_ASCII_OR_WS_RE);
  let end = nonAsciiIdx === -1 ? rawText.length : nonAsciiIdx;
  const hitBoundary = nonAsciiIdx !== -1 || trimTrailingPunctOnAsciiEnd;

  while (end > 0) {
    const ch = rawText[end - 1];
    if (!ch) break;
    const openCh = CLOSING_TO_OPENING[ch];
    if (openCh) {
      const slice = rawText.slice(0, end);
      if (countChar(slice, ch) > countChar(slice, openCh)) {
        end--;
        continue;
      }
      break;
    }
    if (hitBoundary && TRAILING_PUNCT_RE.test(ch)) {
      end--;
      continue;
    }
    break;
  }

  if (end === rawText.length) {
    return null;
  }

  const cleanText = rawText.slice(0, end);
  const suffix = rawText.slice(end);
  if (!cleanText || !suffix || !VALID_BARE_URL_RE.test(cleanText)) {
    return null;
  }
  return { cleanText, suffix };
}

function splitEmbeddedBareUrls(suffix: string): MdastNode[] {
  if (!/https?:\/\/|www\./i.test(suffix)) {
    return [{ type: "text", value: suffix }];
  }

  const nodes: MdastNode[] = [];
  let cursor = 0;
  EMBEDDED_URL_CANDIDATE_RE.lastIndex = 0;

  let match: RegExpExecArray | null;
  while ((match = EMBEDDED_URL_CANDIDATE_RE.exec(suffix)) !== null) {
    const idx = match.index;
    if (idx < cursor) continue;
    if (idx > 0 && /[\da-zA-Z]/.test(suffix[idx - 1] ?? "")) {
      continue;
    }

    const candidate = match[0];
    const trimmed = splitBareAutolinkSuffix(candidate, true);
    const cleanText = trimmed ? trimmed.cleanText : candidate;
    if (!VALID_BARE_URL_RE.test(cleanText)) {
      continue;
    }

    if (idx > cursor) {
      nodes.push({ type: "text", value: suffix.slice(cursor, idx) });
    }
    const isWww = /^www\./i.test(cleanText);
    nodes.push({
      type: "link",
      title: null,
      url: isWww ? `http://${cleanText}` : cleanText,
      children: [{ type: "text", value: cleanText }],
    });

    cursor = idx + cleanText.length;
    EMBEDDED_URL_CANDIDATE_RE.lastIndex = cursor;
  }

  if (cursor === 0) {
    return [{ type: "text", value: suffix }];
  }
  if (cursor < suffix.length) {
    nodes.push({ type: "text", value: suffix.slice(cursor) });
  }
  return nodes;
}

function trimAutolinksInNode(parent: MdastNode): void {
  const children = parent.children;
  if (!Array.isArray(children) || children.length === 0) return;

  for (let i = 0; i < children.length; i++) {
    const child = children[i];
    if (!child) continue;

    const autolink = isBareAutolink(child);
    if (autolink) {
      const textNode = autolink.child;
      const split = splitBareAutolinkSuffix(textNode.value ?? "");
      if (split) {
        textNode.value = split.cleanText;
        child.url = autolink.isWww ? `http://${split.cleanText}` : split.cleanText;
        const suffixNodes = splitEmbeddedBareUrls(split.suffix);
        children.splice(i + 1, 0, ...suffixNodes);
        i += suffixNodes.length;
        continue;
      }
    }

    if (Array.isArray(child.children)) {
      trimAutolinksInNode(child);
    }
  }
}

/** Remark plugin that trims swallowed non-ASCII/CJK punctuation and unmatched trailing ASCII brackets from GFM bare autolinks. */
export function remarkTrimCjkAutolinks() {
  return (tree: MdastNode): void => {
    trimAutolinksInNode(tree);
  };
}

function highlightMentionsInNode(node: React.ReactNode, keyPrefix: string): React.ReactNode {
  if (typeof node === "string") {
    if (!node.includes("@")) return node;
    const parts = node.split(MENTION_SPLIT_RE);
    return parts.map((part, idx) => {
      if (part.startsWith("@") && part.length > 1) {
        const isAll = part.toLowerCase() === "@all" || part.toLowerCase() === "@everyone";
        return (
          <span key={`${keyPrefix}-${idx}`} className={isAll ? "mention-pill all" : "mention-pill"}>
            {part}
          </span>
        );
      }
      return <React.Fragment key={`${keyPrefix}-${idx}`}>{part}</React.Fragment>;
    });
  }
  if (Array.isArray(node)) {
    return node.map((child, idx) => (
      <React.Fragment key={`${keyPrefix}-arr-${idx}`}>
        {highlightMentionsInNode(child, `${keyPrefix}-${idx}`)}
      </React.Fragment>
    ));
  }
  return node;
}

interface MarkdownRendererProps {
  content: string;
  theme: ThemeMode;
}

export const MarkdownRenderer: React.FC<MarkdownRendererProps> = React.memo(({ content, theme }) => {
  const components: Components = useMemo(
    () => ({
      p({ children }) {
        return <p>{highlightMentionsInNode(children, "p")}</p>;
      },
      li({ children }) {
        return <li>{highlightMentionsInNode(children, "li")}</li>;
      },
      blockquote({ children }) {
        return <blockquote>{highlightMentionsInNode(children, "bq")}</blockquote>;
      },
      a({ href, children }) {
        return (
          <a href={href} target="_blank" rel="noopener noreferrer">
            {children}
          </a>
        );
      },
      code({ className, children, ...rest }) {
        const match = /language-([a-zA-Z0-9_-]+)/.exec(className ?? "");
        const lang = match?.[1]?.toLowerCase() ?? "";
        const rawText = String(children ?? "").replace(/\n$/, "");
        if (lang === "mermaid") {
          return <MermaidBlock chart={rawText} theme={theme} />;
        }
        return (
          <code className={className} {...rest}>
            {children}
          </code>
        );
      },
      pre({ children }) {
        // Avoid wrapping MermaidBlock in an extra <pre>.
        if (
          React.isValidElement(children) &&
          typeof children.props === "object" &&
          children.props !== null &&
          "className" in children.props &&
          typeof children.props.className === "string" &&
          children.props.className.includes("language-mermaid")
        ) {
          return <>{children}</>;
        }
        return <pre>{children}</pre>;
      },
    }),
    [theme],
  );

  return (
    <div className="md-content">
      <ReactMarkdown
        remarkPlugins={[remarkGfm, remarkTrimCjkAutolinks, remarkMath]}
        rehypePlugins={[rehypeKatex, [rehypeHighlight, { detect: false, ignoreMissing: true }]]}
        components={components}
      >
        {content}
      </ReactMarkdown>
    </div>
  );
});
