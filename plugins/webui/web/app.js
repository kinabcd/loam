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
      const res = await fetch(this.historyURL(agent, id, null));
      const data = await res.json();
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
      const res = await fetch(this.historyURL(this.selectedAgent, this.selectedSession, this.oldestPage));
      if (res.ok) {
        const data = await res.json();
        const older = data.pages.flatMap(p => p.messages);
        this.messages = older.concat(this.messages);
        this.hasMore = data.has_more;
        this.oldestPage = data.pages.length ? data.pages[0].id : null;
        this.$nextTick(() => { el.scrollTop = el.scrollHeight - prevHeight + prevTop; });
      }
      this.loadingOlder = false;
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

    async newSession() {
      const res = await fetch('/api/agents/' + encodeURIComponent(this.selectedAgent) + '/sessions', { method: 'POST' });
      const data = await res.json();
      await this.loadAgents();
      this.selectSession(this.selectedAgent, data.id);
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

    fmtTime(iso) {
      if (!iso) return '';
      const d = new Date(iso);
      return d.toLocaleString();
    },
  };
}
