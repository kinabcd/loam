// Styles shared by several components. The colors are custom properties
// defined on :root in index.html, which reach into every shadow root.
import { css } from "lit";

export const baseStyles = css`
  * {
    box-sizing: border-box;
  }
  [hidden] {
    display: none !important;
  }
`;

export const btnStyles = css`
  .btn {
    background: var(--accent);
    border: none;
    color: #fff;
    border-radius: 8px;
    padding: 8px 16px;
    font-size: 14px;
    cursor: pointer;
    margin-top: 18px;
  }
  .btn:hover {
    filter: brightness(1.1);
  }
  .btn:disabled,
  .icon-btn:disabled {
    opacity: 0.4;
    cursor: default;
  }
  .btn.secondary {
    background: var(--bg3);
    color: var(--text);
    margin-left: 8px;
  }
`;

// a settings page in the main area: a header bar like the conversation's,
// then a scrolling body of sections, lists and forms
export const pageStyles = css`
  :host {
    flex: 1;
    display: flex;
    flex-direction: column;
    min-height: 0;
  }
  header {
    flex: none;
    min-height: 45px;
    padding: 8px 16px;
    border-bottom: 1px solid var(--border);
    color: var(--muted);
    font-size: 12px;
    display: flex;
    gap: 10px;
    align-items: center;
  }
  header .title {
    color: var(--text);
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  /* the page this one belongs to, leading back to it */
  header .crumb {
    background: none;
    border: none;
    padding: 0;
    color: inherit;
    font: inherit;
    cursor: pointer;
  }
  header .crumb:hover {
    color: var(--text);
  }
  .spacer {
    flex: 1;
  }
  .body {
    flex: 1;
    overflow-y: auto;
    padding: 16px 20px;
  }
  .content {
    max-width: 720px;
    margin: 0 auto;
    display: flex;
    flex-direction: column;
    gap: 18px;
  }
  h4 {
    margin: 0 0 8px;
    font-size: 12px;
    color: var(--muted);
    font-weight: 600;
  }
  input,
  select {
    width: 100%;
    min-width: 0;
    background: var(--bg);
    color: var(--text);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 5px 8px;
    font: inherit;
  }
  input:focus,
  select:focus {
    outline: none;
    border-color: var(--accent);
  }
  input[type="checkbox"] {
    width: auto;
  }
  input::placeholder {
    color: var(--muted);
    opacity: 0.7;
  }
  /* a bordered group: list rows, or a form */
  .group {
    border: 1px solid var(--border);
    border-radius: 8px;
    background: var(--bg2);
    overflow: hidden;
  }
  .group.form {
    padding: 14px;
  }
  .item {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 12px;
  }
  .item + .item {
    border-top: 1px solid var(--border);
  }
  .item .main {
    flex: 1;
    min-width: 0;
  }
  .name {
    font-weight: 600;
    word-break: break-all;
  }
  .detail {
    color: var(--muted);
    font-size: 12px;
    word-break: break-all;
  }
  .empty {
    color: var(--muted);
    font-style: italic;
  }
  /* label on the left, field on the right */
  .form-grid {
    display: grid;
    grid-template-columns: 130px minmax(0, 1fr);
    gap: 8px 14px;
    align-items: center;
  }
  .form-grid > label,
  .form-grid > .label {
    color: var(--muted);
    font-size: 12px;
  }
  /* small fields side by side, each under its label */
  .fields {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
    gap: 8px 10px;
  }
  .fields label {
    display: flex;
    flex-direction: column;
    gap: 3px;
    color: var(--muted);
    font-size: 12px;
  }
  .actions {
    display: flex;
    gap: 8px;
    margin-top: 14px;
  }
  .btn,
  .icon-btn {
    flex: none;
    background: none;
    border: 1px solid var(--border);
    color: var(--muted);
    border-radius: 6px;
    cursor: pointer;
    font: inherit;
    white-space: nowrap;
  }
  .btn {
    height: 28px;
    padding: 0 12px;
  }
  header .btn {
    height: 24px;
    padding: 0 8px;
  }
  .icon-btn {
    width: 28px;
    height: 28px;
    padding: 0;
    font-size: 14px;
    line-height: 1;
  }
  .btn:hover:not(:disabled),
  .icon-btn:hover:not(:disabled) {
    color: var(--text);
    border-color: var(--muted);
  }
  .icon-btn.primary:not(:disabled) {
    color: var(--accent);
    border-color: var(--accent);
  }
  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: #fff;
  }
  .btn.primary:hover:not(:disabled) {
    color: #fff;
    border-color: var(--accent);
    filter: brightness(1.1);
  }
  .btn:disabled {
    opacity: 0.5;
    cursor: default;
  }
  .error {
    color: var(--error);
    margin-top: 10px;
  }
  dialog {
    background: var(--bg2);
    color: var(--text);
    border: 1px solid var(--border);
    border-radius: 8px;
    padding: 16px;
    width: 340px;
    max-width: calc(100vw - 32px);
  }
  dialog::backdrop {
    background: rgba(0, 0, 0, 0.5);
  }
  dialog h4 {
    margin-bottom: 12px;
  }
  dialog .actions {
    justify-content: flex-end;
  }
  @media (max-width: 700px) {
    .body {
      padding: 12px;
    }
    .form-grid {
      grid-template-columns: minmax(0, 1fr);
      gap: 3px;
    }
    .form-grid > :nth-child(even) {
      margin-bottom: 8px;
    }
    /* iOS zooms the page on focusing smaller text */
    input,
    select {
      font-size: 16px;
    }
  }
`;

// the small outlined buttons in headers
export const iconBtnStyles = css`
  header button {
    background: none;
    border: 1px solid var(--border);
    color: var(--muted);
    border-radius: 6px;
    flex: none;
    width: 28px;
    height: 28px;
    padding: 0;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    font: inherit;
  }
  header button:hover:not(:disabled) {
    color: var(--text);
    border-color: var(--muted);
  }
  header button:disabled {
    opacity: 0.4;
    cursor: default;
  }
`;

// the buttons that open and close the sidebar; only on narrow screens, where
// the sidebar is a drawer
export const drawerBtnStyles = css`
  .drawer-btn {
    display: none;
    flex: none;
    background: none;
    border: 1px solid var(--border);
    color: var(--muted);
    border-radius: 6px;
    width: 28px;
    height: 28px;
    padding: 0;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    font: inherit;
  }
  @media (max-width: 700px) {
    .drawer-btn {
      display: inline-flex;
    }
  }
`;

// a panel on the right-hand side (tool details, editor)
export const sidePanelStyles = css`
  :host {
    position: relative;
    flex: none;
    width: var(--tw, 440px);
    min-width: 280px;
    max-width: calc(100vw - 300px - 320px);
    display: flex;
    flex-direction: column;
    background: var(--bg2);
    border-left: 1px solid var(--border);
  }
  :host([hidden]) {
    display: none;
  }
  .inner {
    display: flex;
    flex-direction: column;
    min-height: 0;
    flex: 1;
  }
  header {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 10px 12px;
    border-bottom: 1px solid var(--border);
  }
  header .spacer {
    flex: 1;
  }
  .title {
    font-weight: 600;
    word-break: break-all;
  }
  /* narrow screens: the panel covers the whole page, closed by its button */
  @media (max-width: 900px) {
    :host {
      position: fixed;
      inset: 0;
      width: 100%;
      max-width: none;
      min-width: 0;
      z-index: 10;
      border-left: none;
    }
    loam-panel-resizer {
      display: none;
    }
  }
`;

export const monoFont = css`ui-monospace, "SF Mono", Consolas, monospace`;

// rendered markdown, inside an element of class "markdown"
export const markdownStyles = css`
  .markdown > :first-child {
    margin-top: 0;
  }
  .markdown > :last-child {
    margin-bottom: 0;
  }
  .markdown p,
  .markdown ul,
  .markdown ol,
  .markdown pre,
  .markdown blockquote,
  .markdown table {
    margin: 0.5em 0;
  }
  .markdown ul,
  .markdown ol {
    padding-left: 1.5em;
  }
  .markdown h1,
  .markdown h2,
  .markdown h3,
  .markdown h4 {
    margin: 0.6em 0 0.3em;
    line-height: 1.3;
  }
  .markdown h1 {
    font-size: 1.3em;
  }
  .markdown h2 {
    font-size: 1.15em;
  }
  .markdown h3,
  .markdown h4 {
    font-size: 1.05em;
  }
  .markdown code {
    background: rgba(0, 0, 0, 0.3);
    padding: 1px 4px;
    border-radius: 4px;
    font-family: ${monoFont};
    font-size: 0.9em;
  }
  .markdown pre {
    background: rgba(0, 0, 0, 0.3);
    padding: 8px 10px;
    border-radius: 6px;
    overflow-x: auto;
  }
  .markdown pre code {
    background: none;
    padding: 0;
  }
  .markdown blockquote {
    border-left: 3px solid var(--border);
    padding-left: 10px;
    opacity: 0.85;
  }
  .markdown a {
    color: var(--accent);
  }
  /* a wide table scrolls inside its box */
  .markdown table {
    display: block;
    max-width: 100%;
    overflow-x: auto;
    border-collapse: collapse;
  }
  .markdown th,
  .markdown td {
    border: 1px solid var(--border);
    padding: 3px 8px;
    word-break: normal;
    overflow-wrap: normal;
  }
  .markdown hr {
    border: none;
    border-top: 1px solid var(--border);
  }
`;
