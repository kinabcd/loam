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
  .btn:disabled {
    opacity: 0.5;
    cursor: default;
  }
  .btn.secondary {
    background: var(--bg3);
    color: var(--text);
    margin-left: 8px;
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
