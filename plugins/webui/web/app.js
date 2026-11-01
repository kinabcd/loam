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

function app() {
  return {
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
    sse: null,
    sseLive: false,
    stick: true,
    editingSession: null,
    editText: '',
    streaming: { steps: [] },

    // history messages followed by the in-progress streaming steps, all in
    // the shape {role, text, tools}
    get steps() {
      const history = this.messages.map(m => ({
        role: m.role,
        text: m.text,
        tools: m.tool_calls || [],
      }));
      const live = this.streaming.steps.map(s => ({ role: 'assistant', text: s.text, tools: s.tools }));
      return history.concat(live);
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

    async loadAgents() {
      const res = await fetch('/api/agents');
      this.agents = await res.json();
    },

    async selectAgent(name) {
      this.closeSSE();
      this.selectedAgent = name;
      this.selectedSession = null;
      this.messages = [];
      this.sending = false;
      this.answering = false;
      this.resetStreaming();
      const res = await fetch('/api/agents/' + encodeURIComponent(name));
      this.agentInfo = await res.json();
    },

    async selectSession(agent, id) {
      this.closeSSE();
      this.selectedAgent = agent;
      this.selectedSession = id;
      this.input = '';
      this.sending = false;
      this.answering = false;
      this.resetStreaming();
      this.messages = [];
      this.hasMore = false;
      this.oldestPage = null;
      const res = await fetch(this.historyURL(agent, id, null));
      const data = await res.json();
      // the user may have switched sessions while the fetch was in flight
      if (this.selectedAgent !== agent || this.selectedSession !== id) return;
      this.messages = data.pages.flatMap(p => p.messages);
      this.hasMore = data.has_more;
      this.oldestPage = data.pages.length ? data.pages[0].id : null;
      this.openSSE(id);
      this.stick = true;
      this.$nextTick(() => this.scrollToBottom(true));
    },

    historyURL(agent, id, before) {
      let url = '/api/agents/' + encodeURIComponent(agent) + '/sessions/' + encodeURIComponent(id) + '/history';
      if (before) url += '?before=' + encodeURIComponent(before);
      return url;
    },

    async loadOlder() {
      if (!this.oldestPage || this.loadingOlder) return;
      this.loadingOlder = true;
      const el = this.$refs.messages;
      const prevHeight = el.scrollHeight;
      const prevTop = el.scrollTop;
      const agent = this.selectedAgent, id = this.selectedSession;
      try {
        const res = await fetch(this.historyURL(agent, id, this.oldestPage));
        if (res.ok) {
          const data = await res.json();
          // the user may have switched sessions while the fetch was in flight
          if (this.selectedAgent !== agent || this.selectedSession !== id) return;
          const older = data.pages.flatMap(p => p.messages);
          this.messages = older.concat(this.messages);
          this.hasMore = data.has_more;
          this.oldestPage = data.pages.length ? data.pages[0].id : null;
          this.$nextTick(() => { el.scrollTop = el.scrollHeight - prevHeight + prevTop; });
        }
      } finally {
        this.loadingOlder = false;
      }
    },

    onScroll() {
      const el = this.$refs.messages;
      if (!el) return;
      // stick to the bottom unless the user scrolled up to read history
      this.stick = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
      if (el.scrollTop < 60 && this.hasMore && !this.loadingOlder) {
        this.loadOlder();
      }
    },

    scrollToBottom(force) {
      const el = this.$refs.messages;
      if (el && (force || this.stick)) el.scrollTop = el.scrollHeight;
    },

    async newSession(agent) {
      const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/sessions', { method: 'POST' });
      const data = await res.json();
      await this.loadAgents();
      this.selectSession(agent, data.id);
    },

    async send() {
      const content = this.input.trim();
      if (!content || this.sending) return;
      this.input = '';
      this.sending = true;
      this.answering = true;
      this.resetStreaming();
      // the user message shows up via the "message" SSE event (forwarded
      // from HookBeforeChat); refreshHistory replaces it with the recorded
      // version when the turn finishes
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

    resetStreaming() {
      this.streaming = { steps: [] };
    },

    // the in-progress step of the streaming view, created on demand;
    // lower steps are padded so the array stays dense for x-for
    step(n) {
      const steps = this.streaming.steps;
      for (let i = steps.length; i < n; i++) steps[i] = { text: '', tools: [] };
      return steps[n - 1];
    },

    // the agent list refreshes on every connect (initial or automatic
    // reconnect) and whenever any session starts or finishes work or its saved data changes
    openGlobalSSE() {
      const es = new EventSource('/api/events');
      es.addEventListener('connected', () => this.loadAgents());
      es.addEventListener('working', () => this.loadAgents());
      es.addEventListener('session', () => this.loadAgents());
    },

    openSSE(id) {
      const es = new EventSource('/api/sessions/' + encodeURIComponent(id) + '/events');
      this.sse = es;
      es.addEventListener('connected', () => { this.sseLive = true; });
      es.addEventListener('state', (e) => {
        // a turn is already in progress (e.g. we refreshed mid-turn);
        // restore the user message, streamed text, and tool calls
        const d = JSON.parse(e.data);
        this.sending = true;
        this.answering = !d.answered;
        this.streaming = { steps: (d.steps || []).map(s => ({
          text: s.text,
          tools: (s.tools || []).map(t => ({ ...t, open: false })),
        })) };
        this.messages.push({ role: 'user', text: d.user });
        this.stick = true;
        this.$nextTick(() => this.scrollToBottom(true));
      });
      es.addEventListener('delta', (e) => {
        const d = JSON.parse(e.data);
        this.step(d.step).text += d.text;
        this.stick = true;
        this.$nextTick(() => this.scrollToBottom());
      });
      es.addEventListener('tool_call', (e) => {
        const d = JSON.parse(e.data);
        this.step(d.step).tools.push({ id: d.id, name: d.name, emoji: d.emoji, input: d.input, output: '', is_error: false, open: false });
        this.stick = true;
        this.$nextTick(() => this.scrollToBottom());
      });
      es.addEventListener('tool_result', (e) => {
        const d = JSON.parse(e.data);
        const t = this.step(d.step).tools.find(t => t.id === d.id);
        if (t) { t.output = d.output; t.is_error = d.is_error; }
        this.$nextTick(() => this.scrollToBottom());
      });
      es.addEventListener('message', (e) => {
        const d = JSON.parse(e.data);
        // a message entered this session (from this or another browser);
        // show it now and let the done refresh replace it
        this.sending = true;
        this.answering = true;
        this.messages.push({ role: 'user', text: d.content });
        this.stick = true;
        this.$nextTick(() => this.scrollToBottom(true));
      });
      es.addEventListener('answer', () => {
        // the model has finished responding; stop the typing indicator
        // (the streaming block stays until done refreshes history)
        this.answering = false;
      });
      es.addEventListener('done', () => {
        this.sending = false;
        this.answering = false;
        // removing the streaming block shrinks the content and fires a scroll
        // event that can clear stick before the refresh lands; pass the
        // pre-done stick state so a pinned view is force-scrolled back
        const wasSticking = this.stick;
        this.resetStreaming();
        this.refreshHistory(wasSticking);
        // the turn is persisted now, so a just-created session (or an
        // updated summary/count) may have appeared in the store
        this.loadAgents();
      });
      es.onerror = () => { this.sseLive = false; };
    },

    closeSSE() {
      if (this.sse) { this.sse.close(); this.sse = null; }
      this.sseLive = false;
    },

    async refreshHistory(force) {
      if (!this.selectedSession) return;
      const res = await fetch(this.historyURL(this.selectedAgent, this.selectedSession, null));
      if (res.ok) {
        const data = await res.json();
        this.messages = data.pages.flatMap(p => p.messages);
        this.hasMore = data.has_more;
        this.oldestPage = data.pages.length ? data.pages[0].id : null;
        this.$nextTick(() => this.scrollToBottom(force));
      }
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
      await this.loadAgents();
    },

    async deleteSession(agent, s) {
      if (!confirm('刪除這個 session？\n' + (s.summary || s.id))) return;
      const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/sessions/' + encodeURIComponent(s.id), { method: 'DELETE' });
      if (!res.ok) {
        alert('刪除失敗：' + res.status);
        return;
      }
      if (this.selectedSession === s.id) {
        this.closeSSE();
        this.selectedSession = null;
        this.messages = [];
        this.resetStreaming();
      }
      await this.loadAgents();
    },

    fmtTime(iso) {
      if (!iso) return '';
      const d = new Date(iso);
      return d.toLocaleString();
    },
  };
}
