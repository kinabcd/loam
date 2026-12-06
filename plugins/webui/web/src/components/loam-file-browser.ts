// The workspace file list in the sidebar. It asks the editor to open files
// by bus event.
import { css, html, LitElement, type PropertyValues } from "lit";
import { customElement, property, state } from "lit/decorators.js";
import { api, IMAGE_EXT, type FileEntry } from "../api.ts";
import { dirEvent, watch } from "../sse.ts";
import { emit, openFile, StoreController } from "../store.ts";
import { baseStyles, iconBtnStyles, monoFont } from "../styles.ts";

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

  // event name -> the function that stops listening to it, for every
  // visible directory
  #watches = new Map<string, () => void>();

  constructor() {
    super();
    new StoreController(this, [openFile]);
  }

  override willUpdate(changed: PropertyValues<this>) {
    if (changed.has("agent")) this.#open();
  }

  override updated(changed: PropertyValues<this>) {
    if (changed.has("agent") || changed.has("dir") || changed.has("expanded")) this.#syncWatches();
  }

  override connectedCallback() {
    super.connectedCallback();
    this.#syncWatches();
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    for (const stop of this.#watches.values()) stop();
    this.#watches.clear();
  }

  async #open() {
    this.dir = "";
    this.entries = {};
    this.expanded = {};
    await this.#load("");
  }

  // listen to changes of exactly the visible directories
  #syncWatches() {
    const agent = this.agent;
    const wanted = new Map<string, string>();
    if (agent && this.isConnected) {
      for (const dir of [this.dir, ...Object.keys(this.expanded)]) wanted.set(dirEvent(agent, dir), dir);
    }
    for (const [name, stop] of this.#watches) {
      if (wanted.has(name)) continue;
      stop();
      this.#watches.delete(name);
    }
    for (const [name, dir] of wanted) {
      if (this.#watches.has(name)) continue;
      this.#watches.set(
        name,
        watch(name, (data: { entries?: FileEntry[]; missing?: boolean }) => this.#onDirChange(agent, dir, data)),
      );
    }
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

  // a visible directory changed elsewhere; unchanged listings are left alone
  #onDirChange(agent: string, dir: string, data: { entries?: FileEntry[]; missing?: boolean }) {
    if (this.agent !== agent) return;
    if (!data.entries) {
      // an expanded directory that vanished is dropped from view
      if (data.missing && dir !== this.dir && this.expanded[dir]) {
        const { [dir]: _e, ...restEntries } = this.entries;
        const { [dir]: _x, ...restExpanded } = this.expanded;
        this.entries = restEntries;
        this.expanded = restExpanded;
      }
      return;
    }
    if (JSON.stringify(data.entries) !== JSON.stringify(this.entries[dir])) {
      this.entries = { ...this.entries, [dir]: data.entries };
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
