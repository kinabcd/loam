// The conversation area: the selected session's history, its running turn,
// the composer and the scrolling that follows them.
import { css, html, LitElement, nothing, type PropertyValues } from "lit";
import { customElement, query, state } from "lit/decorators.js";
import { live } from "lit/directives/live.js";
import { unsafeHTML } from "lit/directives/unsafe-html.js";
import { api, ApiError, type SessionEvent, type Turn, type ViewMessage, type ViewTool } from "../api.ts";
import { renderMarkdown } from "../markdown.ts";
import { stream } from "../sse.ts";
import { agentNames, attach, conn, details, drawer, nav, sessionFiles, StoreController, thinking, tools, type Detail } from "../store.ts";
import { baseStyles, btnStyles, drawerBtnStyles, monoFont } from "../styles.ts";

// rendered markdown by message, so that a streamed delta only renders the
// message it belongs to
const rendered = new WeakMap<ViewMessage, { text: string; html: string }>();

function markdownOf(m: ViewMessage): string {
  const text = m.text || "";
  let r = rendered.get(m);
  if (!r || r.text !== text) {
    r = { text, html: renderMarkdown(text) };
    rendered.set(m, r);
  }
  return r.html;
}

// a message's time, with the date only when it is not today
function shortTime(iso: string): string {
  const d = new Date(iso);
  const now = new Date();
  const hm = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
  if (d.toDateString() === now.toDateString()) return hm;
  const date =
    d.getFullYear() === now.getFullYear()
      ? `${d.getMonth() + 1}/${d.getDate()}`
      : `${d.getFullYear()}/${d.getMonth() + 1}/${d.getDate()}`;
  return `${date} ${hm}`;
}

function fullTime(iso: string): string {
  return new Date(iso).toLocaleString([], { hour12: false });
}

// A message shown with the assistant steps that follow it without text, so a
// chain of tool calls takes one row of tags instead of a row each.
interface Block {
  head: ViewMessage;
  rest: ViewMessage[];
}

function blocksOf(messages: ViewMessage[]): Block[] {
  const blocks: Block[] = [];
  for (const m of messages) {
    const prev = blocks.at(-1);
    if (m.role === "assistant" && !m.text && prev?.head.role === "assistant") prev.rest.push(m);
    else blocks.push({ head: m, rest: [] });
  }
  return blocks;
}

// devices whose main input is a touch screen
const TOUCH = matchMedia("(hover: none) and (pointer: coarse)");

@customElement("loam-chat")
export class LoamChat extends LitElement {
  static override styles = [
    baseStyles,
    btnStyles,
    drawerBtnStyles,
    css`
      :host {
        flex: 1;
        display: flex;
        flex-direction: column;
        min-height: 0;
      }
      #conv-header {
        padding: 10px 16px;
        border-bottom: 1px solid var(--border);
        color: var(--muted);
        font-size: 12px;
        display: flex;
        gap: 10px;
        align-items: center;
      }
      .dot {
        width: 8px;
        height: 8px;
        border-radius: 50%;
        background: var(--muted);
      }
      .dot.live {
        background: #3fb950;
      }
      .dot {
        flex: none;
      }
      .session-id {
        min-width: 0;
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
      }
      #conv-header .spacer {
        flex: 1;
      }
      .bubbles-btn {
        flex: none;
        height: 24px;
        background: none;
        border: 1px solid var(--border);
        color: var(--muted);
        border-radius: 6px;
        padding: 0 8px;
        cursor: pointer;
        font: inherit;
        white-space: nowrap;
      }
      .bubbles-btn.on {
        color: var(--accent);
        border-color: var(--accent);
      }
      #messages {
        flex: 1;
        overflow-y: auto;
        padding: 16px 20px;
        display: flex;
        flex-direction: column;
        gap: 6px;
      }
      .load-older {
        align-self: center;
        background: none;
        border: 1px solid var(--border);
        color: var(--muted);
        border-radius: 999px;
        padding: 4px 14px;
        cursor: pointer;
        font-size: 12px;
      }
      .load-older:hover {
        color: var(--text);
        border-color: var(--muted);
      }
      .msg {
        max-width: 85%;
        display: flex;
        flex-direction: column;
        gap: 6px;
      }
      .msg.user {
        align-self: flex-end;
        align-items: flex-end;
      }
      .msg.assistant {
        align-self: flex-start;
        align-items: flex-start;
      }
      .bubble {
        padding: 8px 12px;
        border-radius: 10px;
        max-width: 100%;
        word-break: break-word;
        overflow-wrap: anywhere;
      }
      .msg-time {
        color: var(--muted);
        font-size: 11px;
        margin-top: -2px;
      }
      .msg.user .bubble {
        background: var(--user);
      }
      .msg.assistant .bubble {
        background: var(--bg3);
      }
      .bubble > :first-child {
        margin-top: 0;
      }
      .bubble > :last-child {
        margin-bottom: 0;
      }
      .bubble p,
      .bubble ul,
      .bubble ol,
      .bubble pre,
      .bubble blockquote,
      .bubble table {
        margin: 0.5em 0;
      }
      .bubble ul,
      .bubble ol {
        padding-left: 1.5em;
      }
      .bubble h1,
      .bubble h2,
      .bubble h3,
      .bubble h4 {
        margin: 0.6em 0 0.3em;
        line-height: 1.3;
      }
      .bubble h1 {
        font-size: 1.3em;
      }
      .bubble h2 {
        font-size: 1.15em;
      }
      .bubble h3,
      .bubble h4 {
        font-size: 1.05em;
      }
      .bubble code {
        background: rgba(0, 0, 0, 0.3);
        padding: 1px 4px;
        border-radius: 4px;
        font-family: ${monoFont};
        font-size: 0.9em;
      }
      .bubble pre {
        background: rgba(0, 0, 0, 0.3);
        padding: 8px 10px;
        border-radius: 6px;
        overflow-x: auto;
      }
      .bubble pre code {
        background: none;
        padding: 0;
      }
      .bubble blockquote {
        border-left: 3px solid var(--border);
        padding-left: 10px;
        opacity: 0.85;
      }
      .bubble a {
        color: var(--accent);
      }
      /* a wide table scrolls inside the bubble */
      .bubble table {
        display: block;
        max-width: 100%;
        overflow-x: auto;
        border-collapse: collapse;
      }
      .bubble th,
      .bubble td {
        border: 1px solid var(--border);
        padding: 3px 8px;
        word-break: normal;
        overflow-wrap: normal;
      }
      .bubble hr {
        border: none;
        border-top: 1px solid var(--border);
      }
      .tools {
        display: flex;
        flex-wrap: wrap;
        gap: 6px;
      }
      .tool-tag {
        display: inline-flex;
        align-items: center;
        gap: 6px;
        background: var(--bg3);
        border: 1px solid var(--border);
        border-radius: 999px;
        padding: 3px 10px;
        font-size: 12px;
        cursor: pointer;
        user-select: none;
      }
      .tool-tag:hover {
        border-color: var(--muted);
      }
      .tool-tag.error {
        border-color: var(--error);
        color: var(--error);
      }
      .tool-tag.selected {
        border-color: var(--accent);
        background: var(--user);
      }
      .typing {
        display: flex;
        justify-content: center;
        align-items: center;
        height: 24px;
      }
      .dots {
        display: inline-flex;
        gap: 3px;
      }
      .dots i {
        width: 5px;
        height: 5px;
        border-radius: 50%;
        background: var(--muted);
        animation: typing 1.2s infinite;
      }
      .dots i:nth-child(2) {
        animation-delay: 0.2s;
      }
      .dots i:nth-child(3) {
        animation-delay: 0.4s;
      }
      @keyframes typing {
        0%,
        60%,
        100% {
          opacity: 0.25;
        }
        30% {
          opacity: 1;
        }
      }
      .sel-chip {
        display: flex;
        align-items: center;
        gap: 6px;
        margin: 0 12px;
        padding: 3px 8px;
        align-self: flex-start;
        max-width: calc(100% - 24px);
        border: 1px solid var(--accent);
        border-radius: 999px;
        font-size: 12px;
        background: var(--user);
      }
      .sel-text {
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
        font-family: ${monoFont};
      }
      .sel-chip button {
        background: none;
        border: none;
        color: var(--muted);
        cursor: pointer;
        padding: 0;
      }
      .sel-chip button:hover {
        color: var(--text);
      }
      #composer {
        border-top: 1px solid var(--border);
        padding: 12px 16px;
        display: flex;
        gap: 10px;
        align-items: flex-end;
        background: var(--bg2);
      }
      #composer textarea {
        flex: 1;
        resize: none;
        max-height: 160px;
        background: var(--bg);
        color: var(--text);
        border: 1px solid var(--border);
        border-radius: 10px;
        padding: 10px 12px;
        font: inherit;
      }
      #composer textarea:focus {
        outline: none;
        border-color: var(--accent);
      }
      #composer .btn {
        margin-top: 0;
      }
      /* narrow screens: iOS zooms the page on focusing smaller text */
      @media (max-width: 700px) {
        #messages {
          padding: 12px;
        }
        .msg {
          max-width: 92%;
        }
        #composer {
          padding: 10px 12px;
        }
        #composer textarea {
          font-size: 16px;
        }
      }
      #composer .btn.stop {
        background: var(--error);
      }
      .msg.pending {
        opacity: 0.5;
      }
      .msg.pending .bubble {
        white-space: pre-wrap;
      }
    `,
  ];

  @query("#messages")
  accessor list!: HTMLElement;

  @query("#composer textarea")
  accessor inputEl!: HTMLTextAreaElement;

  @state()
  accessor input = "";

  @state()
  accessor sending = false;

  @state()
  accessor answering = false;

  // a cancel request was sent for the running turn
  @state()
  accessor cancelling = false;

  // messages inserted into the running turn that it has not taken in yet
  @state()
  accessor pending: string[] = [];

  // the history and the turn are changed in place; whoever changes them calls
  // #changed
  #messages: ViewMessage[] = [];
  // the in-progress turn; its messages are not part of the history until the
  // turn is done
  #turn: Turn | null = null;
  #hasMore = false;
  #oldestPage: string | null = null;
  #loadingOlder = false;
  #stick = true;
  // set when a session is opened: its first history must end up scrolled to
  // the bottom no matter what scroll events fired meanwhile
  #scrollOnHistory = false;
  #scrollSettleTimer: number | undefined;
  #programmaticTop: number | null = null; // scrollTop we last set, to tell our scrolls from the user's
  // older pages load only once the opening scroll to the bottom has settled,
  // and a load result is dropped when the history was replaced meanwhile
  #historyReady = false;
  #historyGen = 0;

  #navKey = "";
  #unsubscribeNav: (() => void) | null = null;
  #listener: { name: string; fn: (p: SessionEvent) => void } | null = null;
  #observers: (MutationObserver | ResizeObserver)[] = [];

  constructor() {
    super();
    new StoreController(this, [agentNames, attach, conn, tools, thinking, sessionFiles]);
  }

  override connectedCallback() {
    super.connectedCallback();
    this.#unsubscribeNav = nav.subscribe(() => {
      if (nav.key !== this.#navKey) this.#onNavigate();
    });
    this.#onNavigate();
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    this.#unsubscribeNav?.();
    this.#listenSession(null, null);
    for (const o of this.#observers) o.disconnect();
    this.#observers = [];
    tools.close();
    tools.setItems([], []);
    thinking.close();
    thinking.setItems([], []);
    details.setItems([]);
  }

  // history messages followed by the in-progress turn's
  get #steps(): ViewMessage[] {
    return this.#turn ? this.#messages.concat(this.#turn.messages) : this.#messages;
  }

  // re-render after the history or the turn changed, and show their tools
  // and thinking
  #changed() {
    this.requestUpdate();
    tools.setItems(
      this.#steps.flatMap((m) => m.tool_calls || []),
      this.#turn ? this.#turn.messages.flatMap((m) => (m.tool_calls || []).map((t) => t.id)) : [],
    );
    thinking.setItems(
      this.#steps.filter((m) => m.thinking),
      this.#turn ? this.#turn.messages : [],
    );
    details.setItems(
      this.#steps.flatMap((m): Detail[] => [
        ...(m.thinking ? [{ kind: "thinking", message: m } as const] : []),
        ...(m.tool_calls || []).map((t) => ({ kind: "tool", id: t.id }) as const),
      ]),
    );
  }

  // runs fn once the pending render is on screen
  #afterRender(fn: () => void) {
    this.updateComplete.then(fn);
  }

  // the selection changed: open the session
  #onNavigate() {
    this.#navKey = nav.key;
    tools.close();
    thinking.close();
    this.sending = false;
    this.answering = false;
    this.#turn = null;
    this.#messages = [];
    this.input = "";
    this.pending = [];
    this.#hasMore = false;
    this.#oldestPage = null;
    this.#changed();
    // subscribing makes the server send the session's history and turn (a
    // session switch behaves like a reconnect)
    this.#listenSession(nav.agent, nav.session);
    this.#historyReady = false;
    this.#historyGen++;
    this.#scrollOnHistory = true;
    this.#stick = true;
    this.#afterRender(() => this.#scrollToBottom(true));
  }

  override firstUpdated() {
    this.#followBottom();
  }

  override willUpdate(changed: PropertyValues<this>) {
    if (changed.has("sending") && !this.sending) this.cancelling = false;
  }

  override updated(changed: PropertyValues<this>) {
    if (changed.has("input")) this.#resizeInput();
  }

  #resizeInput() {
    const el = this.inputEl;
    const list = this.list;
    if (!el || !list) return;
    // growing the composer shrinks the message list; keep a pinned view pinned
    const pinned = list.scrollHeight - list.scrollTop - list.clientHeight < 80;
    el.style.height = "auto";
    el.style.height = el.scrollHeight + 2 + "px";
    if (pinned) list.scrollTop = list.scrollHeight;
  }

  // auto is set when scrolling to the top triggered the load; a view that was
  // pinned to the bottom then stays there instead of keeping its place
  async #loadOlder(auto: boolean) {
    if (!this.#oldestPage || this.#loadingOlder || !nav.agent || !nav.session) return;
    this.#loadingOlder = true;
    const el = this.list;
    const prevHeight = el.scrollHeight;
    const prevTop = el.scrollTop;
    const wasPinned = this.#stick;
    const key = nav.key;
    const gen = this.#historyGen;
    try {
      const data = await api.history(nav.agent, nav.session, this.#oldestPage);
      // the history was replaced (another session, a reload) meanwhile
      if (this.#historyGen !== gen || nav.key !== key) return;
      this.#messages = data.pages.flatMap((p) => p.messages).concat(this.#messages);
      this.#hasMore = data.has_more;
      this.#oldestPage = data.pages.length ? data.pages[0].id : null;
      this.#changed();
      this.#afterRender(() => {
        if (auto && wasPinned) this.#scrollToBottom(true);
        else el.scrollTop = el.scrollHeight - prevHeight + prevTop;
      });
    } catch {
      // the button stays for another try
    } finally {
      this.#loadingOlder = false;
    }
  }

  #onScroll() {
    const el = this.list;
    // stick to the bottom unless the user scrolled up to read history; a
    // scroll we made ourselves says nothing about the user: content that grew
    // since may make the gap look big and wrongly stop following
    const ours = el.scrollTop === this.#programmaticTop;
    this.#programmaticTop = null;
    if (ours) return;
    this.#stick = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
    if (this.#historyReady && el.scrollTop < 60 && this.#hasMore && !this.#loadingOlder) {
      this.#loadOlder(true);
    }
  }

  // scroll to the bottom now and once more shortly after: the content can
  // still grow once rendering and layout settle
  #scrollToBottom(force: boolean) {
    const el = this.list;
    if (!el || !(force || this.#stick)) return;
    el.scrollTop = el.scrollHeight;
    this.#programmaticTop = el.scrollTop;
    clearTimeout(this.#scrollSettleTimer);
    this.#scrollSettleTimer = setTimeout(() => {
      if (!(force || this.#stick)) return;
      el.scrollTop = el.scrollHeight;
      this.#programmaticTop = el.scrollTop;
    }, 50);
  }

  // keep a view that is at the bottom there as content changes (streamed
  // text, rendered markdown), before the browser paints the change
  #followBottom() {
    const follow = () => {
      if (this.#stick) this.#scrollToBottom(false);
    };
    const mo = new MutationObserver(follow);
    mo.observe(this.list, { childList: true, subtree: true, characterData: true });
    // the area also changes size, e.g. when a side panel opens or resizes
    const ro = new ResizeObserver(follow);
    ro.observe(this.list);
    this.#observers = [mo, ro];
  }

  async #send() {
    const typed = this.input.trim();
    if (!typed || this.sending || !nav.agent || !nav.session) return;
    const prefix = attach.prefixFor(nav.agent);
    this.input = "";
    this.sending = true;
    this.answering = true;
    this.#turn = null;
    this.#changed();
    // the user message shows up with the turn the server starts for it
    try {
      await api.sendMessage(nav.agent, nav.session, prefix + typed);
      if (prefix) attach.clear();
    } catch {
      this.sending = false;
      this.answering = false;
      this.input = typed;
    }
  }

  // sends the typed text into the running turn, after the current step's
  // tool results; a turn that just ended gets it as a new message instead
  async #insert() {
    const typed = this.input.trim();
    if (!typed || !nav.agent || !nav.session) return;
    if (!this.sending) return this.#send();
    const prefix = attach.prefixFor(nav.agent);
    const text = prefix + typed;
    this.input = "";
    try {
      await api.insertInput(nav.agent, nav.session, text);
      this.pending = [...this.pending, text];
      if (prefix) attach.clear();
    } catch (e) {
      this.input = typed;
      if (e instanceof ApiError && e.status === 409 && !this.sending) this.#send();
    }
  }

  // interrupts the running turn; it then ends like any other, with what it
  // has done so far
  async #cancel() {
    if (!nav.agent || !nav.session || this.cancelling) return;
    this.cancelling = true;
    try {
      await api.cancelTurn(nav.agent, nav.session);
    } catch {
      // the turn has not started or already ended
      this.cancelling = false;
    }
  }

  // switches which session's events this connection receives; with no
  // session it stops listening to any
  #listenSession(agent: string | null, id: string | null) {
    if (this.#listener) stream.removeEventListener(this.#listener.name, this.#listener.fn);
    this.#listener = null;
    if (!agent || !id) return;
    // all of the session's events come as one event, told apart by type
    this.#listener = { name: `session:${agent}/${id}`, fn: (p) => this.#onSessionEvent(p) };
    stream.addEventListener(this.#listener.name, this.#listener.fn);
  }

  #onSessionEvent(p: SessionEvent) {
    switch (p.type) {
      // sent on every subscription (session switch, reconnect), after the
      // turn event: the recent history, without the running turn
      case "history": {
        this.#messages = p.pages.flatMap((pg) => pg.messages);
        this.#hasMore = p.has_more;
        this.#oldestPage = p.pages.length ? p.pages[0].id : null;
        const force = this.#scrollOnHistory;
        this.#scrollOnHistory = false;
        this.#historyGen++;
        if (force) this.#stick = true;
        this.#changed();
        this.#afterRender(() => this.#scrollToBottom(force));
        // let the scroll to the bottom settle before older pages may load
        if (force) {
          const gen = this.#historyGen;
          setTimeout(() => {
            if (gen === this.#historyGen) this.#historyReady = true;
          }, 150);
        } else {
          this.#historyReady = true;
        }
        break;
      }
      // the whole in-progress turn, or null when none is running
      case "turn":
        // inserted messages not taken in by the last turn start the next one,
        // or were dropped with an interrupted turn
        this.pending = [];
        if (p.turn == null) {
          this.#turn = null;
          this.sending = false;
          this.answering = false;
          this.#changed();
          break;
        }
        for (const m of p.turn.messages) m.tool_calls = m.tool_calls || [];
        this.#turn = p.turn;
        this.sending = true;
        this.answering = !p.turn.answered;
        this.#stick = true;
        this.#changed();
        this.#afterRender(() => this.#scrollToBottom(true));
        break;
      // streamed text or thinking of an assistant message, or a user message
      case "delta": {
        const m = this.#turnMessage(p.turn, p.index, p.role, p.time);
        if (!m) break;
        if (p.thinking) m.thinking = (m.thinking || "") + p.thinking;
        if (p.text) m.text = (m.text || "") + p.text;
        if (p.role === "user" && p.text) {
          const i = this.pending.indexOf(p.text);
          if (i >= 0) this.pending = this.pending.filter((_, j) => j !== i);
        }
        this.#changed();
        this.#afterRender(() => this.#scrollToBottom(false));
        break;
      }
      case "tool-call": {
        const m = this.#turnMessage(p.turn, p.index, "assistant", p.time);
        if (!m) break;
        m.tool_calls!.push({ ...p.tool });
        this.#changed();
        this.#afterRender(() => this.#scrollToBottom(false));
        break;
      }
      case "tool-result": {
        const m = this.#turnMessage(p.turn, p.index, "assistant");
        const t = m?.tool_calls!.find((t) => t.id === p.id);
        if (t) {
          t.output = p.output;
          t.is_error = p.is_error;
        }
        this.#changed();
        this.#afterRender(() => this.#scrollToBottom(false));
        break;
      }
      // the model has finished responding; stop the typing indicator
      case "answer":
        if (this.#turn && this.#turn.id === p.turn) {
          this.#turn.answered = true;
          this.answering = false;
        }
        break;
      // the recorded messages of the turn replace its provisional view in one
      // step, so nothing flickers
      case "turn-done":
        if (!this.#turn || this.#turn.id !== p.turn) break;
        this.#turn.messages.forEach((m, i) => p.messages[i] && thinking.replace(m, p.messages[i]));
        this.#messages.push(...p.messages);
        this.#turn = null;
        this.sending = false;
        this.answering = false;
        if (this.cancelling) this.pending = [];
        this.#changed();
        this.#afterRender(() => this.#scrollToBottom(false));
        break;
    }
  }

  // the in-progress turn's message at index, created when it is the next
  // one; null when the event belongs to another turn
  #turnMessage(turn: string, index: number, role: string, time?: string): ViewMessage | null {
    if (!this.#turn || this.#turn.id !== turn) return null;
    const ms = this.#turn.messages;
    if (index === ms.length) ms.push({ role: role || "assistant", text: "", tool_calls: [], time });
    return ms[index] || null;
  }

  #onKeydown(e: KeyboardEvent) {
    // on touch screens Enter is a line break; the buttons send
    if (TOUCH.matches) return;
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      if (this.sending) this.#insert();
      else this.#send();
    }
  }

  #thinkingTag(m: ViewMessage) {
    return html`<span
      class="tool-tag thinking ${thinking.selected === m ? "selected" : ""}"
      title="思考內容"
      @click=${() => thinking.select(m)}
      >💭</span
    >`;
  }

  #toolTag(t: ViewTool) {
    return html`
      <span
        class="tool-tag ${t.is_error ? "error" : ""} ${tools.selectedId === t.id ? "selected" : ""}"
        @click=${() => tools.select(t.id)}
      >
        <span>${t.emoji || "🔧"}</span>
        <span>${t.name}</span>
      </span>
    `;
  }

  // a message with the steps folded into it; showTime is false inside a run
  // of same-role blocks, so the run shows its time only once
  #block(b: Block, showTime: boolean) {
    const m = b.head;
    const last = b.rest.at(-1) ?? m;
    // a message's thinking comes before its text, and sits with the tags when
    // it has none
    const tags = [
      ...(m.thinking && !m.text ? [this.#thinkingTag(m)] : []),
      ...(m.tool_calls || []).map((t) => this.#toolTag(t)),
      ...b.rest.flatMap((s) => [
        ...(s.thinking ? [this.#thinkingTag(s)] : []),
        ...(s.tool_calls || []).map((t) => this.#toolTag(t)),
      ]),
    ];
    return html`
      <div class="msg ${m.role}">
        ${m.thinking && m.text ? this.#thinkingTag(m) : nothing}
        <div class="bubble" ?hidden=${!m.text}>${unsafeHTML(markdownOf(m))}</div>
        <div class="tools" ?hidden=${!tags.length}>${tags}</div>
        ${showTime && last.time
          ? html`<time class="msg-time" title=${fullTime(last.time)}>${shortTime(last.time)}</time>`
          : nothing}
      </div>
    `;
  }

  // shows or hides the minimized files' bubbles
  #bubblesBtn() {
    const count = sessionFiles.minimized.length;
    if (!count) return nothing;
    return html`
      <button
        class="bubbles-btn ${sessionFiles.shown ? "on" : ""}"
        title=${sessionFiles.shown ? "隱藏縮小的檔案" : "顯示縮小的檔案"}
        @click=${() => sessionFiles.toggleShown()}
      >
        📄 ${count}
      </button>
    `;
  }

  override render() {
    return html`
      <div id="conv-header">
        <button class="drawer-btn" title="Agent 列表" @click=${() => drawer.set(true)}>☰</button>
        <span class="dot ${conn.live ? "live" : ""}"></span>
        <span>${agentNames.of(nav.agent)}</span>
        <span>/</span>
        <span class="session-id">${nav.session}</span>
        <span class="spacer"></span>
        ${this.#bubblesBtn()}
      </div>
      <div id="messages" @scroll=${this.#onScroll}>
        <button class="load-older" ?hidden=${!this.#hasMore} @click=${() => this.#loadOlder(false)}>
          載入更早的訊息
        </button>
        ${blocksOf(this.#steps).map((b, i, all) => this.#block(b, all[i + 1]?.head.role !== b.head.role))}
        ${this.pending.map((text) => html`<div class="msg user pending" title="等待插入"><div class="bubble">${text}</div></div>`)}
      </div>
      <div class="typing">
        <span class="dots" ?hidden=${!this.answering}><i></i><i></i><i></i></span>
      </div>
      <div class="sel-chip" ?hidden=${!attach.label}>
        <span>📄</span>
        <span class="sel-text" title=${attach.label}>${attach.label}</span>
        <button title="取消選取" @click=${() => attach.clear()}>✕</button>
      </div>
      <div id="composer">
        <textarea
          rows="1"
          placeholder=${TOUCH.matches
            ? "輸入訊息"
            : this.sending
              ? "輸入訊息，Enter 插入進行中的回合（Shift+Enter 換行）"
              : "輸入訊息，Enter 發送（Shift+Enter 換行）"}
          .value=${live(this.input)}
          @input=${(e: Event) => (this.input = (e.target as HTMLTextAreaElement).value)}
          @keydown=${this.#onKeydown}
        ></textarea>
        ${this.sending
          ? html`
              <button class="btn insert" title="插入" @click=${() => this.#insert()}>⤵</button>
              <button class="btn stop" title="中斷" ?disabled=${this.cancelling} @click=${() => this.#cancel()}>■</button>
            `
          : html`<button class="btn send" title="發送" @click=${() => this.#send()}>➤</button>`}
      </div>
    `;
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-chat": LoamChat;
  }
}
