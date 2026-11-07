// The workspace file list in the sidebar. It shows the agent in the browse
// store and asks the editor to open files by event.
import Alpine from './alpine.esm.js';
import { emit } from './bus.js';

const POLL_MS = 2000;

export function fileBrowser() {
  return {
    dir: '', // current directory, '' is the workspace root
    entries: {}, // directory path -> entries, for every listed directory
    expanded: {},
    poll: null,

    init() {
      this.$watch('$store.browse.agent', (agent) => {
        if (agent) this.open(agent);
        else this.stop();
      });
    },

    get agent() {
      return Alpine.store('browse').agent;
    },

    async open(agent) {
      this.dir = '';
      this.entries = {};
      this.expanded = {};
      await this.load('');
      clearInterval(this.poll);
      this.poll = setInterval(() => this.refresh(), POLL_MS);
    },

    stop() {
      clearInterval(this.poll);
      this.poll = null;
    },

    listURL(dir) {
      return '/api/agents/' + encodeURIComponent(this.agent) + '/files?path=' + encodeURIComponent(dir);
    },

    async load(dir) {
      const agent = this.agent;
      const res = await fetch(this.listURL(dir));
      if (!res.ok || this.agent !== agent) return false;
      this.entries[dir] = (await res.json()).entries;
      return true;
    },

    // relist the visible directories so files created or removed elsewhere
    // show up; unchanged listings are left alone
    async refresh() {
      const agent = this.agent;
      if (!agent) return;
      for (const dir of [this.dir, ...Object.keys(this.expanded)]) {
        const res = await fetch(this.listURL(dir)).catch(() => null);
        if (this.agent !== agent) return;
        if (!res) continue;
        if (!res.ok) {
          // an expanded directory that vanished is dropped from view
          if (res.status === 404 && dir !== this.dir) {
            delete this.expanded[dir];
            delete this.entries[dir];
          }
          continue;
        }
        const entries = (await res.json()).entries;
        if (JSON.stringify(entries) !== JSON.stringify(this.entries[dir])) this.entries[dir] = entries;
      }
    },

    // the rows of the current directory, expanded subdirectories included
    get rows() {
      const rows = [];
      const walk = (dir, depth) => {
        for (const e of this.entries[dir] || []) {
          const path = dir ? dir + '/' + e.name : e.name;
          const expanded = e.is_dir && !!this.expanded[path];
          rows.push({ path, name: e.name, is_dir: e.is_dir, depth, expanded });
          if (expanded) walk(path, depth + 1);
        }
      };
      walk(this.dir, 0);
      return rows;
    },

    get dirLabel() {
      return '/' + this.dir;
    },

    async toggleDir(row) {
      if (this.expanded[row.path]) {
        delete this.expanded[row.path];
        return;
      }
      if (await this.load(row.path)) this.expanded[row.path] = true;
    },

    async enterDir(dir) {
      if (!(await this.load(dir))) return;
      this.dir = dir;
    },

    up() {
      if (this.dir) this.enterDir(this.dir.split('/').slice(0, -1).join('/'));
    },

    onRowClick(row) {
      if (row.is_dir) this.enterDir(row.path);
      else emit('file:open', { agent: this.agent, path: row.path });
    },

    isOpen(row) {
      const open = Alpine.store('openFile');
      return !row.is_dir && open.path === row.path && open.agent === this.agent;
    },
  };
}
