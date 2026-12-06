// The thinking of the message selected in the conversation.
import { css, html, LitElement, nothing } from "lit";
import { customElement, query } from "lit/decorators.js";
import type { ViewMessage } from "../api.ts";
import { details, loader, StoreController, thinking, type ThinkingInfo } from "../store.ts";
import { baseStyles, iconBtnStyles, sidePanelStyles } from "../styles.ts";
import "./loam-panel-resizer.ts";

@customElement("loam-thinking-panel")
export class LoamThinkingPanel extends LitElement {
  static override styles = [
    baseStyles,
    sidePanelStyles,
    iconBtnStyles,
    css`
      .status {
        font-size: 12px;
        color: var(--muted);
      }
      .status.running {
        color: var(--accent);
      }
      .body {
        flex: 1;
        overflow-y: auto;
        padding: 12px;
        font-size: 13px;
        line-height: 1.55;
        color: var(--muted);
        white-space: pre-wrap;
        word-break: break-word;
      }
      .empty {
        font-style: italic;
      }
      .retry {
        background: none;
        border: 1px solid var(--border);
        color: var(--muted);
        border-radius: 6px;
        padding: 2px 8px;
        font-size: 11px;
        cursor: pointer;
      }
    `,
  ];

  @query(".body")
  accessor body: HTMLElement | null = null;
  // whether the streamed thinking should keep the newest text in view
  #follow = true;
  #shown: ViewMessage | null = null;

  constructor() {
    super();
    new StoreController(this, [thinking, details, loader]);
  }

  // layout is only read once the panel is on screen: reading it while the
  // panels swap would lay out the page with neither and move the
  // conversation's scroll
  override willUpdate() {
    this.hidden = !thinking.info;
  }

  override updated() {
    const info = thinking.info;
    const b = this.body;
    if (!info || !b) {
      this.#shown = null;
      return;
    }
    if (info.message !== this.#shown) {
      this.#shown = info.message;
      this.#follow = true;
      b.scrollTop = info.running ? b.scrollHeight : 0;
    } else if (info.running && this.#follow) {
      b.scrollTop = b.scrollHeight;
    }
  }

  #onScroll() {
    const b = this.body;
    if (b) this.#follow = b.scrollHeight - b.scrollTop - b.clientHeight < 40;
  }

  #body(info: ThinkingInfo) {
    if (info.detail === "loaded") return info.message.thinking;
    if (info.detail === "loading") return html`<span class="empty">（載入中…）</span>`;
    return html`<button class="retry" @click=${() => loader.load(info.message)}>載入失敗，重試</button>`;
  }

  override render() {
    const info = thinking.info;
    if (!info) return nothing;
    const here = { kind: "thinking", message: info.message } as const;
    return html`
      <loam-panel-resizer></loam-panel-resizer>
      <div class="inner">
        <header>
          <span class="title">💭 思考</span>
          <span class="status ${info.running ? "running" : ""}">${info.running ? "思考中…" : "完成"}</span>
          <span class="spacer"></span>
          <button @click=${() => details.step(here, -1)} ?disabled=${!details.neighbor(here, -1)} title="上一個">↑</button>
          <button @click=${() => details.step(here, 1)} ?disabled=${!details.neighbor(here, 1)} title="下一個">↓</button>
          <button class="close" @click=${() => thinking.close()} title="關閉 (Esc)">✕</button>
        </header>
        <div class="body" @scroll=${this.#onScroll}>${this.#body(info)}</div>
      </div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-thinking-panel": LoamThinkingPanel;
  }
}
