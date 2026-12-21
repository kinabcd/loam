import DOMPurify from "dompurify";
import { marked, type Tokens } from "marked";

// open links in a new tab instead of navigating away from the chat
DOMPurify.addHook("afterSanitizeAttributes", (node) => {
  if (node instanceof HTMLAnchorElement) {
    node.target = "_blank";
    node.rel = "noopener";
  }
});

// renderMarkdown turns text into sanitized HTML.
export function renderMarkdown(text: string): string {
  return sanitize(marked.parse(text, { breaks: true, gfm: true, async: false }));
}

// A piece of a markdown document rendered on its own, with the source lines it
// comes from (1-based, inclusive).
export interface MarkdownBlock {
  start: number;
  end: number;
  html: string;
  item: boolean; // one item of a list
}

// renderMarkdownBlocks renders a document as blocks, each list item a block of
// its own, so that a block leads back to its source lines.
export function renderMarkdownBlocks(text: string): MarkdownBlock[] {
  const opts = { breaks: false, gfm: true, async: false } as const;
  const src = text.replace(/\r\n?/g, "\n");
  const tokens = marked.lexer(src, opts);
  const blocks: MarkdownBlock[] = [];
  let offset = 0;
  let line = 1;
  // the lines of raw, the next piece of the source after offset
  const locate = (raw: string): { start: number; end: number } | null => {
    const at = src.indexOf(raw, offset);
    if (at < 0) return null;
    line += countLines(src, offset, at);
    offset = at + raw.length;
    const body = raw.replace(/\n+$/, "");
    const start = line + (body.length - body.replace(/^\n+/, "").length);
    const end = line + countLines(body, 0, body.length);
    line += countLines(raw, 0, raw.length);
    return { start, end };
  };
  for (const t of tokens) {
    if (t.type === "space" || t.type === "def") {
      locate(t.raw);
      continue;
    }
    if (t.type === "list") {
      const list = t as Tokens.List;
      list.items.forEach((it, i) => {
        const at = locate(it.raw);
        if (!at) return;
        const one: Tokens.List = { ...list, raw: it.raw, items: [it], start: list.ordered ? Number(list.start || 1) + i : "" };
        blocks.push({ ...at, html: sanitize(marked.parser([one], opts)), item: true });
      });
      continue;
    }
    const at = locate(t.raw);
    if (!at) continue;
    const html = sanitize(marked.parser([t], opts));
    if (html.trim()) blocks.push({ ...at, html, item: false });
  }
  return blocks;
}

function countLines(s: string, from: number, to: number): number {
  let n = 0;
  for (let i = s.indexOf("\n", from); i >= 0 && i < to; i = s.indexOf("\n", i + 1)) n++;
  return n;
}

function sanitize(html: string): string {
  return DOMPurify.sanitize(html);
}
