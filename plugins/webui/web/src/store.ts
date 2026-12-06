// State shared between regions of the page. Each store has one owner that
// writes it; the others only read it or call its methods. Components re-render
// on a store's changes through StoreController.
import type { ReactiveController, ReactiveControllerHost } from "lit";
import { api, type ViewMessage, type ViewTool } from "./api.ts";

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

export type SettingsPage = "agents" | "providers";

// what the main area shows: a settings page, or the agent and session the
// user is looking at
class NavStore extends Store {
  agent: string | null = null;
  session: string | null = null;
  page: SettingsPage | null = null;
  // the provider being edited on the providers page, or null for the list
  provider: string | null = null;

  // changes whenever the selection does
  get key(): string {
    return this.agent + "/" + this.session;
  }

  selectAgent(name: string) {
    this.agent = name;
    this.session = null;
    this.page = null;
    this.changed();
    drawer.set(false);
  }

  selectSession(agent: string, id: string) {
    this.agent = agent;
    this.session = id;
    this.page = null;
    this.changed();
    drawer.set(false);
  }

  // goes back to an earlier selection
  restore(agent: string | null, session: string | null) {
    this.agent = agent;
    this.session = session;
    this.page = null;
    this.changed();
  }

  // leaves the selection for a settings page
  openPage(page: SettingsPage) {
    this.agent = null;
    this.session = null;
    this.page = page;
    this.provider = null;
    this.changed();
    drawer.set(false);
  }

  openProvider(name: string) {
    this.openPage("providers");
    this.provider = name;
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

// the agents' names by id; agents are referred to by id everywhere else
class AgentNamesStore extends Store {
  #names = new Map<string, string>();

  set(agents: { id: string; name: string }[]) {
    this.#names = new Map(agents.map((a) => [a.id, a.name]));
    this.changed();
  }

  has(id: string): boolean {
    return this.#names.has(id);
  }

  // the name to show for an agent, its id while the name is not known
  of(id: string | null): string {
    return id ? (this.#names.get(id) ?? id) : "";
  }
}

// whether the sidebar covers the page on narrow screens, where it is a drawer
class DrawerStore extends Store {
  open = true;

  set(open: boolean) {
    this.open = open;
    this.changed();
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

export interface FileRef {
  agent: string;
  path: string;
}

// what a selection has in the editor and minimized (newest first)
interface SessionFiles {
  open: FileRef | null;
  minimized: FileRef[];
}

const SESSION_FILES_KEY = "sessionFiles";
const BUBBLES_KEY = "fileBubbles";
const MINIMIZED_MAX = 4;

function sameFile(a: FileRef, b: FileRef): boolean {
  return a.agent === b.agent && a.path === b.path;
}

function fileRef(v: any): FileRef | null {
  return typeof v?.agent === "string" && typeof v?.path === "string" ? { agent: v.agent, path: v.path } : null;
}

function storedSessionFiles(): Map<string, SessionFiles> {
  const out = new Map<string, SessionFiles>();
  try {
    const all = JSON.parse(localStorage.getItem(SESSION_FILES_KEY) || "{}");
    for (const [key, v] of Object.entries<any>(all)) {
      const minimized = (Array.isArray(v?.minimized) ? v.minimized : [])
        .map(fileRef)
        .filter((f: FileRef | null) => f !== null)
        .slice(0, MINIMIZED_MAX);
      out.set(key, { open: fileRef(v?.open), minimized });
    }
  } catch {}
  return out;
}

// The files of each selection (by nav key): the one its editor has open and
// the ones minimized into bubbles. The editor writes them.
class SessionFilesStore extends Store {
  #all = storedSessionFiles();
  // whether the bubbles are on show
  shown = storedBubbles();

  // the minimized files of the current selection
  get minimized(): FileRef[] {
    return this.#all.get(nav.key)?.minimized ?? [];
  }

  openOf(key: string): FileRef | null {
    return this.#all.get(key)?.open ?? null;
  }

  setOpen(key: string, file: FileRef | null) {
    this.#update(key, (f) => ({ ...f, open: file }));
  }

  minimize(key: string, file: FileRef) {
    this.#update(key, (f) => ({
      ...f,
      minimized: [file, ...f.minimized.filter((m) => !sameFile(m, file))].slice(0, MINIMIZED_MAX),
    }));
  }

  // takes file out of the minimized ones
  drop(key: string, file: FileRef) {
    this.#update(key, (f) => ({ ...f, minimized: f.minimized.filter((m) => !sameFile(m, file)) }));
  }

  toggleShown() {
    this.shown = !this.shown;
    try {
      localStorage.setItem(BUBBLES_KEY, this.shown ? "1" : "0");
    } catch {}
    this.changed();
  }

  // forgets the sessions that are gone
  // - sessionKeys: the nav keys of the sessions that exist
  prune(sessionKeys: Set<string>) {
    let pruned = false;
    for (const key of this.#all.keys()) {
      if (key.endsWith("/null") || sessionKeys.has(key)) continue;
      this.#all.delete(key);
      pruned = true;
    }
    if (pruned) this.#saved();
  }

  #update(key: string, fn: (f: SessionFiles) => SessionFiles) {
    const next = fn(this.#all.get(key) ?? { open: null, minimized: [] });
    if (next.open || next.minimized.length) this.#all.set(key, next);
    else this.#all.delete(key);
    this.#saved();
  }

  #saved() {
    try {
      localStorage.setItem(SESSION_FILES_KEY, JSON.stringify(Object.fromEntries(this.#all)));
    } catch {}
    this.changed();
  }
}

function storedBubbles(): boolean {
  try {
    return localStorage.getItem(BUBBLES_KEY) !== "0";
  } catch {
    return true;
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

// file lines, or a whole file, picked in the editor to go with the next
// message
class AttachStore extends Store {
  agent: string | null = null;
  abs: string | null = null;
  lines: number[] = [];
  whole = false;

  set(agent: string | null, abs: string | null, lines: number[]) {
    this.agent = agent;
    this.abs = abs;
    this.lines = lines;
    this.whole = false;
    this.changed();
  }

  setWhole(agent: string, abs: string) {
    this.agent = agent;
    this.abs = abs;
    this.lines = [];
    this.whole = true;
    this.changed();
  }

  clear() {
    this.set(null, null, []);
  }

  get #picked(): boolean {
    return !!this.abs && (this.whole || this.lines.length > 0);
  }

  // "file:100-102,105" or "file", or "" when nothing is picked
  get label(): string {
    if (!this.#picked) return "";
    const name = this.abs!.split("/").pop()!;
    return this.whole ? name : name + ":" + compactLines(this.lines);
  }

  // the line that goes ahead of a message to this agent, or ""; the file is
  // only meaningful to the agent whose workspace has it
  prefixFor(agent: string | null): string {
    if (!this.#picked || this.agent !== agent) return "";
    const lines = this.whole ? "" : ` line:${this.lines.join(",")}`;
    return `[selected: ${JSON.stringify(this.abs)}${lines}]\n`;
  }
}

export type PanelKind = "tool" | "thinking" | "editor";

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

// whether a message's details are still to be read, being read, or failed
export type DetailState = "loaded" | "loading" | "failed";

// Reads in the details the history left out of a message, when a panel
// shows them.
class DetailLoaderStore extends Store {
  #loading = new Set<ViewMessage>();
  #failed = new Set<ViewMessage>();

  stateOf(m: ViewMessage): DetailState {
    if (!m.detail) return "loaded";
    return this.#failed.has(m) ? "failed" : "loading";
  }

  // fills in m's thinking and its tools' input and output
  load(m: ViewMessage) {
    const ref = m.detail;
    const { agent, session } = nav;
    if (!ref || !agent || !session || this.#loading.has(m)) return;
    this.#loading.add(m);
    this.#failed.delete(m);
    api
      .message(agent, session, ref)
      .then((full) => {
        m.thinking = full.thinking;
        for (const t of m.tool_calls || []) {
          const f = full.tool_calls?.find((x) => x.id === t.id);
          if (f) {
            t.input = f.input;
            t.output = f.output;
          }
        }
        delete m.detail;
      })
      .catch(() => this.#failed.add(m))
      .finally(() => {
        this.#loading.delete(m);
        this.changed();
      });
    this.changed();
  }
}

export interface ToolInfo {
  tool: ViewTool;
  state: ToolState;
  status: string;
  output: string;
  truncated: boolean;
  detail: DetailState;
  retry: () => void;
}

const STATUS: Record<ToolState, string> = { error: "失敗", done: "完成", running: "執行中…" };

// The tool details panel. The conversation publishes its tools here; this
// store decides which one is shown and how.
class ToolsStore extends Store {
  items: ViewTool[] = []; // every tool of the conversation, in order
  #owners = new Map<string, ViewMessage>(); // tool id -> its message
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

  // called by the conversation whenever its messages change
  setItems(messages: ViewMessage[], liveIds: string[]) {
    this.#owners = new Map(messages.flatMap((m) => (m.tool_calls || []).map((t) => [t.id, m] as const)));
    this.items = messages.flatMap((m) => m.tool_calls || []);
    this.liveIds = liveIds;
    this.#loadSelected();
    this.changed();
  }

  // the history that replaced the messages may have left the shown tool's
  // details out again
  #loadSelected() {
    const owner = this.selectedId != null ? this.#owners.get(this.selectedId) : undefined;
    if (owner) loader.load(owner);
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
    const owner = this.#owners.get(tool.id);
    return {
      tool,
      state,
      status: STATUS[state],
      output: truncated ? output.slice(0, OUTPUT_LIMIT) : output,
      truncated,
      detail: owner ? loader.stateOf(owner) : "loaded",
      retry: () => owner && loader.load(owner),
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
    this.#loadSelected();
    this.changed();
  }

  close() {
    this.selectedId = null;
    this.showAll = false;
    this.changed();
    panel.release("tool");
  }

  showAllOutput() {
    this.showAll = true;
    this.changed();
  }
}

export interface ThinkingInfo {
  message: ViewMessage;
  running: boolean;
  detail: DetailState;
}

// The thinking panel. The conversation publishes its messages that carry
// thinking here; the selected one is kept by identity, so streamed thinking
// shows up as it arrives.
class ThinkingStore extends Store {
  items: ViewMessage[] = [];
  live: ViewMessage[] = []; // messages of the running turn
  selected: ViewMessage | null = null;

  constructor() {
    super();
    panel.subscribe(() => {
      if (panel.kind !== "thinking" && this.selected) {
        this.selected = null;
        this.changed();
      }
    });
  }

  // called by the conversation whenever its messages change; the panel
  // closes when the selected message is gone
  setItems(items: ViewMessage[], live: ViewMessage[]) {
    this.items = items;
    this.live = live;
    if (this.selected && !items.includes(this.selected)) {
      this.close();
      return;
    }
    this.changed();
  }

  get info(): ThinkingInfo | null {
    const m = this.selected;
    if (!m) return null;
    if (!this.items.includes(m)) return null;
    // still thinking until the message moves on to its answer or tools
    const running = this.live.includes(m) && !m.text && !m.tool_calls?.length;
    return { message: m, running, detail: loader.stateOf(m) };
  }

  // selecting the shown message again closes the panel
  select(m: ViewMessage) {
    if (this.selected === m) {
      this.close();
      return;
    }
    if (!panel.request("thinking")) return;
    this.selected = m;
    loader.load(m);
    this.changed();
  }

  // keeps the panel on a message replaced by its recorded copy
  replace(from: ViewMessage, to: ViewMessage) {
    if (this.selected === from && to.thinking) this.selected = to;
  }

  close() {
    if (!this.selected) return;
    this.selected = null;
    this.changed();
    panel.release("thinking");
  }

}

// One thing the side panel can show: a tool or a message's thinking.
export type Detail = { kind: "tool"; id: string } | { kind: "thinking"; message: ViewMessage };

// The tools and thinking of the conversation in order, so the panel's
// previous and next buttons move across both.
class DetailsStore extends Store {
  items: Detail[] = [];

  // called by the conversation whenever its messages change
  setItems(items: Detail[]) {
    this.items = items;
    this.changed();
  }

  // the detail delta places from the one shown (-1 previous, 1 next)
  neighbor(from: Detail, delta: number): Detail | null {
    const i = this.items.findIndex((d) =>
      d.kind === "tool" ? from.kind === "tool" && d.id === from.id : from.kind === "thinking" && d.message === from.message,
    );
    return (i >= 0 && this.items[i + delta]) || null;
  }

  // shows the detail delta places from the one shown
  step(from: Detail, delta: number) {
    const next = this.neighbor(from, delta);
    if (!next) return;
    if (next.kind === "tool") tools.select(next.id);
    else thinking.select(next.message);
  }
}

export const conn = new ConnStore();
export const nav = new NavStore();
export const agentNames = new AgentNamesStore();
export const drawer = new DrawerStore();
export const browse = new BrowseStore();
export const openFile = new OpenFileStore();
export const sessionFiles = new SessionFilesStore();
export const attach = new AttachStore();
export const panel = new PanelStore();
export const loader = new DetailLoaderStore();
export const tools = new ToolsStore();
export const thinking = new ThinkingStore();
export const details = new DetailsStore();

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
