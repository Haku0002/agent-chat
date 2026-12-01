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

const MENTION_SPLIT_RE = /(@[a-zA-Z0-9][a-zA-Z0-9._-]{0,63})/g;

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
        remarkPlugins={[remarkGfm, remarkMath]}
        rehypePlugins={[rehypeKatex, [rehypeHighlight, { detect: false, ignoreMissing: true }]]}
        components={components}
      >
        {content}
      </ReactMarkdown>
    </div>
  );
});
