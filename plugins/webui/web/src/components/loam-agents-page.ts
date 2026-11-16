// The agent list: agents are added and deleted here, and each leads to its
// settings.
import { html, LitElement } from "lit";
import { customElement, state } from "lit/decorators.js";
import { api, type AgentList, type AgentSummary } from "../api.ts";
import { stream } from "../sse.ts";
import { drawer, nav } from "../store.ts";
import { baseStyles, drawerBtnStyles, pageStyles } from "../styles.ts";

@customElement("loam-agents-page")
export class LoamAgentsPage extends LitElement {
  static override styles = [baseStyles, drawerBtnStyles, pageStyles];

  @state()
  accessor list: AgentList | null = null;

  @state()
  accessor adding = false;

  @state()
  accessor error = "";

  // the server sends the session list whenever the agents change
  #onSessions = () => this.#load();

  override connectedCallback() {
    super.connectedCallback();
    stream.addEventListener("sessions", this.#onSessions);
    this.#load();
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    stream.removeEventListener("sessions", this.#onSessions);
  }

  async #load() {
    try {
      this.list = await api.agents();
    } catch (e) {
      this.error = "讀取失敗：" + (e as Error).message;
    }
  }

  // the new agent starts with default settings, changed on its own page
  async #add() {
    this.adding = true;
    this.error = "";
    try {
      const info = await api.createAgent();
      nav.selectAgent(info.id);
    } catch (e) {
      this.error = "新增失敗：" + (e as Error).message;
    } finally {
      this.adding = false;
    }
  }

  async #delete(a: AgentSummary) {
    if (!confirm(`刪除 agent「${a.name}」？\n它的 workspace 與 session 檔案會留在磁碟上。`)) return;
    this.error = "";
    try {
      await api.deleteAgent(a.id);
      await this.#load();
    } catch (e) {
      this.error = "刪除失敗：" + (e as Error).message;
    }
  }

  override render() {
    const agents = this.list?.agents ?? [];
    return html`
      <header>
        <button class="drawer-btn" title="Agent 列表" @click=${() => drawer.set(true)}>☰</button>
        <span class="title">Agents</span>
        <span class="spacer"></span>
        <button class="icon-btn add" title="新增 Agent" ?disabled=${this.adding} @click=${() => this.#add()}>＋</button>
      </header>
      <div class="body">
        <div class="content">
          <section>
            <h4>Agents</h4>
            ${agents.length
              ? html`<div class="group">
                  ${agents.map(
                    (a) => html`
                      <div class="item">
                        <div class="main">
                          <div class="name">${a.name}</div>
                          <div class="detail">${a.model} · ${a.workspace}</div>
                        </div>
                        <button class="icon-btn" title="Agent 設定" @click=${() => nav.selectAgent(a.id)}>⚙</button>
                        <button class="icon-btn" title="刪除 Agent" @click=${() => this.#delete(a)}>🗑</button>
                      </div>
                    `,
                  )}
                </div>`
              : html`<div class="empty">${this.list ? "沒有 agent" : ""}</div>`}
            <div class="error" ?hidden=${!this.error}>${this.error}</div>
          </section>
        </div>
      </div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-agents-page": LoamAgentsPage;
  }
}
