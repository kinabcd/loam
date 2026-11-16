// The agent and session list on the left, with the workspace file list below
// it while an agent's files are browsed.
import { css, html, LitElement, nothing, type PropertyValues } from "lit";
import { customElement, state } from "lit/decorators.js";
import { api, type AgentView, type SessionView } from "../api.ts";
import { stream } from "../sse.ts";
import { browse, drawer, nav, StoreController } from "../store.ts";
import { baseStyles, drawerBtnStyles, iconBtnStyles } from "../styles.ts";
import "./loam-file-browser.ts";

function fmtTime(iso: string): string {
  return iso ? new Date(iso).toLocaleString() : "";
}

@customElement("loam-sidebar")
export class LoamSidebar extends LitElement {
  static override styles = [
    baseStyles,
    iconBtnStyles,
    drawerBtnStyles,
    css`
      :host {
        width: 300px;
        min-width: 220px;
        border-right: 1px solid var(--border);
        background: var(--bg2);
        overflow: hidden;
        display: flex;
        flex-direction: column;
      }
      header {
        flex: none;
        padding: 12px 14px;
        border-bottom: 1px solid var(--border);
        display: grid;
        grid-template-columns: 1fr auto 1fr;
        align-items: center;
        gap: 8px;
        font-weight: 600;
      }
      header .brand {
        display: flex;
        align-items: center;
        gap: 8px;
        min-height: 28px;
      }
      header .app-icon {
        width: 20px;
        height: 20px;
        flex: none;
      }
      header .side {
        display: flex;
      }
      header .side.right {
        justify-content: flex-end;
      }
      /* narrow screens: the sidebar is a drawer covering the whole page */
      @media (max-width: 700px) {
        :host {
          position: fixed;
          inset: 0;
          width: 100%;
          min-width: 0;
          z-index: 5;
          border-right: none;
        }
        :host(:not([open])) {
          display: none;
        }
        /* iOS zooms the page on focusing smaller text */
        .summary-edit {
          font-size: 16px;
        }
      }
      /* with the file browser open, sessions and files each take half */
      .agent-list {
        flex: 1 1 0;
        min-height: 0;
        overflow-y: auto;
      }
      loam-file-browser {
        flex: 1 1 0;
        min-height: 0;
      }
      .empty {
        padding: 14px;
        color: var(--muted);
      }
      .agent-row {
        padding: 8px 14px;
        cursor: pointer;
        font-weight: 600;
        display: flex;
        align-items: center;
        gap: 8px;
        user-select: none;
      }
      .agent-row:hover {
        background: var(--bg3);
      }
      .agent-row.selected,
      .session-row.selected {
        background: var(--bg3);
        box-shadow: inset 2px 0 0 var(--accent);
      }
      .agent-row .actions {
        margin-left: auto;
        display: flex;
        gap: 2px;
      }
      .agent-row button {
        background: none;
        border: none;
        color: var(--muted);
        cursor: pointer;
        padding: 0;
        width: 28px;
        height: 28px;
        font-size: 17px;
        display: flex;
        align-items: center;
        justify-content: center;
        flex: none;
        line-height: 1;
      }
      .agent-row button:hover {
        color: var(--text);
      }
      .session-row {
        position: relative;
        padding: 6px 14px 6px 30px;
        cursor: pointer;
        color: var(--muted);
        display: flex;
        flex-direction: column;
        gap: 1px;
        user-select: none;
      }
      .session-row:hover,
      .session-row.selected {
        background: var(--bg3);
        color: var(--text);
      }
      .summary {
        white-space: nowrap;
        overflow: hidden;
        text-overflow: ellipsis;
      }
      .working-dot {
        width: 7px;
        height: 7px;
        border-radius: 50%;
        background: var(--accent);
        flex: none;
        animation: working 1.2s infinite;
      }
      .session-row .working-dot {
        position: absolute;
        left: 16px;
        top: 12px;
      }
      @keyframes working {
        0%,
        100% {
          opacity: 0.3;
        }
        50% {
          opacity: 1;
        }
      }
      .summary-edit {
        font: inherit;
        color: var(--text);
        background: var(--bg);
        border: 1px solid var(--accent);
        border-radius: 4px;
        padding: 1px 4px;
        width: 100%;
      }
      .meta-row {
        display: flex;
        align-items: center;
        gap: 2px;
        min-height: 22px;
      }
      .edit-btn,
      .delete-btn {
        visibility: hidden;
        flex: none;
        background: none;
        border: none;
        color: var(--muted);
        cursor: pointer;
        padding: 0;
        width: 22px;
        height: 22px;
      }
      .edit-btn:hover,
      .delete-btn:hover {
        color: var(--text);
      }
      .session-row:hover .edit-btn,
      .session-row:hover .delete-btn {
        visibility: visible;
      }
      /* touch screens have no hover: the buttons stay on show */
      @media (hover: none) {
        .edit-btn,
        .delete-btn {
          visibility: visible;
        }
      }
      .meta {
        flex: 1;
        font-size: 11px;
        color: var(--muted);
      }
    `,
  ];

  @state()
  accessor agents: AgentView[] = [];

  @state()
  accessor editingSession: string | null = null;

  #editText = "";

  constructor() {
    super();
    new StoreController(this, [nav, browse, drawer]);
  }

  // the server pushes the whole list on connect and after every change
  #onSessions = (data: AgentView[]) => {
    this.agents = data;
  };

  override connectedCallback() {
    super.connectedCallback();
    stream.addEventListener("sessions", this.#onSessions);
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    stream.removeEventListener("sessions", this.#onSessions);
  }

  // the agents on show: only the one being browsed while files are open
  get #visibleAgents(): AgentView[] {
    return browse.agent ? this.agents.filter((a) => a.name === browse.agent) : this.agents;
  }

  #editSummary(s: SessionView) {
    this.#editText = s.summary || "";
    this.editingSession = s.id;
  }

  async #saveSummary(agent: string, id: string) {
    // enter and the following blur both land here; only the first saves
    if (this.editingSession !== id) return;
    this.editingSession = null;
    await api.setSummary(agent, id, this.#editText).catch(() => {});
  }

  async #deleteSession(agent: string, s: SessionView) {
    if (!confirm("刪除這個 session？\n" + (s.summary || s.id))) return;
    try {
      await api.deleteSession(agent, s.id);
    } catch (e) {
      alert("刪除失敗：" + (e as Error).message);
      return;
    }
    if (nav.session === s.id) nav.clearSession();
  }

  override willUpdate() {
    this.toggleAttribute("open", drawer.open);
  }

  override updated(changed: PropertyValues<this>) {
    // the summary to edit takes the focus
    if (changed.has("editingSession")) this.renderRoot.querySelector<HTMLInputElement>(".summary-edit")?.focus();
  }

  #session(agent: string, s: SessionView) {
    const editing = this.editingSession === s.id;
    return html`
      <div class="session-row ${nav.session === s.id ? "selected" : ""}" @click=${() => nav.selectSession(agent, s.id)}>
        ${editing
          ? html`<input
              class="summary-edit"
              .value=${this.#editText}
              @input=${(e: Event) => (this.#editText = (e.target as HTMLInputElement).value)}
              @click=${(e: Event) => e.stopPropagation()}
              @keydown=${(e: KeyboardEvent) => {
                if (e.key === "Enter") this.#saveSummary(agent, s.id);
                else if (e.key === "Escape") this.editingSession = null;
              }}
              @blur=${() => this.#saveSummary(agent, s.id)}
            />`
          : html`<span class="summary">${s.summary || s.id}</span>`}
        ${s.working ? html`<span class="working-dot" title="工作中"></span>` : nothing}
        <div class="meta-row">
          <span class="meta">${fmtTime(s.updated_at)}</span>
          ${editing
            ? nothing
            : html`
                <button
                  class="edit-btn"
                  title="編輯摘要"
                  @click=${(e: Event) => {
                    e.stopPropagation();
                    this.#editSummary(s);
                  }}
                >
                  ✎
                </button>
                ${s.working
                  ? nothing
                  : html`<button
                      class="delete-btn"
                      title="刪除 session"
                      @click=${(e: Event) => {
                        e.stopPropagation();
                        this.#deleteSession(agent, s);
                      }}
                    >
                      🗑
                    </button>`}
              `}
        </div>
      </div>
    `;
  }

  #agent(a: AgentView) {
    const stop = (fn: () => void) => (e: Event) => {
      e.stopPropagation();
      fn();
    };
    return html`
      <div>
        <div
          class="agent-row ${nav.agent === a.name && !nav.session ? "selected" : ""}"
          @click=${() => browse.set(a.name)}
        >
          <span>🤖</span>
          <span>${a.name}</span>
          ${a.sessions.some((s) => s.working) ? html`<span class="working-dot" title="工作中"></span>` : nothing}
          <div class="actions">
            <button class="settings-btn" title="Agent 設定" @click=${stop(() => nav.selectAgent(a.name))}>⚙</button>
            <button class="new-btn" title="建立新 Session" @click=${stop(() => nav.newSession(a.name))}>＋</button>
          </div>
        </div>
        ${a.sessions.map((s) => this.#session(a.name, s))}
      </div>
    `;
  }

  override render() {
    return html`
      <header>
        <div class="side">
          ${browse.agent
            ? html`<button title="返回 Agent 列表" @click=${() => browse.set(null)}>←</button>`
            : nothing}
        </div>
        <div class="brand">
          <img class="app-icon" src="/icon.svg" alt="" />
          <span>LoAM</span>
        </div>
        <div class="side right">
          ${nav.agent
            ? html`<button class="drawer-btn" title="關閉列表" @click=${() => drawer.set(false)}>✕</button>`
            : nothing}
        </div>
      </header>
      <div class="agent-list">
        ${this.#visibleAgents.map((a) => this.#agent(a))}
        ${!browse.agent && this.agents.length === 0 ? html`<div class="empty">沒有 agent</div>` : nothing}
      </div>
      ${browse.agent
        ? html`<loam-file-browser class="file-pane" .agent=${browse.agent}></loam-file-browser>`
        : nothing}
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-sidebar": LoamSidebar;
  }
}
