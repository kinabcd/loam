// State shared between regions of the page. Each store has one owner that
// writes it; the others only read it or call its methods. Components re-render
// on a store's changes through StoreController.
import type { ReactiveController, ReactiveControllerHost } from "lit";
import { api, type ViewTool } from "./api.ts";

export class Store extends EventTarget {
  protected changed() {
    this.dispatchEvent(new Event("change"));
  }

  // calls fn on every change until the returned function is called
  subscribe(fn: () => void): () => void {
    this.addEventListener("change", fn);
    return () => this.removeEventListener("change", fn);
  }
}

// Requests an update of its host whenever one of the stores changes.
export class StoreController implements ReactiveController {
  #unsubscribe: (() => void)[] = [];

  constructor(
    private host: ReactiveControllerHost,
    private stores: Store[],
  ) {
    host.addController(this);
  }

  hostConnected() {
    this.#unsubscribe = this.stores.map((s) => s.subscribe(() => this.host.requestUpdate()));
  }

  hostDisconnected() {
    for (const fn of this.#unsubscribe) fn();
    this.#unsubscribe = [];
  }
}

// whether the SSE connection is up
class ConnStore extends Store {
  live = false;

  setLive(live: boolean) {
    this.live = live;
    this.changed();
  }
}

// the agent and session the user is looking at
class NavStore extends Store {
  agent: string | null = null;
  session: string | null = null;

  // changes whenever the selection does
  get key(): string {
    return this.agent + "/" + this.session;
  }

  selectAgent(name: string) {
    this.agent = name;
    this.session = null;
    this.changed();
  }

  selectSession(agent: string, id: string) {
    this.agent = agent;
    this.session = id;
    this.changed();
  }

  clearSession() {
    this.session = null;
    this.changed();
  }

  async newSession(agent: string) {
    const { id } = await api.createSession(agent);
    this.selectSession(agent, id);
  }
}

// the agent whose workspace the sidebar is browsing, or null
class BrowseStore extends Store {
  agent: string | null = null;

  set(agent: string | null) {
    this.agent = agent;
    this.changed();
  }
}

// the file the editor has open, or nulls
class OpenFileStore extends Store {
  agent: string | null = null;
  path: string | null = null;

  set(agent: string | null, path: string | null) {
    this.agent = agent;
    this.path = path;
    this.changed();
  }
}

// 100,101,102,105 -> "100-102,105"
function compactLines(lines: number[]): string {
  const out: string[] = [];
  for (let i = 0; i < lines.length; i++) {
    let j = i;
    while (j + 1 < lines.length && lines[j + 1] === lines[j] + 1) j++;
    out.push(j > i ? lines[i] + "-" + lines[j] : String(lines[i]));
    i = j;
  }
  return out.join(",");
}

// file lines picked in the editor to go with the next message
class AttachStore extends Store {
  agent: string | null = null;
  abs: string | null = null;
  lines: number[] = [];

  set(agent: string | null, abs: string | null, lines: number[]) {
    this.agent = agent;
    this.abs = abs;
    this.lines = lines;
    this.changed();
  }

  clear() {
    this.set(null, null, []);
  }

  // "file:100-102,105", or "" when nothing is picked
  get label(): string {
    if (!this.abs || !this.lines.length) return "";
    return this.abs.split("/").pop() + ":" + compactLines(this.lines);
  }

  // the line that goes ahead of a message to this agent, or ""; the lines
  // are only meaningful to the agent whose workspace has the file
  prefixFor(agent: string | null): string {
    if (!this.abs || !this.lines.length || this.agent !== agent) return "";
    return `[selected: ${JSON.stringify(this.abs)} line:${this.lines.join(",")}]\n`;
  }
}

export type PanelKind = "tool" | "editor";

export const PANEL_MIN_WIDTH = 280;
const PANEL_DEFAULT_WIDTH = 440;
const SIDEBAR_WIDTH = 300;
const MIN_MESSAGES_WIDTH = 320;

function storedWidth(): number {
  try {
    const n = parseInt(localStorage.getItem("toolPanelWidth") ?? "", 10);
    if (n >= PANEL_MIN_WIDTH) return n;
  } catch {}
  return PANEL_DEFAULT_WIDTH;
}

// The right-hand side of the page holds one panel at a time (tool details or
// the text editor) and they share a width the user can drag.
class PanelStore extends Store {
  kind: PanelKind | null = null;
  width = storedWidth();
  #guards = new Map<PanelKind, () => boolean>();

  // a panel that wants the space; the open one can refuse by its guard
  request(kind: PanelKind): boolean {
    if (this.kind && this.kind !== kind) {
      const guard = this.#guards.get(this.kind);
      if (guard && !guard()) return false;
    }
    this.kind = kind;
    this.changed();
    return true;
  }

  release(kind: PanelKind) {
    if (this.kind !== kind) return;
    this.kind = null;
    this.changed();
  }

  // registers a function that says whether the panel may be closed to make
  // room for another
  guard(kind: PanelKind, fn: () => boolean) {
    this.#guards.set(kind, fn);
  }

  // sets the width for a pointer at clientX, keeping the sidebar and a usable
  // message area visible
  resizeTo(clientX: number) {
    const max = window.innerWidth - SIDEBAR_WIDTH - MIN_MESSAGES_WIDTH;
    this.width = Math.round(
      Math.min(Math.max(window.innerWidth - clientX, PANEL_MIN_WIDTH), Math.max(max, PANEL_MIN_WIDTH)),
    );
    this.changed();
  }

  saveWidth() {
    try {
      localStorage.setItem("toolPanelWidth", String(this.width));
    } catch {}
  }
}

// how much tool output is shown before offering the rest
const OUTPUT_LIMIT = 100000;

export type ToolState = "error" | "done" | "running";

export interface ToolInfo {
  tool: ViewTool;
  index: number;
  count: number;
  state: ToolState;
  status: string;
  output: string;
  truncated: boolean;
}

const STATUS: Record<ToolState, string> = { error: "失敗", done: "完成", running: "執行中…" };

// The tool details panel. The conversation publishes its tools here; this
// store decides which one is shown and how.
class ToolsStore extends Store {
  items: ViewTool[] = []; // every tool of the conversation, in order
  liveIds: string[] = []; // ids of the tools in the running turn
  // the selected tool is found again by id because a finished turn replaces
  // its tool objects with the recorded ones
  selectedId: string | null = null;
  showAll = false;

  constructor() {
    super();
    // the panel closes when another panel takes the space
    panel.subscribe(() => {
      if (panel.kind !== "tool" && this.selectedId != null) {
        this.selectedId = null;
        this.showAll = false;
        this.changed();
      }
    });
  }

  // called by the conversation whenever its tools change
  setItems(items: ViewTool[], liveIds: string[]) {
    this.items = items;
    this.liveIds = liveIds;
    this.changed();
  }

  // the selected tool with how to present it, or null when none is shown
  get info(): ToolInfo | null {
    if (this.selectedId == null) return null;
    const index = this.items.findIndex((t) => t.id === this.selectedId);
    if (index < 0) return null;
    const tool = this.items[index];
    const live = this.liveIds.includes(tool.id);
    const state: ToolState = tool.is_error ? "error" : tool.output ? "done" : live ? "running" : "done";
    const output = tool.output || "";
    const truncated = !this.showAll && output.length > OUTPUT_LIMIT;
    return {
      tool,
      index,
      count: this.items.length,
      state,
      status: STATUS[state],
      output: truncated ? output.slice(0, OUTPUT_LIMIT) : output,
      truncated,
    };
  }

  // selecting the shown tool again closes the panel
  select(id: string) {
    if (this.selectedId === id) {
      this.close();
      return;
    }
    if (!panel.request("tool")) return;
    this.showAll = false;
    this.selectedId = id;
    this.changed();
  }

  close() {
    this.selectedId = null;
    this.showAll = false;
    this.changed();
    panel.release("tool");
  }

  // move the selection to the previous (-1) or next (1) tool
  step(delta: number) {
    const info = this.info;
    const next = info && this.items[info.index + delta];
    if (!next) return;
    this.showAll = false;
    this.selectedId = next.id;
    this.changed();
  }

  showAllOutput() {
    this.showAll = true;
    this.changed();
  }
}

export const conn = new ConnStore();
export const nav = new NavStore();
export const browse = new BrowseStore();
export const openFile = new OpenFileStore();
export const attach = new AttachStore();
export const panel = new PanelStore();
export const tools = new ToolsStore();

// Requests one region of the page makes of another, so regions do not have
// to know each other.
interface BusEvents {
  "file:open": { agent: string; path: string };
}

const bus = new EventTarget();

export function emit<K extends keyof BusEvents>(name: K, detail: BusEvents[K]) {
  bus.dispatchEvent(new CustomEvent(name, { detail }));
}

// calls fn on every name event until the returned function is called
export function on<K extends keyof BusEvents>(name: K, fn: (detail: BusEvents[K]) => void): () => void {
  const listener = (e: Event) => fn((e as CustomEvent<BusEvents[K]>).detail);
  bus.addEventListener(name, listener);
  return () => bus.removeEventListener(name, listener);
}
