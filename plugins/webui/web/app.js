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

function storedToolWidth() {
  try {
    const n = parseInt(localStorage.getItem('toolPanelWidth'), 10);
    if (n >= MIN_TOOL_WIDTH) return n;
  } catch {}
  return DEFAULT_TOOL_WIDTH;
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

    // every tool of the conversation, in order
    get allTools() {
      return this.steps.flatMap(s => s.tools);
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

    // history messages followed by the in-progress turn's, all in the shape
    // {role, text, tools}
    get steps() {
      const live = this.turn ? this.turn.messages : [];
      return this.messages.concat(live).map(m => ({
        role: m.role,
        text: m.text,
        tools: m.tool_calls || [],
      }));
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

    selectTool(t) {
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
      const content = this.input.trim();
      if (!content || this.sending) return;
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
        this.input = content;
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
