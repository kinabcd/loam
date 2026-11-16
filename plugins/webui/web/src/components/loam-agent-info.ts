// An agent's settings, editable and saved back to the gateway config.
import { css, html, LitElement, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { api, type AgentConfig, type AgentInfo } from "../api.ts";
import { drawer, nav } from "../store.ts";
import { baseStyles, btnStyles, drawerBtnStyles } from "../styles.ts";

// the config being edited; an empty max_steps means the default
interface Form {
  model: string;
  max_steps: string;
  workspace: string;
  loam_path: string;
}

function formOf(c: AgentConfig): Form {
  return {
    model: c.model,
    max_steps: c.max_steps ? String(c.max_steps) : "",
    workspace: c.workspace,
    loam_path: c.loam_path,
  };
}

function configOf(f: Form): AgentConfig {
  return {
    model: f.model,
    max_steps: Number(f.max_steps) || 0,
    workspace: f.workspace.trim(),
    loam_path: f.loam_path.trim(),
  };
}

@customElement("loam-agent-info")
export class LoamAgentInfo extends LitElement {
  static override styles = [
    baseStyles,
    btnStyles,
    drawerBtnStyles,
    css`
      :host {
        display: block;
        padding: 24px 28px;
        overflow-y: auto;
      }
      h2 {
        margin: 0 0 16px;
      }
      .drawer-btn {
        margin-bottom: 12px;
      }
      table {
        border-collapse: collapse;
      }
      td {
        padding: 6px 18px 6px 0;
        vertical-align: top;
      }
      td:first-child {
        color: var(--muted);
        white-space: nowrap;
        vertical-align: middle;
      }
      input,
      select {
        width: 360px;
        max-width: 100%;
        background: var(--bg3);
        color: var(--text);
        border: 1px solid var(--border);
        border-radius: 6px;
        padding: 5px 8px;
        font: inherit;
      }
      input::placeholder {
        color: var(--muted);
        opacity: 0.7;
      }
      .config-error {
        color: var(--error);
        margin-top: 10px;
      }
      .new-session {
        margin-top: 24px;
        display: block;
      }
      /* narrow screens: each label sits above its field */
      @media (max-width: 700px) {
        :host {
          padding: 16px;
        }
        table,
        tbody,
        tr,
        td {
          display: block;
        }
        td {
          padding: 0 0 4px;
        }
        tr {
          margin-bottom: 10px;
        }
        input,
        select {
          width: 100%;
          font-size: 16px;
        }
      }
    `,
  ];

  @property()
  accessor agent = "";

  @state()
  accessor info: AgentInfo | null = null;

  @state()
  accessor form: Form = { model: "", max_steps: "", workspace: "", loam_path: "" };

  @state()
  accessor saving = false;

  @state()
  accessor error = "";

  override willUpdate(changed: PropertyValues<this>) {
    if (changed.has("agent")) this.#load();
  }

  async #load() {
    const agent = this.agent;
    this.info = null;
    this.error = "";
    let info: AgentInfo;
    try {
      info = await api.agent(agent);
    } catch (e) {
      this.error = "讀取失敗：" + (e as Error).message;
      return;
    }
    // the agent may have changed while fetching
    if (this.agent !== agent) return;
    this.#show(info);
  }

  #show(info: AgentInfo) {
    this.info = info;
    this.form = formOf(info.config);
    this.error = "";
  }

  #set(key: keyof Form, value: string) {
    this.form = { ...this.form, [key]: value };
  }

  get #dirty(): boolean {
    if (!this.info) return false;
    const a = configOf(this.form);
    const b = this.info.config;
    return a.model !== b.model || a.max_steps !== b.max_steps || a.workspace !== b.workspace ||
      a.loam_path !== b.loam_path;
  }

  // the selected model's context window
  get #contextWindow(): number | string {
    const m = this.info?.models.find((m) => m.selector === this.form.model);
    return m?.context_window || this.info?.default_context_window || "";
  }

  async #save(e: Event) {
    e.preventDefault();
    const agent = this.agent;
    this.saving = true;
    this.error = "";
    try {
      const info = await api.setAgentConfig(agent, configOf(this.form));
      if (this.agent === agent) this.#show(info);
    } catch (e) {
      this.error = "儲存失敗：" + (e as Error).message;
    } finally {
      this.saving = false;
    }
  }

  override render() {
    const f = this.form;
    const input = (key: keyof Form) => (e: Event) => this.#set(key, (e.target as HTMLInputElement).value);
    const loamDefault = f.workspace ? f.workspace.replace(/\/+$/, "") + "/.loam" : "";
    return html`
      <button class="drawer-btn" title="Agent 列表" @click=${() => drawer.set(true)}>☰</button>
      <h2>🤖 <span>${this.agent}</span></h2>
      <form class="agent-config" @submit=${this.#save}>
        <table>
          <tr>
            <td>Model</td>
            <td>
              <select @change=${input("model")}>
                ${(this.info?.models ?? []).map(
                  (m) => html`<option .value=${m.selector} ?selected=${m.selector === f.model}>${m.selector}</option>`,
                )}
              </select>
            </td>
          </tr>
          <tr>
            <td>Context window</td>
            <td>${this.#contextWindow}</td>
          </tr>
          <tr>
            <td>Max steps</td>
            <td>
              <input
                type="number"
                min="0"
                .value=${f.max_steps}
                placeholder=${this.info?.default_max_steps ?? ""}
                @input=${input("max_steps")}
              />
            </td>
          </tr>
          <tr>
            <td>Workspace</td>
            <td><input .value=${f.workspace} @input=${input("workspace")} /></td>
          </tr>
          <tr>
            <td>LoamPath</td>
            <td><input .value=${f.loam_path} placeholder=${loamDefault} @input=${input("loam_path")} /></td>
          </tr>
        </table>
        <div class="config-error" ?hidden=${!this.error}>${this.error}</div>
        <button class="btn" type="submit" ?disabled=${!this.#dirty || this.saving}>儲存</button>
        <button class="btn secondary" type="button" ?hidden=${!this.#dirty} @click=${() => this.info && this.#show(this.info)}>
          取消
        </button>
      </form>
      <button class="btn new-session" @click=${() => nav.newSession(this.agent)}>＋ 建立新 Session</button>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-agent-info": LoamAgentInfo;
  }
}
