// The details of the tool selected in the conversation.
import { css, html, LitElement, nothing } from "lit";
import { customElement } from "lit/decorators.js";
import { details, loader, StoreController, tools, type ToolInfo } from "../store.ts";
import { baseStyles, iconBtnStyles, monoFont, sidePanelStyles } from "../styles.ts";
import "./loam-panel-resizer.ts";

function copy(text: string) {
  navigator.clipboard?.writeText(text).catch(() => {});
}

@customElement("loam-tool-panel")
export class LoamToolPanel extends LitElement {
  static override styles = [
    baseStyles,
    sidePanelStyles,
    iconBtnStyles,
    css`
      .tool-status {
        font-size: 12px;
        color: var(--muted);
      }
      .tool-status.error {
        color: var(--error);
      }
      .tool-status.running {
        color: var(--accent);
      }
      .tool-body {
        flex: 1;
        overflow-y: auto;
        padding: 12px;
        font-size: 12px;
      }
      h4 {
        margin: 0 0 6px;
        font-size: 12px;
        color: var(--muted);
        font-weight: 600;
        display: flex;
        align-items: center;
        gap: 8px;
      }
      .copy,
      .show-all {
        background: none;
        border: 1px solid var(--border);
        color: var(--muted);
        border-radius: 6px;
        padding: 0 6px;
        font-size: 11px;
        cursor: pointer;
      }
      .show-all {
        margin-bottom: 8px;
        padding: 2px 8px;
      }
      section {
        margin-bottom: 14px;
      }
      pre {
        margin: 0 0 8px;
        white-space: pre-wrap;
        word-break: break-word;
        font: 12px/1.45 ${monoFont};
      }
      pre.error {
        color: var(--error);
      }
      .empty {
        color: var(--muted);
        font-style: italic;
      }
    `,
  ];

  constructor() {
    super();
    new StoreController(this, [tools, details, loader]);
  }

  override willUpdate() {
    this.hidden = !tools.info;
  }

  override render() {
    const info = tools.info;
    if (!info) return nothing;
    const { tool } = info;
    const here = { kind: "tool", id: tool.id } as const;
    return html`
      <loam-panel-resizer></loam-panel-resizer>
      <div class="inner">
        <header>
          <span class="title tool-title">
            <span>${tool.emoji || "🔧"}</span>
            <span>${tool.name}</span>
          </span>
          <span class="tool-status ${info.state}">${info.status}</span>
          <span class="spacer"></span>
          <button @click=${() => details.step(here, -1)} ?disabled=${!details.neighbor(here, -1)} title="上一個">↑</button>
          <button @click=${() => details.step(here, 1)} ?disabled=${!details.neighbor(here, 1)} title="下一個">↓</button>
          <button class="close" @click=${() => tools.close()} title="關閉 (Esc)">✕</button>
        </header>
        <div class="tool-body">
          ${info.detail === "loaded" ? this.#sections(info) : this.#pending(info)}
        </div>
      </div>
    `;
  }

  #pending(info: ToolInfo) {
    if (info.detail === "loading") return html`<span class="empty">（載入中…）</span>`;
    return html`<button class="show-all" @click=${info.retry}>載入失敗，重試</button>`;
  }

  #sections(info: ToolInfo) {
    const { tool } = info;
    return html`
      <section>
        <h4>
          Input
          ${tool.input ? html`<button class="copy" @click=${() => copy(tool.input!)}>複製</button>` : nothing}
        </h4>
        ${tool.input ? html`<pre>${tool.input}</pre>` : html`<span class="empty">（無）</span>`}
      </section>
      <section>
        <h4>
          Output
          ${tool.output ? html`<button class="copy" @click=${() => copy(tool.output!)}>複製</button>` : nothing}
        </h4>
        ${info.output ? html`<pre class=${tool.is_error ? "error" : ""}>${info.output}</pre>` : nothing}
        ${info.truncated
          ? html`<button class="show-all" @click=${() => tools.showAllOutput()}>
              顯示全部（共 <span>${tool.output!.length}</span> 字元）
            </button>`
          : nothing}
        ${tool.output
          ? nothing
          : html`<span class="empty">${info.state === "running" ? "（執行中…）" : "（無）"}</span>`}
      </section>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-tool-panel": LoamToolPanel;
  }
}
