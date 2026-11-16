// An agent's settings, editable and saved back to the gateway config.
import { html, LitElement, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { api, type AgentConfig, type AgentInfo } from "../api.ts";
import { drawer, nav } from "../store.ts";
import { baseStyles, drawerBtnStyles, pageStyles } from "../styles.ts";

// the config being edited; an empty max_steps means the default
interface Form {
  name: string;
  model: string;
  max_steps: string;
  workspace: string;
  loam_path: string;
}

function formOf(c: AgentConfig): Form {
  return {
    name: c.name,
    model: c.model,
    max_steps: c.max_steps ? String(c.max_steps) : "",
    workspace: c.workspace,
    loam_path: c.loam_path,
  };
}

function configOf(f: Form): AgentConfig {
  return {
    name: f.name.trim(),
    model: f.model,
    max_steps: Number(f.max_steps) || 0,
    workspace: f.workspace.trim(),
    loam_path: f.loam_path.trim(),
  };
}

@customElement("loam-agent-info")
export class LoamAgentInfo extends LitElement {
  static override styles = [baseStyles, drawerBtnStyles, pageStyles];

  // the id of the agent on show
  @property()
  accessor agent = "";

  @state()
  accessor info: AgentInfo | null = null;

  @state()
  accessor form: Form = { name: "", model: "", max_steps: "", workspace: "", loam_path: "" };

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
    return a.name !== b.name || a.model !== b.model || a.max_steps !== b.max_steps || a.workspace !== b.workspace ||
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
      <header>
        <button class="drawer-btn" title="Agent 列表" @click=${() => drawer.set(true)}>☰</button>
        <button class="crumb" @click=${() => nav.openPage("agents")}>Agents</button>
        <span>/</span>
        <span class="title">${this.info?.name ?? ""}</span>
        <span class="spacer"></span>
        <button
          class="icon-btn revert"
          title="還原"
          ?disabled=${!this.#dirty || this.saving}
          @click=${() => this.info && this.#show(this.info)}
        >
          ↺
        </button>
        <button
          class="icon-btn primary save"
          title="儲存"
          ?disabled=${!this.#dirty || this.saving}
          @click=${() => this.renderRoot.querySelector("form")?.requestSubmit()}
        >
          💾
        </button>
      </header>
      <div class="body">
        <div class="content">
          <section>
            <h4>設定</h4>
            <form class="group form agent-config" @submit=${this.#save}>
              <div class="form-grid">
                <label for="name">名稱</label>
                <input id="name" .value=${f.name} placeholder=${this.agent} @input=${input("name")} />
                <label for="model">Model</label>
                <select id="model" @change=${input("model")}>
                  ${(this.info?.models ?? []).map(
                    (m) => html`<option .value=${m.selector} ?selected=${m.selector === f.model}>${m.selector}</option>`,
                  )}
                </select>
                <span class="label">Context window</span>
                <span class="context-window">${this.#contextWindow}</span>
                <label for="max-steps">Max steps</label>
                <input
                  id="max-steps"
                  type="number"
                  min="0"
                  .value=${f.max_steps}
                  placeholder=${this.info?.default_max_steps ?? ""}
                  @input=${input("max_steps")}
                />
                <label for="workspace">Workspace</label>
                <input id="workspace" .value=${f.workspace} @input=${input("workspace")} />
                <label for="loam-path">LoamPath</label>
                <input id="loam-path" .value=${f.loam_path} placeholder=${loamDefault} @input=${input("loam_path")} />
              </div>
              <div class="error config-error" ?hidden=${!this.error}>${this.error}</div>
            </form>
          </section>
        </div>
      </div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-agent-info": LoamAgentInfo;
  }
}
