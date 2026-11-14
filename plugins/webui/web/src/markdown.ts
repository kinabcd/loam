import DOMPurify from "dompurify";
import { marked } from "marked";

// open links in a new tab instead of navigating away from the chat
DOMPurify.addHook("afterSanitizeAttributes", (node) => {
  if (node instanceof HTMLAnchorElement) {
    node.target = "_blank";
    node.rel = "noopener";
  }
});

// renderMarkdown turns text into sanitized HTML.
export function renderMarkdown(text: string): string {
  const html = marked.parse(text, { breaks: true, gfm: true, async: false });
  return DOMPurify.sanitize(html);
}
