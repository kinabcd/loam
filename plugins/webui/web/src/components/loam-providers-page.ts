// The provider list: providers are added and deleted here, and each leads to
// its settings.
import { css, html, LitElement } from "lit";
import { customElement, query, state } from "lit/decorators.js";
import { api, ApiError, type Provider, type ProviderList } from "../api.ts";
import { drawer, nav } from "../store.ts";
import { baseStyles, drawerBtnStyles, pageStyles } from "../styles.ts";

@customElement("loam-providers-page")
export class LoamProvidersPage extends LitElement {
  static override styles = [
    baseStyles,
    drawerBtnStyles,
    pageStyles,
    css`
      .type {
        border: 1px solid var(--border);
        border-radius: 999px;
        padding: 0 8px;
        font-size: 11px;
        color: var(--muted);
        white-space: nowrap;
      }
    `,
  ];

  @state()
  accessor list: ProviderList | null = null;

  // the name typed for a new provider
  @state()
  accessor newName = "";

  @state()
  accessor adding = false;

  // what went wrong adding a provider, shown in the dialog
  @state()
  accessor addError = "";

  @state()
  accessor error = "";

  @query("dialog")
  accessor dialog!: HTMLDialogElement;

  override connectedCallback() {
    super.connectedCallback();
    this.#load();
  }

  async #load() {
    try {
      this.list = await api.providers();
    } catch (e) {
      this.error = "讀取失敗：" + (e as Error).message;
    }
  }

  #askName() {
    this.newName = "";
    this.addError = "";
    this.dialog.showModal();
  }

  // the new provider starts with default settings, changed on its own page
  async #add(e: Event) {
    e.preventDefault();
    this.adding = true;
    this.addError = "";
    try {
      const p = await api.createProvider(this.newName.trim());
      this.dialog.close();
      nav.openProvider(p.name);
    } catch (e) {
      const exists = e instanceof ApiError && e.status === 409;
      this.addError = exists ? "這個名稱已經有 provider 了" : "新增失敗：" + (e as Error).message;
    } finally {
      this.adding = false;
    }
  }

  async #delete(p: Provider) {
    if (!confirm(`刪除 provider「${p.name}」和它的 models？`)) return;
    this.error = "";
    try {
      await api.deleteProvider(p.name);
      await this.#load();
    } catch (e) {
      this.error = "刪除失敗：" + (e as Error).message;
    }
  }

  #provider(p: Provider) {
    const models = p.models.map((m) => m.name).join("、");
    return html`
      <div class="item">
        <div class="main">
          <span class="name">${p.name}</span>
          <span class="type">${p.type}</span>
          <div class="detail">${models || "沒有 model"}</div>
        </div>
        <button class="icon-btn" title="Provider 設定" @click=${() => nav.openProvider(p.name)}>⚙</button>
        <button class="icon-btn" title="刪除 Provider" @click=${() => this.#delete(p)}>🗑</button>
      </div>
    `;
  }

  override render() {
    const providers = this.list?.providers ?? [];
    return html`
      <header>
        <button class="drawer-btn" title="Agent 列表" @click=${() => drawer.set(true)}>☰</button>
        <span class="title">Providers</span>
        <span class="spacer"></span>
        <button class="icon-btn add" title="新增 Provider" @click=${() => this.#askName()}>＋</button>
      </header>
      <div class="body">
        <div class="content">
          <section>
            <h4>Providers</h4>
            ${providers.length
              ? html`<div class="group">${providers.map((p) => this.#provider(p))}</div>`
              : html`<div class="empty">${this.list ? "沒有 provider" : ""}</div>`}
            <div class="error" ?hidden=${!this.error}>${this.error}</div>
          </section>
        </div>
      </div>
      <dialog>
        <form @submit=${this.#add}>
          <h4>新增 Provider</h4>
          <input
            class="new-name"
            required
            autofocus
            placeholder="名稱"
            .value=${this.newName}
            @input=${(e: Event) => (this.newName = (e.target as HTMLInputElement).value)}
          />
          <div class="error" ?hidden=${!this.addError}>${this.addError}</div>
          <div class="actions">
            <button class="btn" type="button" @click=${() => this.dialog.close()}>取消</button>
            <button class="btn primary" type="submit" ?disabled=${this.adding}>新增</button>
          </div>
        </form>
      </dialog>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-providers-page": LoamProvidersPage;
  }
}
