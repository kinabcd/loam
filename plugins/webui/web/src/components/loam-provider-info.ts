// A provider's settings and its models, editable and saved back to the
// gateway config.
import { css, html, LitElement, nothing, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { api, type Provider, type ProviderInput, type ProviderModel } from "../api.ts";
import { drawer, nav } from "../store.ts";
import { baseStyles, drawerBtnStyles, pageStyles } from "../styles.ts";

// a model being edited; an empty field means the default
interface ModelForm {
  name: string;
  id: string;
  context_window: string;
  max_images: string;
  temperature: string;
  top_p: string;
  max_output_tokens: string;
  thinking: "" | "on" | "off";
  budget_tokens: string;
}

// the provider being edited
interface Form {
  type: string;
  base_url: string;
  has_api_key: boolean;
  // only sent when changed, so that the saved key is kept otherwise
  api_key: string;
  api_key_changed: boolean;
  // seconds; empty means the default
  response_timeout: string;
  idle_timeout: string;
  models: ModelForm[];
}

const str = (n: number | null) => (n == null ? "" : String(n));
const num = (s: string) => (s.trim() === "" ? null : Number(s));

function modelFormOf(m: ProviderModel): ModelForm {
  return {
    name: m.name,
    id: m.id,
    context_window: m.context_window ? String(m.context_window) : "",
    max_images: m.max_images ? String(m.max_images) : "",
    temperature: str(m.temperature),
    top_p: str(m.top_p),
    max_output_tokens: str(m.max_output_tokens),
    thinking: m.thinking ? (m.thinking.enabled ? "on" : "off") : "",
    budget_tokens: m.thinking?.budget_tokens ? String(m.thinking.budget_tokens) : "",
  };
}

function modelOf(f: ModelForm): ProviderModel {
  return {
    name: f.name.trim(),
    id: f.id.trim(),
    context_window: Number(f.context_window) || 0,
    max_images: Number(f.max_images) || 0,
    temperature: num(f.temperature),
    top_p: num(f.top_p),
    max_output_tokens: num(f.max_output_tokens),
    thinking: f.thinking ? { enabled: f.thinking === "on", budget_tokens: Number(f.budget_tokens) || 0 } : null,
  };
}

const emptyModel: ModelForm = {
  name: "",
  id: "",
  context_window: "",
  max_images: "",
  temperature: "",
  top_p: "",
  max_output_tokens: "",
  thinking: "",
  budget_tokens: "",
};

function formOf(p: Provider): Form {
  return {
    type: p.type,
    base_url: p.base_url,
    has_api_key: p.has_api_key,
    api_key: "",
    api_key_changed: false,
    response_timeout: p.response_timeout ? String(p.response_timeout) : "",
    idle_timeout: p.idle_timeout ? String(p.idle_timeout) : "",
    models: p.models.map(modelFormOf),
  };
}

function inputOf(f: Form): ProviderInput {
  const input: ProviderInput = {
    type: f.type,
    base_url: f.base_url.trim(),
    response_timeout: Number(f.response_timeout) || 0,
    idle_timeout: Number(f.idle_timeout) || 0,
    models: f.models.map(modelOf),
  };
  if (f.api_key_changed) input.api_key = f.api_key;
  return input;
}

@customElement("loam-provider-info")
export class LoamProviderInfo extends LitElement {
  static override styles = [
    baseStyles,
    drawerBtnStyles,
    pageStyles,
    css`
      .check {
        display: flex;
        align-items: center;
        gap: 6px;
        color: var(--muted);
        font-size: 12px;
      }
      .model-head {
        display: flex;
        align-items: center;
        margin-bottom: 8px;
      }
      .model-head h4 {
        margin: 0;
      }
      .add-model {
        align-self: flex-start;
        border-style: dashed;
      }
    `,
  ];

  // the name of the provider on show
  @property()
  accessor provider = "";

  // the saved provider, or null while it is not loaded
  @state()
  accessor saved: Provider | null = null;

  @state()
  accessor types: string[] = [];

  @state()
  accessor defaultResponseTimeout = 0;

  @state()
  accessor defaultIdleTimeout = 0;

  @state()
  accessor form: Form | null = null;

  @state()
  accessor saving = false;

  @state()
  accessor error = "";

  override willUpdate(changed: PropertyValues<this>) {
    if (changed.has("provider")) this.#load();
  }

  async #load() {
    const name = this.provider;
    this.saved = null;
    this.form = null;
    this.error = "";
    try {
      const list = await api.providers();
      // the provider may have changed while fetching
      if (this.provider !== name) return;
      const p = list.providers.find((p) => p.name === name);
      if (!p) {
        this.error = "找不到 provider：" + name;
        return;
      }
      this.types = list.types;
      this.defaultResponseTimeout = list.default_response_timeout;
      this.defaultIdleTimeout = list.default_idle_timeout;
      this.#show(p);
    } catch (e) {
      this.error = "讀取失敗：" + (e as Error).message;
    }
  }

  #show(p: Provider) {
    this.saved = p;
    this.form = formOf(p);
    this.error = "";
  }

  get #dirty(): boolean {
    if (!this.saved || !this.form) return false;
    return JSON.stringify(inputOf(this.form)) !== JSON.stringify(inputOf(formOf(this.saved)));
  }

  #set(patch: Partial<Form>) {
    if (this.form) this.form = { ...this.form, ...patch };
  }

  #setModel(i: number, patch: Partial<ModelForm>) {
    if (!this.form) return;
    this.#set({ models: this.form.models.map((m, j) => (j === i ? { ...m, ...patch } : m)) });
  }

  async #save(e: Event) {
    e.preventDefault();
    const name = this.provider;
    if (!this.form) return;
    this.saving = true;
    this.error = "";
    try {
      const p = await api.setProvider(name, inputOf(this.form));
      if (this.provider === name) this.#show(p);
    } catch (e) {
      this.error = "儲存失敗：" + (e as Error).message;
    } finally {
      this.saving = false;
    }
  }

  #modelForm(m: ModelForm, i: number) {
    const input = (key: keyof ModelForm) => (e: Event) =>
      this.#setModel(i, { [key]: (e.target as HTMLInputElement).value });
    const number = (key: keyof ModelForm, label: string, step = "1", placeholder = "預設") => html`
      <label>${label}<input type="number" min="0" step=${step} .value=${m[key]} placeholder=${placeholder} @input=${input(key)} /></label>
    `;
    return html`
      <div class="group form">
        <div class="model-head">
          <h4>${m.name || "新 Model"}</h4>
          <span class="spacer"></span>
          <button
            class="icon-btn"
            type="button"
            title="移除這個 model"
            @click=${() => this.#set({ models: this.form!.models.filter((_, j) => j !== i) })}
          >
            🗑
          </button>
        </div>
        <div class="fields">
          <label>名稱<input required .value=${m.name} @input=${input("name")} /></label>
          <label>Model ID<input required .value=${m.id} @input=${input("id")} /></label>
          ${number("context_window", "Context window")} ${number("max_images", "最多送出圖片數", "1", "不限")}
          ${number("temperature", "Temperature", "any")}
          ${number("top_p", "Top P", "any")} ${number("max_output_tokens", "Max output tokens")}
          <label>
            Thinking
            <select @change=${input("thinking")}>
              <option value="" ?selected=${m.thinking === ""}>預設</option>
              <option value="on" ?selected=${m.thinking === "on"}>開啟</option>
              <option value="off" ?selected=${m.thinking === "off"}>關閉</option>
            </select>
          </label>
          ${m.thinking === "on" ? number("budget_tokens", "Thinking budget tokens") : nothing}
        </div>
      </div>
    `;
  }

  #body(f: Form) {
    const value = (e: Event) => (e.target as HTMLInputElement).value;
    return html`
      <section>
        <h4>設定</h4>
        <div class="group form">
          <div class="form-grid">
            <label for="type">Type</label>
            <select id="type" @change=${(e: Event) => this.#set({ type: value(e) })}>
              ${this.types.map((t) => html`<option .value=${t} ?selected=${t === f.type}>${t}</option>`)}
            </select>
            <label for="base-url">Base URL</label>
            <input
              id="base-url"
              .value=${f.base_url}
              placeholder="預設"
              @input=${(e: Event) => this.#set({ base_url: value(e) })}
            />
            <label for="api-key">API key</label>
            <input
              id="api-key"
              type="password"
              autocomplete="off"
              .value=${f.api_key}
              placeholder=${f.has_api_key ? "已設定，留空表示不變" : "未設定"}
              @input=${(e: Event) => this.#set({ api_key: value(e), api_key_changed: value(e) !== "" })}
            />
            ${f.has_api_key
              ? html`<span></span>
                  <label class="check">
                    <input
                      type="checkbox"
                      .checked=${f.api_key_changed && f.api_key === ""}
                      @change=${(e: Event) =>
                        this.#set({ api_key: "", api_key_changed: (e.target as HTMLInputElement).checked })}
                    />
                    清除已儲存的 API key
                  </label>`
              : nothing}
            <label for="response-timeout">回應等候秒數</label>
            <input
              id="response-timeout"
              type="number"
              min="0"
              step="1"
              .value=${f.response_timeout}
              placeholder=${`預設 ${this.defaultResponseTimeout}`}
              title="送出請求後，等模型開始回應的上限"
              @input=${(e: Event) => this.#set({ response_timeout: value(e) })}
            />
            <label for="idle-timeout">輸出中斷秒數</label>
            <input
              id="idle-timeout"
              type="number"
              min="0"
              step="1"
              .value=${f.idle_timeout}
              placeholder=${`預設 ${this.defaultIdleTimeout}`}
              title="模型開始回應後，最多可以多久沒有輸出"
              @input=${(e: Event) => this.#set({ idle_timeout: value(e) })}
            />
          </div>
        </div>
      </section>
      <section>
        <h4>Models</h4>
        <div class="content">
          ${f.models.map((m, i) => this.#modelForm(m, i))}
          <button
            class="btn add-model"
            type="button"
            @click=${() => this.#set({ models: [...f.models, { ...emptyModel }] })}
          >
            ＋ 新增 Model
          </button>
        </div>
      </section>
    `;
  }

  override render() {
    return html`
      <header>
        <button class="drawer-btn" title="Agent 列表" @click=${() => drawer.set(true)}>☰</button>
        <button class="crumb" @click=${() => nav.openPage("providers")}>Providers</button>
        <span>/</span>
        <span class="title">${this.provider}</span>
        <span class="spacer"></span>
        <button
          class="icon-btn revert"
          title="還原"
          ?disabled=${!this.#dirty || this.saving}
          @click=${() => this.saved && this.#show(this.saved)}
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
        <form class="content provider-config" @submit=${this.#save}>
          ${this.form ? this.#body(this.form) : nothing}
          <div class="error" ?hidden=${!this.error}>${this.error}</div>
        </form>
      </div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-provider-info": LoamProviderInfo;
  }
}
