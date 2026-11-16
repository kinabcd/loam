// The page layout: the sidebar, the main area (agent info or conversation)
// and the right-hand panel.
import { css, html, LitElement } from "lit";
import { customElement } from "lit/decorators.js";
import type { AgentView } from "../api.ts";
import { stream } from "../sse.ts";
import { nav, panel, sessionFiles, StoreController, tools } from "../store.ts";
import "./loam-sidebar.ts";
import "./loam-agent-info.ts";
import "./loam-chat.ts";
import "./loam-editor.ts";
import "./loam-file-bubbles.ts";
import "./loam-tool-panel.ts";

@customElement("loam-app")
export class LoamApp extends LitElement {
  static override styles = css`
    :host {
      display: flex;
      height: 100vh;
      height: 100dvh;
      overflow: hidden;
    }
    main {
      position: relative;
      flex: 1;
      display: flex;
      flex-direction: column;
      min-width: 0;
    }
    .placeholder {
      margin: auto;
      color: var(--muted);
      text-align: center;
    }
  `;

  constructor() {
    super();
    new StoreController(this, [nav, panel]);
  }

  #onKeydown = (e: KeyboardEvent) => {
    if (e.key === "Escape") tools.close();
  };

  #onSessions = (agents: AgentView[]) => {
    sessionFiles.prune(new Set(agents.flatMap((a) => a.sessions.map((s) => a.name + "/" + s.id))));
  };

  override connectedCallback() {
    super.connectedCallback();
    window.addEventListener("keydown", this.#onKeydown);
    stream.addEventListener("sessions", this.#onSessions);
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    window.removeEventListener("keydown", this.#onKeydown);
    stream.removeEventListener("sessions", this.#onSessions);
  }

  override updated() {
    // the side panels' width
    this.style.setProperty("--tw", panel.width + "px");
  }

  #main() {
    if (!nav.agent) return html`<div class="placeholder">從左邊選取一個 Agent 或 Session</div>`;
    if (!nav.session) return html`<loam-agent-info .agent=${nav.agent}></loam-agent-info>`;
    return html`<loam-chat id="conversation"></loam-chat>`;
  }

  override render() {
    return html`
      <loam-sidebar id="sidebar"></loam-sidebar>
      <main id="main">
        ${this.#main()}
        <loam-file-bubbles></loam-file-bubbles>
      </main>
      <loam-editor id="editor-panel"></loam-editor>
      <loam-tool-panel id="tool-panel"></loam-tool-panel>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-app": LoamApp;
  }
}
