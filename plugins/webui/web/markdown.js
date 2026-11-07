import { marked } from './marked.esm.js';
import DOMPurify from './purify.es.js';

// open links in a new tab instead of navigating away from the chat
DOMPurify.addHook('afterSanitizeAttributes', node => {
  if (node.tagName === 'A') {
    node.target = '_blank';
    node.rel = 'noopener';
  }
});

export function renderMarkdown(text) {
  const html = marked.parse(text || '', { breaks: true, gfm: true });
  return DOMPurify.sanitize(html);
}
