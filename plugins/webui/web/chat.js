// The conversation area: the selected session's history, its running turn,
// the composer and the scrolling that follows them.
import Alpine from './alpine.esm.js';
import { renderMarkdown } from './markdown.js';
import { stream } from './stream.js';

// the session event handler currently registered on the stream, so that
// switching sessions can remove it
let sessionListener = null;

export function chat() {
  return {
    renderMarkdown,
    agentInfo: {},
    // the agent config being edited; an empty max_steps means the default
    form: {},
    savingConfig: false,
    configError: '',
    messages: [],
    hasMore: false,
    oldestPage: null,
    loadingOlder: false,
    input: '',
    sending: false,
    answering: false,
    stick: true,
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
    historyGen: 0,

    init() {
      this.$watch('$store.nav.key', () => this.onNavigate());
      // the tool panel shows tools of this conversation
      Alpine.effect(() => {
        const tools = Alpine.store('tools');
        tools.items = this.steps.flatMap(m => m.tool_calls || []);
        tools.liveIds = this.turn ? this.turn.messages.flatMap(m => (m.tool_calls || []).map(t => t.id)) : [];
      });
      this.$nextTick(() => this.followBottom());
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

    // the selection changed: show the agent, or open the session
    async onNavigate() {
      const { agent, session } = Alpine.store('nav');
      Alpine.store('tools').close();
      this.sending = false;
      this.answering = false;
      this.turn = null;
      this.messages = [];
      if (!session) {
        this.listenSession(null);
        if (!agent) return;
        this.agentInfo = {};
        this.configError = '';
        const res = await fetch('/api/agents/' + encodeURIComponent(agent));
        const info = await res.json();
        // the selection may have changed while fetching
        if (Alpine.store('nav').agent !== agent || Alpine.store('nav').session) return;
        this.agentInfo = info;
        this.resetConfig();
        return;
      }
      this.input = '';
      this.hasMore = false;
      this.oldestPage = null;
      // subscribing makes the server send the session's history and turn
      // (a session switch behaves like a reconnect)
      this.listenSession(agent, session);
      this.historyReady = false;
      this.historyGen++;
      this.scrollOnHistory = true;
      this.stick = true;
      this.$nextTick(() => this.scrollToBottom(true));
    },

    resetConfig() {
      const c = this.agentInfo.config || {};
      this.form = {
        model: c.model || '',
        max_steps: c.max_steps ? String(c.max_steps) : '',
        workspace: c.workspace || '',
        loam_path: c.loam_path || '',
      };
      this.configError = '';
    },

    // the form in the shape the config API takes
    configBody() {
      return {
        model: this.form.model,
        max_steps: Number(this.form.max_steps) || 0,
        workspace: this.form.workspace.trim(),
        loam_path: this.form.loam_path.trim(),
      };
    },

    configDirty() {
      const c = this.agentInfo.config;
      if (!c) return false;
      const b = this.configBody();
      return Object.keys(b).some(k => b[k] !== (c[k] || (typeof b[k] === 'number' ? 0 : '')));
    },

    // the selected model's context window
    modelContextWindow() {
      const m = (this.agentInfo.models || []).find(m => m.selector === this.form.model);
      return (m && m.context_window) || this.agentInfo.default_context_window || '';
    },

    async saveConfig() {
      const agent = this.agentInfo.name;
      this.savingConfig = true;
      this.configError = '';
      try {
        const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/config', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(this.configBody()),
        });
        const data = await res.json();
        if (!res.ok) {
          this.configError = data.error || ('儲存失敗（' + res.status + '）');
          return;
        }
        if (this.agentInfo.name !== agent) return;
        this.agentInfo = data;
        this.resetConfig();
      } catch (e) {
        this.configError = '儲存失敗：' + e.message;
      } finally {
        this.savingConfig = false;
      }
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
      const nav = Alpine.store('nav');
      const agent = nav.agent, id = nav.session, gen = this.historyGen;
      try {
        const res = await fetch(this.historyURL(agent, id, this.oldestPage));
        if (res.ok) {
          const data = await res.json();
          // the history was replaced (another session, a reload) meanwhile
          if (this.historyGen !== gen || nav.agent !== agent || nav.session !== id) return;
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

    // keep a view that is at the bottom there as content changes (streamed
    // text, rendered markdown), before the browser paints the change
    followBottom() {
      const follow = () => { if (this.stick) this.scrollToBottom(false); };
      const el = this.$refs.messages;
      new MutationObserver(follow).observe(el, { childList: true, subtree: true, characterData: true });
      // the area also changes size, e.g. when a side panel opens or resizes
      new ResizeObserver(follow).observe(el);
    },

    async send() {
      const typed = this.input.trim();
      if (!typed || this.sending) return;
      const nav = Alpine.store('nav');
      const attach = Alpine.store('attach');
      const prefix = attach.prefixFor(nav.agent);
      this.input = '';
      this.sending = true;
      this.answering = true;
      this.turn = null;
      // the user message shows up with the turn the server starts for it
      let res;
      try {
        res = await fetch('/api/agents/' + encodeURIComponent(nav.agent) + '/sessions/' + encodeURIComponent(nav.session) + '/messages', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ content: prefix + typed }),
        });
      } catch {
        res = null;
      }
      if (!res || !res.ok) {
        this.sending = false;
        this.answering = false;
        this.input = typed;
      } else if (prefix) {
        attach.clear();
      }
    },

    // listenSession switches which session's events this connection receives;
    // with no session it stops listening to any
    listenSession(agent, id) {
      if (sessionListener) stream.removeEventListener(sessionListener.name, sessionListener.fn);
      sessionListener = null;
      if (!id) return;
      // all of the session's events come as one event, told apart by type
      sessionListener = { name: `session:${agent}/${id}`, fn: (p) => this.onSessionEvent(p) };
      stream.addEventListener(sessionListener.name, sessionListener.fn);
    },

    onSessionEvent(p) {
      switch (p.type) {
        // sent on every subscription (session switch, reconnect), after the
        // turn event: the recent history, without the running turn
        case 'history': {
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
        }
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
  };
}
