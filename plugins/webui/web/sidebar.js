// The agent and session list on the left.
import Alpine from './alpine.esm.js';
import { stream } from './stream.js';

export function sidebar() {
  return {
    agents: [],
    editingSession: null,
    editText: '',

    init() {
      // the server pushes the whole list on connect and after every change
      stream.addEventListener('sessions', (data) => { this.agents = data; });
    },

    // the agents on show: only the one being browsed while files are open
    get visibleAgents() {
      const browsing = Alpine.store('browse').agent;
      return browsing ? this.agents.filter(a => a.name === browsing) : this.agents;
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
      const nav = Alpine.store('nav');
      if (nav.session === s.id) nav.clearSession();
    },

    fmtTime(iso) {
      if (!iso) return '';
      return new Date(iso).toLocaleString();
    },
  };
}
