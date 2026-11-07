// The right-hand side of the page holds one panel at a time (tool details or
// the text editor) and they share a width the user can drag.
import Alpine from './alpine.esm.js';

const MIN_WIDTH = 280;
const DEFAULT_WIDTH = 440;
const SIDEBAR_WIDTH = 300;
const MIN_MESSAGES_WIDTH = 320;

function storedWidth() {
  try {
    const n = parseInt(localStorage.getItem('toolPanelWidth'), 10);
    if (n >= MIN_WIDTH) return n;
  } catch {}
  return DEFAULT_WIDTH;
}

export function registerPanel() {
  Alpine.store('panel', {
    kind: null, // 'tool', 'editor' or null
    width: storedWidth(),
    guards: {},

    // a panel that wants the space; the open one can refuse by its guard
    request(kind) {
      if (this.kind && this.kind !== kind) {
        const guard = this.guards[this.kind];
        if (guard && !guard()) return false;
      }
      this.kind = kind;
      return true;
    },

    release(kind) {
      if (this.kind === kind) this.kind = null;
    },

    // registers a function that says whether the panel may be closed to
    // make room for another
    guard(kind, fn) {
      this.guards[kind] = fn;
    },
  });

  // x-panel-resizer: dragging the element resizes the panel
  Alpine.directive('panel-resizer', (el) => {
    let resizing = false;
    el.addEventListener('pointerdown', (e) => {
      resizing = true;
      el.setPointerCapture(e.pointerId);
    });
    el.addEventListener('pointermove', (e) => {
      if (!resizing) return;
      // keep the sidebar and a usable message area visible
      const max = window.innerWidth - SIDEBAR_WIDTH - MIN_MESSAGES_WIDTH;
      Alpine.store('panel').width = Math.round(Math.min(Math.max(window.innerWidth - e.clientX, MIN_WIDTH), Math.max(max, MIN_WIDTH)));
    });
    const end = (e) => {
      if (!resizing) return;
      resizing = false;
      el.releasePointerCapture(e.pointerId);
      try { localStorage.setItem('toolPanelWidth', String(Alpine.store('panel').width)); } catch {}
    };
    el.addEventListener('pointerup', end);
    el.addEventListener('pointercancel', end);
  });
}
