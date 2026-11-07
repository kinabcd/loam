import Alpine from './alpine.esm.js';
import { marked } from './marked.esm.js';
import DOMPurify from './purify.es.js';
import { SseClient } from './sse.js';

// open links in a new tab instead of navigating away from the chat
DOMPurify.addHook('afterSanitizeAttributes', node => {
  if (node.tagName === 'A') {
    node.target = '_blank';
    node.rel = 'noopener';
  }
});

function renderMarkdown(text) {
  const html = marked.parse(text || '', { breaks: true, gfm: true });
  return DOMPurify.sanitize(html);
}

// the tool panel's width limits (px) and how much tool output it shows
// before offering the rest
const MIN_TOOL_WIDTH = 280;
const DEFAULT_TOOL_WIDTH = 440;
const SIDEBAR_WIDTH = 300;
const MIN_MESSAGES_WIDTH = 320;
const TOOL_OUTPUT_LIMIT = 100000;
const FILE_POLL_MS = 2000;
const LINE_PX = 18; // the editor's line height
const MEASURE_DELAY_MS = 150;

function storedToolWidth() {
  try {
    const n = parseInt(localStorage.getItem('toolPanelWidth'), 10);
    if (n >= MIN_TOOL_WIDTH) return n;
  } catch {}
  return DEFAULT_TOOL_WIDTH;
}

// 100,101,102,105 -> "100-102,105"
function compactLines(lines) {
  const out = [];
  for (let i = 0; i < lines.length; i++) {
    let j = i;
    while (j + 1 < lines.length && lines[j + 1] === lines[j] + 1) j++;
    out.push(j > i ? lines[i] + '-' + lines[j] : String(lines[i]));
    i = j;
  }
  return out.join(',');
}

function storedFlag(key) {
  try { return localStorage.getItem(key) === '1'; } catch { return false; }
}

// the per-session SSE handlers currently registered on the shared client;
// kept outside the reactive state so switching sessions can remove them
let sessHandlers = null;

// the shared SSE client; kept outside the reactive state because Alpine wraps
// state values in a Proxy, which breaks the client's #private fields
let sseClient = null;

function app() {
  return {
    renderMarkdown,
    agents: [],
    selectedAgent: null,
    selectedSession: null,
    agentInfo: {},
    messages: [],
    hasMore: false,
    oldestPage: null,
    loadingOlder: false,
    input: '',
    sending: false,
    answering: false,
    sseLive: false,
    stick: true,
    editingSession: null,
    editText: '',
    // the in-progress turn {id, messages, answered}; its messages are not
    // part of the history until the turn is done
    turn: null,
    // set when a session is opened: its first history must end up scrolled
    // to the bottom no matter what scroll events fired meanwhile
    scrollOnHistory: false,
    scrollSettleTimer: null,
    programmaticTop: null, // scrollTop we last set, to tell our scrolls from the user's
    // older pages load only once the opening scroll to the bottom has settled,
    // and a load result is dropped when the history was replaced meanwhile
    historyReady: false,
    // the tool whose details the side panel shows, found again by id because
    // a finished turn replaces its tool objects with the recorded ones
    selectedToolId: null,
    toolWidth: storedToolWidth(),
    toolShowAll: false,
    resizingTool: false,
    historyGen: 0,

    // file browser: the sidebar shows an agent's workspace instead of the
    // session list while filesAgent is set
    filesAgent: null,
    fileDir: '', // current directory, '' is the workspace root
    dirEntries: {}, // directory path -> entries, for every listed directory
    expandedDirs: {},
    // the open text file: content is the editor text, fileBase what it was
    // last synced from, fileLatest the file's newest known content
    openPath: null,
    openAbs: null,
    openAgent: null,
    fileContent: '',
    fileBase: '',
    fileLatest: '',
    fileVersion: '',
    fileSaving: false,
    filePoll: null,
    // lines picked in the gutter, sent with the next message as {path, lines}
    selLines: [],
    selAnchor: null,
    selFile: null,
    wrapLines: storedFlag('editorWrap'),
    showLines: storedFlag('editorLines'),
    wrapRows: [], // rows each line takes when wrapped, measured only with wrapping and line numbers on
    measureTimer: null,
    dirPoll: null,

    // every tool of the conversation, in order
    get allTools() {
      return this.steps.flatMap(m => m.tool_calls || []);
    },

    // the selected tool with how to present it, or null when none is shown
    get toolInfo() {
      if (this.selectedToolId == null) return null;
      const tools = this.allTools;
      const index = tools.findIndex(t => t.id === this.selectedToolId);
      if (index < 0) return null;
      const tool = tools[index];
      const live = this.turn != null && this.turn.messages.some(m => (m.tool_calls || []).some(t => t.id === tool.id));
      const state = tool.is_error ? 'error' : tool.output ? 'done' : live ? 'running' : 'done';
      const output = tool.output || '';
      const truncated = !this.toolShowAll && output.length > TOOL_OUTPUT_LIMIT;
      return {
        tool, index, count: tools.length, state,
        status: { error: '失敗', done: '完成', running: '執行中…' }[state],
        output: truncated ? output.slice(0, TOOL_OUTPUT_LIMIT) : output,
        truncated,
      };
    },

    // history messages followed by the in-progress turn's; the message
    // objects themselves are returned so that a streamed delta only updates
    // the row it belongs to
    get steps() {
      return this.messages.concat(this.turn ? this.turn.messages : []);
    },

    resizeInput() {
      const el = this.$refs.input;
      // hidden elements measure as 0 height
      if (!el.offsetParent) {
        el.style.height = '';
        return;
      }
      // growing the composer shrinks the message list; keep a pinned view pinned
      const list = this.$refs.messages;
      const pinned = list.scrollHeight - list.scrollTop - list.clientHeight < 80;
      el.style.height = 'auto';
      el.style.height = el.scrollHeight + 2 + 'px';
      if (pinned) list.scrollTop = list.scrollHeight;
    },

    async selectAgent(name) {
      this.listenSession(null);
      this.selectedAgent = name;
      this.selectedSession = null;
      this.closeTool();
      this.messages = [];
      this.sending = false;
      this.answering = false;
      this.turn = null;
      const res = await fetch('/api/agents/' + encodeURIComponent(name));
      this.agentInfo = await res.json();
    },

    selectSession(agent, id) {
      // re-selecting the open session would resubscribe within the SSE
      // client's debounce window, so the server would not resend its history
      if (this.selectedAgent === agent && this.selectedSession === id) return;
      this.selectedAgent = agent;
      this.selectedSession = id;
      this.input = '';
      this.sending = false;
      this.answering = false;
      this.turn = null;
      this.closeTool();
      this.messages = [];
      this.hasMore = false;
      this.oldestPage = null;
      // subscribing makes the server send the session's history and turn
      // (a session switch behaves like a reconnect)
      this.listenSession(id);
      this.historyReady = false;
      this.historyGen++;
      this.scrollOnHistory = true;
      this.stick = true;
      this.$nextTick(() => this.scrollToBottom(true));
    },

    historyURL(agent, id, before) {
      let url = '/api/agents/' + encodeURIComponent(agent) + '/sessions/' + encodeURIComponent(id) + '/history';
      if (before) url += '?before=' + encodeURIComponent(before);
      return url;
    },

    // auto is set when scrolling to the top triggered the load; a view that
    // was pinned to the bottom then stays there instead of keeping its place
    async loadOlder(auto) {
      if (!this.oldestPage || this.loadingOlder) return;
      this.loadingOlder = true;
      const el = this.$refs.messages;
      const prevHeight = el.scrollHeight;
      const prevTop = el.scrollTop;
      const wasPinned = this.stick;
      const agent = this.selectedAgent, id = this.selectedSession, gen = this.historyGen;
      try {
        const res = await fetch(this.historyURL(agent, id, this.oldestPage));
        if (res.ok) {
          const data = await res.json();
          // the history was replaced (another session, a reload) meanwhile
          if (this.historyGen !== gen || this.selectedAgent !== agent || this.selectedSession !== id) return;
          const older = data.pages.flatMap(p => p.messages);
          this.messages = older.concat(this.messages);
          this.hasMore = data.has_more;
          this.oldestPage = data.pages.length ? data.pages[0].id : null;
          this.$nextTick(() => {
            if (auto && wasPinned) this.scrollToBottom(true);
            else el.scrollTop = el.scrollHeight - prevHeight + prevTop;
          });
        }
      } finally {
        this.loadingOlder = false;
      }
    },


    // ---- file browser ----

    async openFiles(agent) {
      this.filesAgent = agent;
      this.fileDir = '';
      this.dirEntries = {};
      this.expandedDirs = {};
      await this.loadDir('');
      clearInterval(this.dirPoll);
      this.dirPoll = setInterval(() => this.refreshDirs(), FILE_POLL_MS);
    },

    // closes the editor to make room for a tool; keeps it open when the user
    // declines to discard edits
    closeFileQuiet() {
      if (this.openPath) this.closeFile();
    },

    closeFiles() {
      this.filesAgent = null;
      clearInterval(this.dirPoll);
      this.dirPoll = null;
    },

    // relist the visible directories so files created or removed elsewhere
    // show up; unchanged listings are left alone
    async refreshDirs() {
      const agent = this.filesAgent;
      if (!agent) return;
      for (const dir of [this.fileDir, ...Object.keys(this.expandedDirs)]) {
        const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/files?path=' + encodeURIComponent(dir)).catch(() => null);
        if (this.filesAgent !== agent) return;
        if (!res) continue;
        if (!res.ok) {
          // an expanded directory that vanished is dropped from view
          if (res.status === 404 && dir !== this.fileDir) {
            delete this.expandedDirs[dir];
            delete this.dirEntries[dir];
          }
          continue;
        }
        const entries = (await res.json()).entries;
        if (JSON.stringify(entries) !== JSON.stringify(this.dirEntries[dir])) this.dirEntries[dir] = entries;
      }
    },

    async loadDir(dir) {
      const agent = this.filesAgent;
      const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/files?path=' + encodeURIComponent(dir));
      if (!res.ok || this.filesAgent !== agent) return false;
      this.dirEntries[dir] = (await res.json()).entries;
      return true;
    },

    // the rows of the current directory, expanded subdirectories included
    get fileRows() {
      const rows = [];
      const walk = (dir, depth) => {
        for (const e of this.dirEntries[dir] || []) {
          const path = dir ? dir + '/' + e.name : e.name;
          const expanded = e.is_dir && !!this.expandedDirs[path];
          rows.push({ path, name: e.name, is_dir: e.is_dir, depth, expanded });
          if (expanded) walk(path, depth + 1);
        }
      };
      walk(this.fileDir, 0);
      return rows;
    },

    get fileDirLabel() {
      return '/' + this.fileDir;
    },

    async toggleDir(row) {
      if (this.expandedDirs[row.path]) {
        delete this.expandedDirs[row.path];
        return;
      }
      if (await this.loadDir(row.path)) this.expandedDirs[row.path] = true;
    },

    async enterDir(dir) {
      if (!(await this.loadDir(dir))) return;
      this.fileDir = dir;
    },

    fileUp() {
      if (this.fileDir) this.enterDir(this.fileDir.split('/').slice(0, -1).join('/'));
    },

    onFileRowClick(row) {
      if (row.is_dir) this.enterDir(row.path);
      else this.openFile(row.path);
    },

    get fileDirty() {
      return this.fileContent !== this.fileBase;
    },

    // whether the editor text equals the file's newest content
    get fileInSync() {
      return this.fileContent === this.fileLatest;
    },

    get openName() {
      return this.openPath ? this.openPath.split('/').pop() : '';
    },

    fileURL(suffix = '') {
      return '/api/agents/' + encodeURIComponent(this.openAgent) + '/file' + suffix + '?path=' + encodeURIComponent(this.openPath);
    },

    async openFile(path) {
      if (path === this.openPath && this.filesAgent === this.openAgent) return;
      if (this.openPath && this.fileDirty && !confirm('目前的檔案有未存檔的修改，要捨棄嗎？')) return;
      const agent = this.filesAgent;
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
      this.closeTool();
      this.stopFilePoll();
      this.openAgent = agent;
      this.openPath = path;
      this.openAbs = f.abs;
      this.clearSelection();
      this.fileContent = this.fileBase = this.fileLatest = f.content;
      this.fileVersion = f.version;
      this.filePoll = setInterval(() => this.checkFile(), FILE_POLL_MS);
    },

    closeFile() {
      if (this.openPath && this.fileDirty && !confirm('目前的檔案有未存檔的修改，要捨棄嗎？')) return;
      this.stopFilePoll();
      this.openPath = null;
      this.openAgent = null;
    },

    stopFilePoll() {
      clearInterval(this.filePoll);
      this.filePoll = null;
    },

    // pick up changes made to the file elsewhere; an untouched editor
    // follows them, an edited one keeps its text and shows the reload button
    async checkFile() {
      const path = this.openPath;
      if (!path) return;
      const vres = await fetch(this.fileURL('/version')).catch(() => null);
      if (!vres || !vres.ok || this.openPath !== path) return;
      if ((await vres.json()).version === this.fileVersion) return;
      const res = await fetch(this.fileURL()).catch(() => null);
      if (!res || !res.ok || this.openPath !== path) return;
      const f = await res.json();
      if (this.openPath !== path) return;
      const follow = !this.fileDirty;
      this.fileLatest = f.content;
      this.fileVersion = f.version;
      if (follow) this.fileContent = this.fileBase = f.content;
    },

    toggleWrap() {
      this.wrapLines = !this.wrapLines;
      try { localStorage.setItem('editorWrap', this.wrapLines ? '1' : '0'); } catch {}
    },

    get selSet() {
      return new Set(this.selLines);
    },

    // the pending selection as "file:100-102,105", or '' when none applies
    get selChip() {
      if (!this.selLines.length || !this.selFile) return '';
      return this.selFile.abs.split('/').pop() + ':' + compactLines(this.selLines);
    },

    // a click selects just that line, ctrl-click toggles it among the others,
    // shift-click adds the range from the last click
    clickLine(n, e) {
      if (!this.selLines.length || this.selFile?.abs !== this.openAbs) this.selLines = [];
      let set = new Set(this.selLines);
      if (e.shiftKey && this.selAnchor != null) {
        const [a, b] = [this.selAnchor, n].sort((x, y) => x - y);
        for (let i = a; i <= b; i++) set.add(i);
      } else if (e.ctrlKey || e.metaKey) {
        if (set.has(n)) set.delete(n);
        else set.add(n);
      } else {
        // clicking the only selected line clears it
        set = set.size === 1 && set.has(n) ? new Set() : new Set([n]);
      }
      this.selAnchor = n;
      this.selLines = [...set].sort((x, y) => x - y);
      this.selFile = { agent: this.openAgent, abs: this.openAbs };
    },

    clearSelection() {
      this.selLines = [];
      this.selAnchor = null;
      this.selFile = null;
    },

    toggleLines() {
      this.showLines = !this.showLines;
      try { localStorage.setItem('editorLines', this.showLines ? '1' : '0'); } catch {}
    },

    // how many rows (screen lines) each line takes; all 1 unless wrapping
    get lineRows() {
      const n = this.fileContent.split('\n').length;
      return this.wrapLines && this.wrapRows.length === n ? this.wrapRows : null;
    },

    // the gutter is one text block: a wrapped line's number is followed by
    // blank rows so the next number lines up with its line
    get gutterText() {
      const rows = this.lineRows;
      const n = rows ? rows.length : this.fileContent.split('\n').length;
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

    // highlight bars (top/height in rows) for the selected lines
    get selBars() {
      if (!this.selLines.length || this.selFile?.abs !== this.openAbs) return [];
      const rows = this.lineRows, starts = this.lineStarts();
      const bars = [];
      for (const n of this.selLines) {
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
      const total = this.fileContent.split('\n').length;
      if (row >= 0 && n >= 1 && n <= total) this.clickLine(n, e);
    },

    syncGutter() {
      const g = this.$refs.gutter, e = this.$refs.editor;
      if (g && e) g.scrollTop = e.scrollTop;
    },

    // measure how many rows each line takes once wrapped, with a hidden copy
    // of the editor text; waits until typing or file changes settle
    measureLines() {
      clearTimeout(this.measureTimer);
      if (!this.showLines || !this.wrapLines || !this.openPath) {
        this.$refs.mirror?.replaceChildren();
        return;
      }
      this.measureTimer = setTimeout(() => {
        const m = this.$refs.mirror, e = this.$refs.editor;
        if (!m || !e || !e.clientWidth || !this.wrapLines || !this.showLines) return;
        m.style.width = e.clientWidth + 'px';
        m.replaceChildren(...this.fileContent.split('\n').map(line => {
          const d = document.createElement('div');
          d.textContent = line || '\u200b';
          return d;
        }));
        this.wrapRows = Array.from(m.children, d => Math.max(1, Math.round(d.getBoundingClientRect().height / LINE_PX)));
        m.replaceChildren();
        this.syncGutter();
      }, MEASURE_DELAY_MS);
    },

    reloadFile() {
      this.fileContent = this.fileBase = this.fileLatest;
    },

    async saveFile() {
      if (!this.openPath || this.fileSaving) return;
      const path = this.openPath;
      const content = this.fileContent;
      this.fileSaving = true;
      try {
        const res = await fetch(this.fileURL(), {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ content }),
        });
        if (!res.ok) {
          alert('存檔失敗：' + res.status);
          return;
        }
        if (this.openPath !== path) return;
        this.fileBase = this.fileLatest = content;
        this.fileVersion = (await res.json()).version;
      } finally {
        this.fileSaving = false;
      }
    },

    onEditorKeydown(e) {
      if ((e.ctrlKey || e.metaKey) && e.key === 's') {
        e.preventDefault();
        this.saveFile();
      }
    },

    selectTool(t) {
      this.closeFileQuiet();
      if (this.openPath) return;
      this.toolShowAll = false;
      this.selectedToolId = this.selectedToolId === t.id ? null : t.id;
    },

    closeTool() {
      this.selectedToolId = null;
      this.toolShowAll = false;
    },

    // move the selection to the previous (-1) or next (1) tool
    stepTool(delta) {
      const info = this.toolInfo;
      const next = info && this.allTools[info.index + delta];
      if (next) {
        this.toolShowAll = false;
        this.selectedToolId = next.id;
      }
    },

    copyText(text) {
      navigator.clipboard?.writeText(text).catch(() => {});
    },

    // the panel's left edge is dragged to resize it
    startResize(e) {
      this.resizingTool = true;
      e.currentTarget.setPointerCapture(e.pointerId);
    },

    moveResize(e) {
      if (!this.resizingTool) return;
      // keep the sidebar and a usable message area visible
      const max = window.innerWidth - SIDEBAR_WIDTH - MIN_MESSAGES_WIDTH;
      this.toolWidth = Math.round(Math.min(Math.max(window.innerWidth - e.clientX, MIN_TOOL_WIDTH), Math.max(max, MIN_TOOL_WIDTH)));
    },

    endResize(e) {
      if (!this.resizingTool) return;
      this.resizingTool = false;
      e.currentTarget.releasePointerCapture(e.pointerId);
      try { localStorage.setItem('toolPanelWidth', String(this.toolWidth)); } catch {}
    },

    onScroll() {
      const el = this.$refs.messages;
      if (!el) return;
      // stick to the bottom unless the user scrolled up to read history
      // a scroll we made ourselves says nothing about the user: content that
      // grew since may make the gap look big and wrongly stop following
      const ours = el.scrollTop === this.programmaticTop;
      this.programmaticTop = null;
      if (ours) return;
      this.stick = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
      if (this.historyReady && el.scrollTop < 60 && this.hasMore && !this.loadingOlder) {
        this.loadOlder(true);
      }
    },

    // scroll to the bottom now and once more shortly after: the content can
    // still grow once rendering and layout settle
    scrollToBottom(force) {
      const el = this.$refs.messages;
      if (!el || !(force || this.stick)) return;
      el.scrollTop = el.scrollHeight;
      this.programmaticTop = el.scrollTop;
      clearTimeout(this.scrollSettleTimer);
      this.scrollSettleTimer = setTimeout(() => {
        if (!(force || this.stick)) return;
        el.scrollTop = el.scrollHeight;
        this.programmaticTop = el.scrollTop;
      }, 50);
    },

    async newSession(agent) {
      const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/sessions', { method: 'POST' });
      const data = await res.json();
      this.selectSession(agent, data.id);
    },

    async send() {
      const typed = this.input.trim();
      if (!typed || this.sending) return;
      // the selected lines go ahead of the text; only for the agent that owns the file
      const sel = this.selChip && this.selFile.agent === this.selectedAgent ? this.selFile : null;
      const content = sel ? `[selected: ${JSON.stringify(sel.abs)} line:${this.selLines.join(',')}]\n${typed}` : typed;
      this.input = '';
      this.sending = true;
      this.answering = true;
      this.turn = null;
      // the user message shows up with the turn the server starts for it
      let res;
      try {
        res = await fetch('/api/agents/' + encodeURIComponent(this.selectedAgent) + '/sessions/' + encodeURIComponent(this.selectedSession) + '/messages', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ content }),
        });
      } catch {
        res = null;
      }
      if (!res || !res.ok) {
        this.sending = false;
        this.answering = false;
        this.input = typed;
      } else if (sel) {
        this.clearSelection();
      }
    },

    // one shared SSE connection carries the session list plus the events for
    // the session we're listening to. A (re)connection always starts afresh:
    // the server sends the session list and each subscribed session's state.
    initSSE() {
      if (sseClient) return;
      sseClient = new SseClient();
      sseClient.onLive = (v) => { this.sseLive = v; };
      sseClient.addEventListener('sessions', (data) => { this.agents = data; });
      sseClient.connect();
      this.$nextTick(() => this.followBottom());
    },

    // keep a view that is at the bottom there as content changes (streamed
    // text, rendered markdown), before the browser paints the change
    followBottom() {
      const follow = () => { if (this.stick) this.scrollToBottom(false); };
      const el = this.$refs.messages;
      new MutationObserver(follow).observe(el, { childList: true, subtree: true, characterData: true });
      // the area also changes size, e.g. when the tool panel opens or resizes
      new ResizeObserver(follow).observe(el);
    },

    // listenSession switches which session's events this connection receives;
    // passing null stops listening to any session
    listenSession(id) {
      const c = sseClient;
      if (!c) return;
      if (sessHandlers) {
        for (const [name, fn] of Object.entries(sessHandlers)) c.removeEventListener(name, fn);
      }
      if (!id) {
        sessHandlers = null;
        return;
      }
      // all of the session's events come as one event, told apart by type
      sessHandlers = { [`session:${this.selectedAgent}/${id}`]: (p) => this.onSessionEvent(p) };
      for (const [name, fn] of Object.entries(sessHandlers)) c.addEventListener(name, fn);
    },

    onSessionEvent(p) {
      switch (p.type) {
        // sent on every subscription (session switch, reconnect), after the
        // turn event: the recent history, without the running turn
        case 'history':
          this.messages = p.pages.flatMap(pg => pg.messages);
          this.hasMore = p.has_more;
          this.oldestPage = p.pages.length ? p.pages[0].id : null;
          const force = this.scrollOnHistory;
          this.scrollOnHistory = false;
          this.historyGen++;
          if (force) this.stick = true;
          this.$nextTick(() => this.scrollToBottom(force));
          // let the scroll to the bottom settle before older pages may load
          if (force) {
            const gen = this.historyGen;
            setTimeout(() => { if (gen === this.historyGen) this.historyReady = true; }, 150);
          } else {
            this.historyReady = true;
          }
          break;
        // the whole in-progress turn, or null when none is running
        case 'turn':
          if (p.turn == null) {
            this.turn = null;
            this.sending = false;
            this.answering = false;
            break;
          }
          for (const m of p.turn.messages) {
            m.tool_calls = m.tool_calls || [];
          }
          this.turn = p.turn;
          this.sending = true;
          this.answering = !p.turn.answered;
          this.stick = true;
          this.$nextTick(() => this.scrollToBottom(true));
          break;
        // streamed text of an assistant message, or a user message
        case 'delta': {
          const m = this.turnMessage(p, p.role);
          if (!m) break;
          m.text = (m.text || '') + p.text;
          this.$nextTick(() => this.scrollToBottom());
          break;
        }
        case 'tool-call': {
          const m = this.turnMessage(p, 'assistant');
          if (!m) break;
          m.tool_calls.push({ ...p.tool });
          this.$nextTick(() => this.scrollToBottom());
          break;
        }
        case 'tool-result': {
          const m = this.turnMessage(p, 'assistant');
          const t = m && m.tool_calls.find(t => t.id === p.id);
          if (t) { t.output = p.output; t.is_error = p.is_error; }
          this.$nextTick(() => this.scrollToBottom());
          break;
        }
        // the model has finished responding; stop the typing indicator
        case 'answer':
          if (this.turn && this.turn.id === p.turn) {
            this.turn.answered = true;
            this.answering = false;
          }
          break;
        // the recorded messages of the turn replace its provisional view in
        // one step, so nothing flickers
        case 'turn-done':
          if (!this.turn || this.turn.id !== p.turn) break;
          this.messages.push(...p.messages);
          this.turn = null;
          this.sending = false;
          this.answering = false;
          this.$nextTick(() => this.scrollToBottom());
          break;
      }
    },

    // the in-progress turn's message at p.index, created when it is the next
    // one; null when the event belongs to another turn
    turnMessage(p, role) {
      if (!this.turn || this.turn.id !== p.turn) return null;
      const ms = this.turn.messages;
      if (p.index === ms.length) ms.push({ role: role || 'assistant', text: '', tool_calls: [] });
      return ms[p.index] || null;
    },

    editSummary(s) {
      this.editText = s.summary || '';
      this.editingSession = s.id;
    },

    async saveSummary(agent, id) {
      // enter and the following blur both land here; only the first saves
      if (this.editingSession !== id) return;
      this.editingSession = null;
      await fetch('/api/agents/' + encodeURIComponent(agent) + '/sessions/' + encodeURIComponent(id) + '/summary', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ summary: this.editText }),
      });
    },

    async deleteSession(agent, s) {
      if (!confirm('刪除這個 session？\n' + (s.summary || s.id))) return;
      const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/sessions/' + encodeURIComponent(s.id), { method: 'DELETE' });
      if (!res.ok) {
        alert('刪除失敗：' + res.status);
        return;
      }
      if (this.selectedSession === s.id) {
        this.listenSession(null);
        this.selectedSession = null;
        this.closeTool();
        this.messages = [];
        this.turn = null;
      }
    },

    fmtTime(iso) {
      if (!iso) return '';
      const d = new Date(iso);
      return d.toLocaleString();
    },
  };
}

Alpine.data('app', app);
Alpine.start();
