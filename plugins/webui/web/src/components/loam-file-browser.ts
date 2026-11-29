// The workspace file list in the sidebar. It asks the editor to open files
// by bus event.
import { css, html, LitElement, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { api, IMAGE_EXT, ApiError, type FileEntry } from "../api.ts";
import { emit, openFile, StoreController } from "../store.ts";
import { baseStyles, iconBtnStyles, monoFont } from "../styles.ts";

const POLL_MS = 2000;

interface Row {
  path: string;
  name: string;
  is_dir: boolean;
  depth: number;
  expanded: boolean;
}

@customElement("loam-file-browser")
export class LoamFileBrowser extends LitElement {
  static override styles = [
    baseStyles,
    iconBtnStyles,
    css`
      :host {
        display: flex;
        flex-direction: column;
        border-top: 1px solid var(--border);
      }
      header {
        flex: none;
        padding: 8px 14px;
        border-bottom: 1px solid var(--border);
        display: flex;
        align-items: center;
        gap: 8px;
      }
      .file-dir {
        flex: 1;
        min-width: 0;
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
        direction: rtl;
        text-align: left;
        font-family: ${monoFont};
        font-size: 12px;
      }
      .file-list {
        flex: 1;
        overflow-y: auto;
        padding: 4px 0;
      }
      .file-row {
        display: flex;
        align-items: center;
        gap: 4px;
        padding: 3px 10px 3px 8px;
        cursor: pointer;
        user-select: none;
        min-width: 0;
      }
      .file-row:hover {
        background: var(--bg3);
      }
      .file-row.selected {
        background: var(--bg3);
        box-shadow: inset 2px 0 0 var(--accent);
      }
      .arrow {
        width: 14px;
        flex: none;
        text-align: center;
        color: var(--muted);
      }
      .arrow.hidden {
        visibility: hidden;
      }
      .icon {
        flex: none;
      }
      .file-name {
        flex: 1;
        min-width: 0;
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
      }
      .file-empty {
        padding: 8px 14px;
        color: var(--muted);
        font-style: italic;
      }
    `,
  ];

  // the agent whose workspace is listed
  @property()
  accessor agent = "";

  @state()
  accessor dir = ""; // current directory, "" is the workspace root

  // directory path -> entries, for every listed directory
  @state()
  accessor entries: Record<string, FileEntry[]> = {};

  @state()
  accessor expanded: Record<string, boolean> = {};

  #poll: number | undefined;

  constructor() {
    super();
    new StoreController(this, [openFile]);
  }

  override willUpdate(changed: PropertyValues<this>) {
    if (changed.has("agent")) this.#open();
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    clearInterval(this.#poll);
  }

  async #open() {
    this.dir = "";
    this.entries = {};
    this.expanded = {};
    clearInterval(this.#poll);
    await this.#load("");
    this.#poll = setInterval(() => this.#refresh(), POLL_MS);
  }

  async #load(dir: string): Promise<boolean> {
    const agent = this.agent;
    let entries: FileEntry[];
    try {
      entries = await api.listFiles(agent, dir);
    } catch {
      return false;
    }
    if (this.agent !== agent) return false;
    this.entries = { ...this.entries, [dir]: entries };
    return true;
  }

  // relist the visible directories so files created or removed elsewhere
  // show up; unchanged listings are left alone
  async #refresh() {
    const agent = this.agent;
    for (const dir of [this.dir, ...Object.keys(this.expanded)]) {
      let entries: FileEntry[];
      try {
        entries = await api.listFiles(agent, dir);
      } catch (e) {
        if (this.agent !== agent) return;
        // an expanded directory that vanished is dropped from view
        if (e instanceof ApiError && e.status === 404 && dir !== this.dir) {
          const { [dir]: _e, ...restEntries } = this.entries;
          const { [dir]: _x, ...restExpanded } = this.expanded;
          this.entries = restEntries;
          this.expanded = restExpanded;
        }
        continue;
      }
      if (this.agent !== agent) return;
      if (JSON.stringify(entries) !== JSON.stringify(this.entries[dir])) {
        this.entries = { ...this.entries, [dir]: entries };
      }
    }
  }

  // the rows of the current directory, expanded subdirectories included
  get #rows(): Row[] {
    const rows: Row[] = [];
    const walk = (dir: string, depth: number) => {
      for (const e of this.entries[dir] || []) {
        const path = dir ? dir + "/" + e.name : e.name;
        const expanded = e.is_dir && !!this.expanded[path];
        rows.push({ path, name: e.name, is_dir: e.is_dir, depth, expanded });
        if (expanded) walk(path, depth + 1);
      }
    };
    walk(this.dir, 0);
    return rows;
  }

  async #toggleDir(row: Row) {
    if (this.expanded[row.path]) {
      const { [row.path]: _, ...rest } = this.expanded;
      this.expanded = rest;
      return;
    }
    if (await this.#load(row.path)) this.expanded = { ...this.expanded, [row.path]: true };
  }

  async #enterDir(dir: string) {
    if (await this.#load(dir)) this.dir = dir;
  }

  #up() {
    if (this.dir) this.#enterDir(this.dir.split("/").slice(0, -1).join("/"));
  }

  #onRowClick(row: Row) {
    if (row.is_dir) this.#enterDir(row.path);
    else emit("file:open", { agent: this.agent, path: row.path });
  }

  #isOpen(row: Row): boolean {
    return !row.is_dir && openFile.path === row.path && openFile.agent === this.agent;
  }

  override render() {
    const label = "/" + this.dir;
    const rows = this.#rows;
    return html`
      <header class="file-head">
        <button title="上一層" ?disabled=${!this.dir} @click=${() => this.#up()}>↑</button>
        <span class="file-dir" title=${this.agent + ":" + label}><bdo dir="ltr">${label}</bdo></span>
      </header>
      <div class="file-list">
        ${rows.map(
          (row) => html`
            <div
              class="file-row ${this.#isOpen(row) ? "selected" : ""}"
              style=${"padding-left:" + (8 + row.depth * 16) + "px"}
              title=${row.path}
              @click=${() => this.#onRowClick(row)}
            >
              <span
                class="arrow ${row.is_dir ? "" : "hidden"}"
                @click=${(e: Event) => {
                  e.stopPropagation();
                  this.#toggleDir(row);
                }}
                >${row.expanded ? "▾" : "▸"}</span
              >
              <span class="icon">${row.is_dir ? "📁" : IMAGE_EXT.test(row.name) ? "🖼️" : "📄"}</span>
              <span class="file-name">${row.name}</span>
            </div>
          `,
        )}
        ${rows.length === 0 ? html`<div class="file-empty">（空）</div>` : ""}
      </div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-file-browser": LoamFileBrowser;
  }
}
