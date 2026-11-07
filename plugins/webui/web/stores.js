// State shared between regions of the page. Each store has one owner that
// writes it; the others only read it or call its methods.
import Alpine from './alpine.esm.js';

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

export function registerStores() {
  // whether the SSE connection is up
  Alpine.store('conn', { live: false });

  // the agent and session the user is looking at
  Alpine.store('nav', {
    agent: null,
    session: null,

    // changes whenever the selection does
    get key() {
      return this.agent + '/' + this.session;
    },

    selectAgent(name) {
      this.agent = name;
      this.session = null;
    },

    selectSession(agent, id) {
      this.agent = agent;
      this.session = id;
    },

    clearSession() {
      this.session = null;
    },

    async newSession(agent) {
      const res = await fetch('/api/agents/' + encodeURIComponent(agent) + '/sessions', { method: 'POST' });
      const data = await res.json();
      this.selectSession(agent, data.id);
    },
  });

  // the agent whose workspace the sidebar is browsing, or null
  Alpine.store('browse', { agent: null });

  // the file the editor has open, or nulls
  Alpine.store('openFile', { agent: null, path: null });

  // file lines picked in the editor to go with the next message
  Alpine.store('attach', {
    agent: null,
    abs: null,
    lines: [],

    set(agent, abs, lines) {
      this.agent = agent;
      this.abs = abs;
      this.lines = lines;
    },

    clear() {
      this.agent = this.abs = null;
      this.lines = [];
    },

    // "file:100-102,105", or '' when nothing is picked
    get label() {
      if (!this.abs || !this.lines.length) return '';
      return this.abs.split('/').pop() + ':' + compactLines(this.lines);
    },

    // the line that goes ahead of a message to this agent, or ''; the lines
    // are only meaningful to the agent whose workspace has the file
    prefixFor(agent) {
      if (!this.abs || !this.lines.length || this.agent !== agent) return '';
      return `[selected: ${JSON.stringify(this.abs)} line:${this.lines.join(',')}]\n`;
    },
  });
}
