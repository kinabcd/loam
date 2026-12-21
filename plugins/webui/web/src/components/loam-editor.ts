// The text editor in the right-hand panel: opens a workspace file on request,
// follows changes made to it elsewhere, saves it, and lets the user pick
// lines to send along with the next message. A markdown file can also be
// shown rendered. An image is shown instead, and goes along with the next
// message as a whole.
import { css, html, LitElement, type PropertyValues } from "lit";
import { customElement, query, state } from "lit/decorators.js";
import { live } from "lit/directives/live.js";
import { unsafeHTML } from "lit/directives/unsafe-html.js";
import { api, ApiError, type FileContent } from "../api.ts";
import { type MarkdownBlock, renderMarkdownBlocks } from "../markdown.ts";
import { attach, emit, type FileRef, nav, on, openFile, panel, sessionFiles, StoreController } from "../store.ts";
import { fileEvent, watch } from "../sse.ts";
import { baseStyles, iconBtnStyles, markdownStyles, monoFont, sidePanelStyles } from "../styles.ts";
import "./loam-panel-resizer.ts";

const LINE_PX = 18; // the editor's line height
const MEASURE_DELAY_MS = 150;
const DISCARD_PROMPT = "目前的檔案有未存檔的修改，要捨棄嗎？";

function storedFlag(key: string): boolean {
  try {
    return localStorage.getItem(key) === "1";
  } catch {
    return false;
  }
}

function storeFlag(key: string, on: boolean) {
  try {
    localStorage.setItem(key, on ? "1" : "0");
  } catch {}
}

function isMarkdown(path: string): boolean {
  return /\.(md|markdown)$/i.test(path);
}

// the workspace path a reference in a file at base points to; null when the
// reference is not a relative one
function resolveRef(base: string, ref: string): string | null {
  if (!ref || /^([a-z][a-z0-9+.-]*:|\/|#|\?)/i.test(ref)) return null;
  try {
    const url = new URL(ref, "file:///" + base.split("/").map(encodeURIComponent).join("/"));
    return decodeURIComponent(url.pathname.slice(1)) || null;
  } catch {
    return null;
  }
}

@customElement("loam-editor")
export class LoamEditor extends LitElement {
  static override styles = [
    baseStyles,
    sidePanelStyles,
    iconBtnStyles,
    markdownStyles,
    css`
      .file-title {
        min-width: 0;
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
      }
      .sync-ok {
        color: #3fb950;
      }
      header button.reload,
      header button.on {
        color: var(--accent);
        border-color: var(--accent);
      }
      .editor-body {
        flex: 1;
        min-height: 0;
        display: flex;
        position: relative;
        overflow: hidden;
        background: var(--bg);
      }
      .editor,
      .editor-mirror {
        padding: 10px 12px;
        font: 12px/18px ${monoFont};
        white-space: pre;
        tab-size: 4;
      }
      .editor {
        flex: 1;
        min-width: 0;
        resize: none;
        border: none;
        outline: none;
        background: var(--bg);
        color: var(--text);
        overflow: auto;
      }
      .editor.wrap,
      .editor-mirror {
        white-space: pre-wrap;
        overflow-wrap: anywhere;
      }
      .editor-mirror {
        position: absolute;
        visibility: hidden;
        pointer-events: none;
        left: 0;
        top: 0;
      }
      .gutter {
        flex: none;
        overflow: hidden;
        padding: 10px 8px 24px;
        background: var(--bg2);
        border-right: 1px solid var(--border);
        color: var(--muted);
        font: 12px/18px ${monoFont};
        text-align: right;
        user-select: none;
        min-width: 36px;
      }
      .gutter-inner {
        position: relative;
        cursor: pointer;
      }
      .gutter-inner pre {
        margin: 0;
        position: relative;
        font: inherit;
      }
      .gutter-inner pre:hover {
        color: var(--text);
      }
      .image-body {
        flex: 1;
        min-height: 0;
        overflow: auto;
        padding: 12px;
        background: var(--bg);
        display: flex;
        align-items: flex-start;
        justify-content: center;
      }
      /* fits the panel; small images keep their size */
      .image-body img {
        display: block;
        max-width: 100%;
        height: auto;
        cursor: zoom-in;
      }
      .preview-body {
        flex: 1;
        min-height: 0;
        overflow: auto;
        padding: 10px 12px 24px 0;
        background: var(--bg);
        outline: none;
        font-size: 14px;
        line-height: 1.6;
      }
      .md-block {
        display: flex;
        position: relative;
      }
      .md-block.selected::before {
        content: "";
        position: absolute;
        inset: 0;
        background: rgba(79, 140, 255, 0.15);
        pointer-events: none;
      }
      .md-gutter {
        flex: none;
        width: 44px;
        padding: 0.5em 8px 0 0;
        color: var(--muted);
        font: 12px/18px ${monoFont};
        text-align: right;
        cursor: pointer;
        user-select: none;
      }
      .md-gutter:hover {
        color: var(--text);
      }
      .md-block.selected .md-gutter {
        color: var(--accent);
      }
      .md-block .markdown {
        flex: 1;
        min-width: 0;
        padding-left: 12px;
        overflow-wrap: anywhere;
      }
      .md-block .markdown > :first-child {
        margin-top: 0.5em;
      }
      .md-block .markdown > :last-child {
        margin-bottom: 0.5em;
      }
      /* the items of one list sit together */
      .md-block.item .markdown > ul,
      .md-block.item .markdown > ol {
        margin: 0;
      }
      .md-block.item .md-gutter {
        padding-top: 0;
      }
      .md-block:not(.item) + .md-block.item .markdown > :first-child {
        margin-top: 0.5em;
      }
      .md-block:not(.item) + .md-block.item .md-gutter {
        padding-top: 0.5em;
      }
      .md-block .markdown img {
        max-width: 100%;
      }
      .sel-bar {
        position: absolute;
        left: -8px;
        right: -8px;
        background: rgba(79, 140, 255, 0.45);
        pointer-events: none;
      }
    `,
  ];

  @query(".editor")
  accessor editorEl!: HTMLTextAreaElement;

  @query(".gutter")
  accessor gutterEl!: HTMLElement;

  @query(".gutter-inner")
  accessor gutterInnerEl!: HTMLElement;

  @query(".editor-mirror")
  accessor mirrorEl!: HTMLElement;

  @state()
  accessor agent: string | null = null;

  @state()
  accessor path: string | null = null;

  @state()
  accessor abs: string | null = null;

  // content is the editor text, base what it was last synced from, latest the
  // file's newest known content
  @state()
  accessor content = "";

  @state()
  accessor base = "";

  @state()
  accessor latest = "";

  @state()
  accessor saving = false;

  // the version of the image shown, or "" when the file is text
  @state()
  accessor imageVersion = "";

  @state()
  accessor wrap = storedFlag("editorWrap");

  @state()
  accessor showLines = storedFlag("editorLines");

  // shows a markdown file rendered instead of its text
  @state()
  accessor preview = storedFlag("editorPreview");

  // rows each line takes when wrapped, measured only with wrapping and line
  // numbers on
  @state()
  accessor wrapRows: number[] = [];

  #version = "";
  #unwatch: (() => void) | null = null;
  #checkSeq = 0; // numbers the checks so only the newest one applies
  #anchor: number | null = null; // the last clicked line, where a shift-click range starts
  #measureTimer: number | undefined;
  #panelWidth = panel.width;
  // the selection the open file belongs to
  #owner = { key: nav.key, agent: nav.agent, session: nav.session };
  #cleanup: (() => void)[] = [];
  #rendered: { content: string; agent: string; path: string; blocks: MarkdownBlock[] } | null = null;

  constructor() {
    super();
    new StoreController(this, [attach, panel]);
    // making room for another panel needs the user's consent for edits
    panel.guard("editor", () => !this.path || !this.#dirty || confirm(DISCARD_PROMPT));
  }

  #onResize = () => this.#measureLines();

  override connectedCallback() {
    super.connectedCallback();
    this.#cleanup = [
      on("file:open", ({ agent, path }) => this.#open(agent, path)),
      panel.subscribe(() => {
        if (panel.kind === "editor" || !this.path) return;
        // another panel took the space
        this.#shelve();
        sessionFiles.setOpen(this.#owner.key, null);
        this.#teardown();
      }),
      nav.subscribe(() => this.#onNavigate()),
    ];
    window.addEventListener("resize", this.#onResize);
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    for (const fn of this.#cleanup) fn();
    this.#cleanup = [];
    window.removeEventListener("resize", this.#onResize);
    this.#stopWatch();
  }

  get #dirty(): boolean {
    return this.content !== this.base;
  }

  // whether the editor text equals the file's newest content
  get #inSync(): boolean {
    return this.content === this.latest;
  }

  async #open(agent: string, path: string) {
    if (path === this.path && agent === this.agent) return;
    if (this.path && this.#dirty && !confirm(DISCARD_PROMPT)) return;
    const key = nav.key;
    const file = { agent, path };
    let f: FileContent;
    try {
      f = await api.readFile(agent, path);
    } catch (e) {
      const status = e instanceof ApiError ? e.status : 0;
      if (status === 404) sessionFiles.drop(key, file);
      if (status === 404) alert("檔案已不存在");
      else if (status === 415) alert("不是文字檔，無法開啟");
      else if (status === 413) alert("檔案太大，無法開啟");
      else alert("開啟失敗：" + (e as Error).message);
      return;
    }
    if (nav.key !== key || !panel.request("editor")) return;
    // the file this one replaces stays within reach, taking the place the
    // opened one leaves among the minimized
    sessionFiles.drop(key, file);
    this.#shelve();
    sessionFiles.setOpen(key, file);
    this.#show(file, f);
  }

  #show(file: FileRef, f: FileContent) {
    this.#stopWatch();
    this.agent = file.agent;
    this.path = file.path;
    this.abs = f.abs;
    this.#anchor = null;
    this.content = this.base = this.latest = f.content;
    this.#version = f.version;
    this.imageVersion = f.image ? f.version : "";
    if (f.image) attach.setWhole(file.agent, f.abs);
    else attach.clear();
    openFile.set(file.agent, file.path);
    this.#unwatch = watch(fileEvent(file.agent, file.path), ({ version }: { version: string }) =>
      this.#check(file.agent, file.path, version),
    );
  }

  // each selection has its own open file: the editor follows the selection
  async #onNavigate() {
    const key = nav.key;
    const from = this.#owner;
    if (key === from.key) return;
    const current = this.agent && this.path ? { agent: this.agent, path: this.path } : null;
    let file = sessionFiles.openOf(key);
    // a file opened outside any session comes along into the session
    const carried = !file && !from.session && !!nav.session && !!current;
    if (carried) file = current;
    const kept = !!file && !!current && file.agent === current.agent && file.path === current.path;
    if (current && !kept && this.#dirty && !confirm(DISCARD_PROMPT)) {
      nav.restore(from.agent, from.session);
      return;
    }
    this.#owner = { key, agent: nav.agent, session: nav.session };
    if (carried && file) {
      sessionFiles.setOpen(from.key, null);
      sessionFiles.drop(key, file);
      sessionFiles.setOpen(key, file);
    }
    if (kept) return;
    let f: FileContent | null = null;
    if (file) {
      try {
        f = await api.readFile(file.agent, file.path);
      } catch (e) {
        if (e instanceof ApiError && e.status === 404) sessionFiles.setOpen(key, null);
      }
      if (nav.key !== key) return;
    }
    if (file && f && panel.request("editor")) {
      this.#show(file, f);
    } else if (this.path) {
      this.#teardown();
      panel.release("editor");
    }
  }

  #close() {
    if (this.path && this.#dirty && !confirm(DISCARD_PROMPT)) return;
    sessionFiles.setOpen(this.#owner.key, null);
    this.#teardown();
    panel.release("editor");
  }

  // closes the editor, leaving the file as a bubble to come back to
  #minimize() {
    if (this.path && this.#dirty && !confirm(DISCARD_PROMPT)) return;
    this.#shelve();
    sessionFiles.setOpen(this.#owner.key, null);
    this.#teardown();
    panel.release("editor");
  }

  #shelve() {
    if (this.agent && this.path) sessionFiles.minimize(this.#owner.key, { agent: this.agent, path: this.path });
  }

  // forget the open file
  #teardown() {
    this.#stopWatch();
    this.path = null;
    this.agent = null;
    this.abs = null;
    this.imageVersion = "";
    openFile.set(null, null);
  }

  #stopWatch() {
    this.#unwatch?.();
    this.#unwatch = null;
  }

  // pick up changes made to the file elsewhere; an untouched editor follows
  // them, an edited one keeps its text and shows the reload button
  async #check(agent: string, path: string, version: string) {
    // "" means the file is gone; keep showing what was there
    if (!version || version === this.#version) return;
    const seq = ++this.#checkSeq;
    const current = () => seq === this.#checkSeq && this.agent === agent && this.path === path;
    try {
      const f = await api.readFile(agent, path);
      if (!current()) return;
      const follow = !this.#dirty;
      this.latest = f.content;
      this.#version = f.version;
      if (f.image) this.imageVersion = f.version;
      if (follow) this.content = this.base = f.content;
    } catch {
      // the next change event tries again
    }
  }

  #reload() {
    this.content = this.base = this.latest;
  }

  async #save() {
    const agent = this.agent;
    const path = this.path;
    if (!agent || !path || this.saving) return;
    const content = this.content;
    this.saving = true;
    try {
      const version = await api.writeFile(agent, path, content);
      if (this.path !== path) return;
      this.base = this.latest = content;
      this.#version = version;
    } catch (e) {
      alert("存檔失敗：" + (e as Error).message);
    } finally {
      this.saving = false;
    }
  }

  #onKeydown(e: KeyboardEvent) {
    if ((e.ctrlKey || e.metaKey) && e.key === "s") {
      e.preventDefault();
      this.#save();
    }
  }

  #toggleWrap() {
    this.wrap = !this.wrap;
    storeFlag("editorWrap", this.wrap);
  }

  #toggleLines() {
    this.showLines = !this.showLines;
    storeFlag("editorLines", this.showLines);
  }

  #togglePreview() {
    this.preview = !this.preview;
    storeFlag("editorPreview", this.preview);
  }

  get #previewing(): boolean {
    return this.preview && !!this.path && isMarkdown(this.path);
  }

  override willUpdate() {
    this.hidden = !this.path;
  }

  override updated(changed: PropertyValues<this>) {
    const widthChanged = this.#panelWidth !== panel.width;
    this.#panelWidth = panel.width;
    if (
      changed.has("content") ||
      changed.has("wrap") ||
      changed.has("showLines") ||
      changed.has("path") ||
      changed.has("preview") ||
      widthChanged
    ) {
      this.#measureLines();
    }
  }

  // ---- line numbers ----

  get #lineCount(): number {
    return this.content.split("\n").length;
  }

  // how many rows (screen lines) each line takes; null unless wrapping
  get #lineRows(): number[] | null {
    return this.wrap && this.wrapRows.length === this.#lineCount ? this.wrapRows : null;
  }

  // the gutter is one text block: a wrapped line's number is followed by
  // blank rows so the next number lines up with its line
  get #gutterText(): string {
    const rows = this.#lineRows;
    const n = rows ? rows.length : this.#lineCount;
    const out = new Array<string>(n);
    for (let i = 0; i < n; i++) out[i] = rows && rows[i] > 1 ? i + 1 + "\n".repeat(rows[i] - 1) : String(i + 1);
    return out.join("\n");
  }

  // the first row of each line
  #lineStarts(): number[] | null {
    const rows = this.#lineRows;
    if (!rows) return null;
    const starts = new Array<number>(rows.length);
    let at = 0;
    for (let i = 0; i < rows.length; i++) {
      starts[i] = at;
      at += rows[i];
    }
    return starts;
  }

  // highlight bars (top and height in px) for the selected lines
  get #selBars(): { top: number; height: number }[] {
    if (!attach.lines.length || attach.abs !== this.abs) return [];
    const rows = this.#lineRows;
    const starts = this.#lineStarts();
    const bars: { top: number; h: number }[] = [];
    for (const n of attach.lines) {
      const top = starts ? starts[n - 1] : n - 1;
      const h = rows ? rows[n - 1] : 1;
      if (top == null || h == null) continue;
      const last = bars[bars.length - 1];
      if (last && last.top + last.h === top) last.h += h;
      else bars.push({ top, h });
    }
    return bars.map((b) => ({ top: b.top * LINE_PX, height: b.h * LINE_PX }));
  }

  // select the line under the pointer
  #clickGutter(e: MouseEvent) {
    const row = Math.floor((e.clientY - this.gutterInnerEl.getBoundingClientRect().top) / LINE_PX);
    const starts = this.#lineStarts();
    let n = row + 1;
    if (starts) {
      // the last line starting at or before the row
      let lo = 0;
      let hi = starts.length - 1;
      while (lo < hi) {
        const mid = (lo + hi + 1) >> 1;
        if (starts[mid] <= row) lo = mid;
        else hi = mid - 1;
      }
      n = lo + 1;
    }
    if (row >= 0 && n >= 1 && n <= this.#lineCount) this.#pickLines(n, n, e);
  }

  // a click selects just lines first to last, ctrl-click toggles them among
  // the others, shift-click adds the range from the last click
  #pickLines(first: number, last: number, e: MouseEvent) {
    let set = new Set(attach.abs === this.abs ? attach.lines : []);
    const span = Array.from({ length: last - first + 1 }, (_, i) => first + i);
    if (e.shiftKey && this.#anchor != null) {
      const a = Math.min(this.#anchor, first);
      const b = Math.max(this.#anchor, last);
      for (let i = a; i <= b; i++) set.add(i);
    } else if (e.ctrlKey || e.metaKey) {
      if (span.every((n) => set.has(n))) for (const n of span) set.delete(n);
      else for (const n of span) set.add(n);
    } else {
      // clicking what alone is selected clears it
      const only = set.size === span.length && span.every((n) => set.has(n));
      set = only ? new Set() : new Set(span);
    }
    this.#anchor = first;
    attach.set(this.agent, this.abs, [...set].sort((x, y) => x - y));
  }

  #syncGutter() {
    const g = this.gutterEl;
    const e = this.editorEl;
    if (g && e) g.scrollTop = e.scrollTop;
  }

  // measure how many rows each line takes once wrapped, with a hidden copy of
  // the editor text; waits until typing or file changes settle
  #measureLines() {
    clearTimeout(this.#measureTimer);
    if (!this.showLines || !this.wrap || !this.path) {
      this.mirrorEl?.replaceChildren();
      return;
    }
    this.#measureTimer = setTimeout(() => {
      const m = this.mirrorEl;
      const e = this.editorEl;
      if (!m || !e || !e.clientWidth || !this.wrap || !this.showLines) return;
      m.style.width = e.clientWidth + "px";
      m.replaceChildren(
        ...this.content.split("\n").map((line) => {
          const d = document.createElement("div");
          d.textContent = line || "​";
          return d;
        }),
      );
      this.wrapRows = Array.from(m.children, (d) => Math.max(1, Math.round(d.getBoundingClientRect().height / LINE_PX)));
      m.replaceChildren();
      this.#syncGutter();
    }, MEASURE_DELAY_MS);
  }

  // ---- markdown preview ----

  get #blocks(): MarkdownBlock[] {
    const agent = this.agent!;
    const path = this.path!;
    const r = this.#rendered;
    if (r && r.content === this.content && r.agent === agent && r.path === path) return r.blocks;
    const blocks = renderMarkdownBlocks(this.content).map((b) => ({ ...b, html: this.#localize(b.html) }));
    this.#rendered = { content: this.content, agent, path, blocks };
    return blocks;
  }

  // points relative images at the workspace, and marks relative links to be
  // opened in the editor
  #localize(html: string): string {
    if (!/<(img|a)\b/i.test(html)) return html;
    const t = document.createElement("template");
    t.innerHTML = html;
    for (const img of t.content.querySelectorAll("img[src]")) {
      const p = resolveRef(this.path!, img.getAttribute("src")!);
      if (p) img.setAttribute("src", api.rawFileURL(this.agent!, p, this.#version));
    }
    for (const a of t.content.querySelectorAll("a[href]")) {
      const href = a.getAttribute("href")!;
      const p = resolveRef(this.path!, href);
      if (p) a.setAttribute("data-path", p);
      if (p || href.startsWith("#")) a.removeAttribute("target");
    }
    return t.innerHTML;
  }

  #onPreviewClick(e: MouseEvent) {
    const a = e.composedPath().find((n): n is HTMLAnchorElement => n instanceof HTMLAnchorElement);
    if (!a) return;
    const href = a.getAttribute("href") ?? "";
    const path = a.dataset.path;
    if (path) {
      e.preventDefault();
      emit("file:open", { agent: this.agent!, path });
    } else if (href.startsWith("#")) {
      e.preventDefault();
    }
  }

  #renderPreview() {
    const selected = new Set(attach.abs === this.abs ? attach.lines : []);
    const isSelected = (b: MarkdownBlock) => {
      for (let n = b.start; n <= b.end; n++) if (selected.has(n)) return true;
      return false;
    };
    return html`
      <div class="preview-body" tabindex="-1" @click=${this.#onPreviewClick}>
        ${this.#blocks.map(
          (b) => html`
            <div class="md-block ${b.item ? "item" : ""} ${isSelected(b) ? "selected" : ""}">
              <div
                class="md-gutter"
                ?hidden=${!this.showLines}
                title=${b.start === b.end ? `第 ${b.start} 行` : `第 ${b.start}–${b.end} 行`}
                @click=${(e: MouseEvent) => this.#pickLines(b.start, b.end, e)}
              >
                ${b.start}
              </div>
              <div class="markdown">${unsafeHTML(b.html)}</div>
            </div>
          `,
        )}
      </div>
    `;
  }

  #renderImage() {
    const name = this.path!.split("/").pop();
    const src = api.rawFileURL(this.agent!, this.path!, this.imageVersion);
    return html`
      <loam-panel-resizer></loam-panel-resizer>
      <div class="inner">
        <header>
          <span class="title file-title" title=${this.path}>${name}</span>
          <span class="spacer"></span>
          <button class="minimize" title="縮小" @click=${() => this.#minimize()}>—</button>
          <button class="close" title="關閉" @click=${() => this.#close()}>✕</button>
        </header>
        <div class="image-body">
          <a href=${src} target="_blank" rel="noopener" title="在新分頁開啟原圖"><img src=${src} alt=${name ?? ""} /></a>
        </div>
      </div>
    `;
  }

  override render() {
    if (!this.path) return html``;
    if (this.imageVersion) return this.#renderImage();
    const name = this.path.split("/").pop();
    const inSync = this.#inSync;
    const previewing = this.#previewing;
    return html`
      <loam-panel-resizer></loam-panel-resizer>
      <div class="inner" @keydown=${this.#onKeydown}>
        <header>
          <span class="title file-title" title=${this.path}>${name}</span>
          ${inSync
            ? html`<span class="sync-ok" title="與檔案內容相同">✓</span>`
            : html`<button class="reload" title="檔案已變更，重新讀取" @click=${() => this.#reload()}>↻</button>`}
          <span class="spacer"></span>
          ${isMarkdown(this.path)
            ? html`<button
                class="preview-toggle ${this.preview ? "on" : ""}"
                title=${this.preview ? "Markdown 預覽：開" : "Markdown 預覽：關"}
                @click=${() => this.#togglePreview()}
              >
                👁
              </button>`
            : ""}
          <button
            class="wrap-toggle ${this.wrap ? "on" : ""}"
            ?hidden=${previewing}
            title=${this.wrap ? "自動換行：開" : "自動換行：關"}
            @click=${() => this.#toggleWrap()}
          >
            ↩
          </button>
          <button
            class="lines-toggle ${this.showLines ? "on" : ""}"
            title=${this.showLines ? "行號：開" : "行號：關"}
            @click=${() => this.#toggleLines()}
          >
            #
          </button>
          <button title="存檔 (Ctrl+S)" ?disabled=${this.saving || inSync} @click=${() => this.#save()}>💾</button>
          <button class="minimize" title="縮小" @click=${() => this.#minimize()}>—</button>
          <button class="close" title="關閉" @click=${() => this.#close()}>✕</button>
        </header>
        <div class="editor-body">
          ${previewing ? this.#renderPreview() : this.#renderEditor()}
        </div>
      </div>
    `;
  }

  #renderEditor() {
    return html`
      <div class="gutter" ?hidden=${!this.showLines}>
        <div class="gutter-inner" @click=${this.#clickGutter}>
          ${this.#selBars.map((b) => html`<div class="sel-bar" style="top:${b.top}px;height:${b.height}px"></div>`)}
          <pre>${this.#gutterText}</pre>
        </div>
      </div>
      <textarea
        class="editor ${this.wrap ? "wrap" : ""}"
        spellcheck="false"
        .value=${live(this.content)}
        @input=${(e: Event) => (this.content = (e.target as HTMLTextAreaElement).value)}
        @scroll=${this.#syncGutter}
      ></textarea>
      <div class="editor-mirror" aria-hidden="true"></div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-editor": LoamEditor;
  }
}
