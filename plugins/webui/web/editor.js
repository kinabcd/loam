// The text editor in the right-hand panel: opens a workspace file on request,
// follows changes made to it elsewhere, saves it, and lets the user pick
// lines to send along with the next message.
import Alpine from './alpine.esm.js';
import { on } from './bus.js';

const POLL_MS = 2000;
const LINE_PX = 18; // the editor's line height
const MEASURE_DELAY_MS = 150;
const DISCARD_PROMPT = '目前的檔案有未存檔的修改，要捨棄嗎？';

function storedFlag(key) {
  try { return localStorage.getItem(key) === '1'; } catch { return false; }
}

function storeFlag(key, on) {
  try { localStorage.setItem(key, on ? '1' : '0'); } catch {}
}

export function editor() {
  return {
    agent: null,
    path: null,
    abs: null,
    // content is the editor text, base what it was last synced from, latest
    // the file's newest known content
    content: '',
    base: '',
    latest: '',
    version: '',
    saving: false,
    poll: null,
    anchor: null, // the last clicked line, where a shift-click range starts
    wrap: storedFlag('editorWrap'),
    showLines: storedFlag('editorLines'),
    wrapRows: [], // rows each line takes when wrapped, measured only with wrapping and line numbers on
    measureTimer: null,

    init() {
      on('file:open', ({ agent, path }) => this.open(agent, path));
      const panel = Alpine.store('panel');
      // making room for another panel needs the user's consent for edits
      panel.guard('editor', () => !this.path || !this.dirty || confirm(DISCARD_PROMPT));
      this.$watch('$store.panel.kind', (kind) => {
        if (kind !== 'editor') this.teardown();
      });
    },

    get dirty() {
      return this.content !== this.base;
    },

    // whether the editor text equals the file's newest content
    get inSync() {
      return this.content === this.latest;
    },

    get name() {
      return this.path ? this.path.split('/').pop() : '';
    },

    url(suffix = '') {
      return '/api/agents/' + encodeURIComponent(this.agent) + '/file' + suffix + '?path=' + encodeURIComponent(this.path);
    },

    async open(agent, path) {
      if (path === this.path && agent === this.agent) return;
      if (this.path && this.dirty && !confirm(DISCARD_PROMPT)) return;
      const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/file?path=' + encodeURIComponent(path));
      if (res.status === 415 || res.status === 413) {
        alert(res.status === 415 ? '不是文字檔，無法開啟' : '檔案太大，無法開啟');
        return;
      }
      if (!res.ok) {
        alert('開啟失敗：' + res.status);
        return;
      }
      const f = await res.json();
      if (!Alpine.store('panel').request('editor')) return;
      this.stopPoll();
      this.agent = agent;
      this.path = path;
      this.abs = f.abs;
      Alpine.store('attach').clear();
      this.anchor = null;
      this.content = this.base = this.latest = f.content;
      this.version = f.version;
      Alpine.store('openFile').agent = agent;
      Alpine.store('openFile').path = path;
      this.poll = setInterval(() => this.check(), POLL_MS);
    },

    close() {
      if (this.path && this.dirty && !confirm(DISCARD_PROMPT)) return;
      this.teardown();
      Alpine.store('panel').release('editor');
    },

    // forget the open file
    teardown() {
      this.stopPoll();
      this.path = null;
      this.agent = null;
      this.abs = null;
      Alpine.store('openFile').agent = null;
      Alpine.store('openFile').path = null;
    },

    stopPoll() {
      clearInterval(this.poll);
      this.poll = null;
    },

    // pick up changes made to the file elsewhere; an untouched editor
    // follows them, an edited one keeps its text and shows the reload button
    async check() {
      const path = this.path;
      if (!path) return;
      const vres = await fetch(this.url('/version')).catch(() => null);
      if (!vres || !vres.ok || this.path !== path) return;
      if ((await vres.json()).version === this.version) return;
      const res = await fetch(this.url()).catch(() => null);
      if (!res || !res.ok || this.path !== path) return;
      const f = await res.json();
      if (this.path !== path) return;
      const follow = !this.dirty;
      this.latest = f.content;
      this.version = f.version;
      if (follow) this.content = this.base = f.content;
    },

    reload() {
      this.content = this.base = this.latest;
    },

    async save() {
      if (!this.path || this.saving) return;
      const path = this.path;
      const content = this.content;
      this.saving = true;
      try {
        const res = await fetch(this.url(), {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ content }),
        });
        if (!res.ok) {
          alert('存檔失敗：' + res.status);
          return;
        }
        if (this.path !== path) return;
        this.base = this.latest = content;
        this.version = (await res.json()).version;
      } finally {
        this.saving = false;
      }
    },

    onKeydown(e) {
      if ((e.ctrlKey || e.metaKey) && e.key === 's') {
        e.preventDefault();
        this.save();
      }
    },

    toggleWrap() {
      this.wrap = !this.wrap;
      storeFlag('editorWrap', this.wrap);
    },

    toggleLines() {
      this.showLines = !this.showLines;
      storeFlag('editorLines', this.showLines);
    },

    // ---- line numbers ----

    get lineCount() {
      return this.content.split('\n').length;
    },

    // how many rows (screen lines) each line takes; null unless wrapping
    get lineRows() {
      return this.wrap && this.wrapRows.length === this.lineCount ? this.wrapRows : null;
    },

    // the gutter is one text block: a wrapped line's number is followed by
    // blank rows so the next number lines up with its line
    get gutterText() {
      const rows = this.lineRows;
      const n = rows ? rows.length : this.lineCount;
      const out = new Array(n);
      for (let i = 0; i < n; i++) out[i] = rows && rows[i] > 1 ? (i + 1) + '\n'.repeat(rows[i] - 1) : String(i + 1);
      return out.join('\n');
    },

    // the first row of each line
    lineStarts() {
      const rows = this.lineRows;
      if (!rows) return null;
      const starts = new Array(rows.length);
      let at = 0;
      for (let i = 0; i < rows.length; i++) {
        starts[i] = at;
        at += rows[i];
      }
      return starts;
    },

    // highlight bars (top and height in px) for the selected lines
    get selBars() {
      const attach = Alpine.store('attach');
      if (!attach.lines.length || attach.abs !== this.abs) return [];
      const rows = this.lineRows, starts = this.lineStarts();
      const bars = [];
      for (const n of attach.lines) {
        const top = starts ? starts[n - 1] : n - 1;
        const h = rows ? rows[n - 1] : 1;
        if (top == null || h == null) continue;
        const last = bars[bars.length - 1];
        if (last && last.top + last.h === top) last.h += h;
        else bars.push({ top, h });
      }
      return bars.map(b => ({ top: b.top * LINE_PX, height: b.h * LINE_PX }));
    },

    // select the line under the pointer
    clickGutter(e) {
      const inner = this.$refs.gutterInner;
      const row = Math.floor((e.clientY - inner.getBoundingClientRect().top) / LINE_PX);
      const starts = this.lineStarts();
      let n = row + 1;
      if (starts) {
        // the last line starting at or before the row
        let lo = 0, hi = starts.length - 1;
        while (lo < hi) {
          const mid = (lo + hi + 1) >> 1;
          if (starts[mid] <= row) lo = mid;
          else hi = mid - 1;
        }
        n = lo + 1;
      }
      if (row >= 0 && n >= 1 && n <= this.lineCount) this.pickLine(n, e);
    },

    // a click selects just that line, ctrl-click toggles it among the others,
    // shift-click adds the range from the last click
    pickLine(n, e) {
      const attach = Alpine.store('attach');
      let set = new Set(attach.abs === this.abs ? attach.lines : []);
      if (e.shiftKey && this.anchor != null) {
        const [a, b] = [this.anchor, n].sort((x, y) => x - y);
        for (let i = a; i <= b; i++) set.add(i);
      } else if (e.ctrlKey || e.metaKey) {
        if (set.has(n)) set.delete(n);
        else set.add(n);
      } else {
        // clicking the only selected line clears it
        set = set.size === 1 && set.has(n) ? new Set() : new Set([n]);
      }
      this.anchor = n;
      attach.set(this.agent, this.abs, [...set].sort((x, y) => x - y));
    },

    syncGutter() {
      const g = this.$refs.gutter, e = this.$refs.editor;
      if (g && e) g.scrollTop = e.scrollTop;
    },

    // measure how many rows each line takes once wrapped, with a hidden copy
    // of the editor text; waits until typing or file changes settle
    measureLines() {
      clearTimeout(this.measureTimer);
      if (!this.showLines || !this.wrap || !this.path) {
        this.$refs.mirror?.replaceChildren();
        return;
      }
      this.measureTimer = setTimeout(() => {
        const m = this.$refs.mirror, e = this.$refs.editor;
        if (!m || !e || !e.clientWidth || !this.wrap || !this.showLines) return;
        m.style.width = e.clientWidth + 'px';
        m.replaceChildren(...this.content.split('\n').map(line => {
          const d = document.createElement('div');
          d.textContent = line || '​';
          return d;
        }));
        this.wrapRows = Array.from(m.children, d => Math.max(1, Math.round(d.getBoundingClientRect().height / LINE_PX)));
        m.replaceChildren();
        this.syncGutter();
      }, MEASURE_DELAY_MS);
    },
  };
}
