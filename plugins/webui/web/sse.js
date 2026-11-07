// SseClient is a single multiplexed SSE connection to /api/stream. It
// receives exactly the events whose names are registered as listeners, and
// reconnects itself when the browser gives up on its built-in retry.
// Listeners get each event's parsed payload.
export class SseClient {
  #listeners = new Map(); // event name -> Set of listener functions
  #es = null;
  #id = null;
  #live = false;
  #listenTimer = null;
  #listenSeq = 0; // numbers the listen requests so a late old one cannot win
  onLive = null; // called with the new live state

  connect() {
    if (this.#es != null) return;
    const es = new EventSource('/api/stream');
    this.#es = es;
    es.onopen = () => this.#setLive(true);
    // every event is a default message: {event: name, data: payload}
    es.onmessage = (e) => {
      const { event, data } = JSON.parse(e.data);
      if (event === 'id') {
        this.#id = data;
        this.#sendListen();
        return;
      }
      const set = this.#listeners.get(event);
      if (set) for (const fn of [...set]) fn(data);
    };
    es.onerror = () => {
      this.#setLive(false);
      // CLOSED means the browser gave up on its built-in auto-reconnect
      // (e.g. the server returned a non-2xx); recreate the stream ourselves
      if (es.readyState === EventSource.CLOSED && this.#es === es) {
        this.#es = null;
        this.#id = null;
        setTimeout(() => this.connect(), 5000);
      }
    };
  }

  #setLive(v) {
    if (this.#live === v) return;
    this.#live = v;
    if (this.onLive) this.onLive(v);
  }

  addEventListener(name, fn) {
    let set = this.#listeners.get(name);
    if (!set) {
      set = new Set();
      this.#listeners.set(name, set);
      this.#sendListen();
    }
    set.add(fn);
  }

  removeEventListener(name, fn) {
    const set = this.#listeners.get(name);
    if (!set) return;
    set.delete(fn);
    if (set.size === 0) {
      this.#listeners.delete(name);
      this.#sendListen();
    }
  }

  // tell the server which event names this connection receives; debounced so
  // a burst of add/remove calls (e.g. a session switch) collapses into one
  // POST and an out-of-order arrival can't overwrite a newer subscription
  #sendListen() {
    if (this.#id == null) return;
    if (this.#listenTimer != null) return;
    this.#listenTimer = setTimeout(async () => {
      this.#listenTimer = null;
      const id = this.#id;
      if (id == null) return;
      let ok = false, stale = false;
      try {
        const res = await fetch('/api/stream', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ id, seq: ++this.#listenSeq, names: [...this.#listeners.keys()] }),
        });
        ok = res.ok;
        // 404: the server no longer knows this connection; a new id event
        // will re-send the subscription, so retrying would be pointless
        stale = res.status === 404;
      } catch {}
      // a failed request would leave the server routing nothing to us while
      // the stream still looks live, so try again unless the id moved on
      if (!ok && !stale && this.#id === id) {
        this.#listenTimer = setTimeout(() => {
          this.#listenTimer = null;
          this.#sendListen();
        }, 1000);
      }
    }, 10);
  }
}
