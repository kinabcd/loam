// The tool details panel. The conversation publishes its tools here; this
// store decides which one is shown and how.
import Alpine from './alpine.esm.js';

// how much tool output is shown before offering the rest
const OUTPUT_LIMIT = 100000;

export function registerTools() {
  Alpine.store('tools', {
    items: [], // every tool of the conversation, in order (set by the conversation)
    liveIds: [], // ids of the tools in the running turn (set by the conversation)
    // the selected tool is found again by id because a finished turn
    // replaces its tool objects with the recorded ones
    selectedId: null,
    showAll: false,

    init() {
      // the panel closes when another panel takes the space
      Alpine.effect(() => {
        if (Alpine.store('panel').kind !== 'tool') {
          this.selectedId = null;
          this.showAll = false;
        }
      });
    },

    // the selected tool with how to present it, or null when none is shown
    get info() {
      if (this.selectedId == null) return null;
      const index = this.items.findIndex(t => t.id === this.selectedId);
      if (index < 0) return null;
      const tool = this.items[index];
      const live = this.liveIds.includes(tool.id);
      const state = tool.is_error ? 'error' : tool.output ? 'done' : live ? 'running' : 'done';
      const output = tool.output || '';
      const truncated = !this.showAll && output.length > OUTPUT_LIMIT;
      return {
        tool, index, count: this.items.length, state,
        status: { error: '失敗', done: '完成', running: '執行中…' }[state],
        output: truncated ? output.slice(0, OUTPUT_LIMIT) : output,
        truncated,
      };
    },

    // selecting the shown tool again closes the panel
    select(id) {
      if (this.selectedId === id) {
        this.close();
        return;
      }
      if (!Alpine.store('panel').request('tool')) return;
      this.showAll = false;
      this.selectedId = id;
    },

    close() {
      this.selectedId = null;
      this.showAll = false;
      Alpine.store('panel').release('tool');
    },

    // move the selection to the previous (-1) or next (1) tool
    step(delta) {
      const info = this.info;
      const next = info && this.items[info.index + delta];
      if (next) {
        this.showAll = false;
        this.selectedId = next.id;
      }
    },

    copy(text) {
      navigator.clipboard?.writeText(text).catch(() => {});
    },
  });
}
