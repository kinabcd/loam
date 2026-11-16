// The minimized files of the current selection, floating at the top right of
// the main area; a bubble opens its file in the editor again.
import { css, html, LitElement, nothing } from "lit";
import { customElement } from "lit/decorators.js";
import { emit, nav, sessionFiles, StoreController } from "../store.ts";
import { baseStyles } from "../styles.ts";

@customElement("loam-file-bubbles")
export class LoamFileBubbles extends LitElement {
  static override styles = [
    baseStyles,
    css`
      :host {
        position: absolute;
        top: 48px;
        right: 12px;
        z-index: 2;
        display: flex;
        flex-direction: column;
        align-items: flex-end;
        gap: 6px;
        /* what lies between the bubbles stays clickable */
        pointer-events: none;
      }
      button {
        pointer-events: auto;
        display: flex;
        align-items: center;
        gap: 6px;
        max-width: 180px;
        background: var(--bg3);
        border: 1px solid var(--border);
        color: var(--text);
        border-radius: 999px;
        padding: 4px 12px 4px 8px;
        font: inherit;
        font-size: 12px;
        cursor: pointer;
        box-shadow: 0 2px 8px rgba(0, 0, 0, 0.45);
      }
      button:hover {
        border-color: var(--accent);
      }
      .name {
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
      }
    `,
  ];

  constructor() {
    super();
    new StoreController(this, [sessionFiles, nav]);
  }

  override render() {
    if (!sessionFiles.shown) return nothing;
    return sessionFiles.minimized.map(
      (f) => html`
        <button title=${f.agent + ": " + f.path} @click=${() => emit("file:open", f)}>
          <span>📄</span>
          <span class="name">${f.path.split("/").pop()}</span>
        </button>
      `,
    );
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-file-bubbles": LoamFileBubbles;
  }
}
