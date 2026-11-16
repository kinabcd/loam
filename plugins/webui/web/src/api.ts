// The REST API's types and calls.

export interface SessionView {
  id: string;
  updated_at: string;
  summary: string;
  message_count: number;
  working: boolean;
}

export interface AgentView {
  name: string;
  sessions: SessionView[];
}

export interface ViewTool {
  id: string;
  name: string;
  emoji?: string;
  input?: string;
  output?: string;
  is_error: boolean;
}

export interface ViewMessage {
  role: string; // "user" or "assistant"
  text?: string;
  tool_calls?: ViewTool[];
}

export interface HistoryPage {
  id: string;
  created_at: string;
  messages: ViewMessage[];
}

export interface History {
  pages: HistoryPage[];
  has_more: boolean;
}

export interface ModelOption {
  selector: string;
  context_window?: number;
}

// The editable part of an agent's config; 0 and "" mean the default.
export interface AgentConfig {
  model: string;
  max_steps: number;
  workspace: string;
  loam_path: string;
}

export interface AgentInfo {
  name: string;
  model: string;
  context_window: number;
  max_steps: number;
  workspace: string;
  loam_path: string;
  config: AgentConfig;
  models: ModelOption[];
  default_context_window: number;
  default_max_steps: number;
}

export interface FileEntry {
  name: string;
  is_dir: boolean;
}

export interface FileContent {
  content: string;
  version: string;
  abs: string;
}

// A turn still running, with the messages it has produced so far.
export interface Turn {
  id: string;
  messages: ViewMessage[];
  answered: boolean;
}

// The events of one session, told apart by type.
export type SessionEvent =
  | ({ type: "history" } & History)
  | { type: "turn"; turn: Turn | null }
  | { type: "delta"; turn: string; index: number; role: string; text: string }
  | { type: "tool-call"; turn: string; index: number; tool: ViewTool }
  | { type: "tool-result"; turn: string; index: number; id: string; output: string; is_error: boolean }
  | { type: "answer"; turn: string }
  | { type: "turn-done"; turn: string; messages: ViewMessage[] };

// An HTTP error with the server's message when it gave one.
export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

const enc = encodeURIComponent;

function agentURL(agent: string): string {
  return "/api/agents/" + enc(agent);
}

function sessionURL(agent: string, id: string): string {
  return agentURL(agent) + "/sessions/" + enc(id);
}

async function request<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, init);
  if (!res.ok) {
    let message = String(res.status);
    try {
      const body = await res.json();
      if (body && typeof body.error === "string") message = body.error;
    } catch {}
    throw new ApiError(res.status, message);
  }
  // 202 and 204 come without a body
  const text = await res.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

function jsonBody(method: string, body: unknown): RequestInit {
  return {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  };
}

export const api = {
  agent: (agent: string) => request<AgentInfo>(agentURL(agent)),

  setAgentConfig: (agent: string, config: AgentConfig) =>
    request<AgentInfo>(agentURL(agent) + "/config", jsonBody("PUT", config)),

  createSession: (agent: string) =>
    request<{ id: string }>(agentURL(agent) + "/sessions", { method: "POST" }),

  setSummary: (agent: string, id: string, summary: string) =>
    request<void>(sessionURL(agent, id) + "/summary", jsonBody("PUT", { summary })),

  deleteSession: (agent: string, id: string) =>
    request<void>(sessionURL(agent, id), { method: "DELETE" }),

  sendMessage: (agent: string, id: string, content: string) =>
    request<void>(sessionURL(agent, id) + "/messages", jsonBody("POST", { content })),

  cancelTurn: (agent: string, id: string) => request<void>(sessionURL(agent, id) + "/cancel", { method: "POST" }),

  insertInput: (agent: string, id: string, content: string) =>
    request<void>(sessionURL(agent, id) + "/insert", jsonBody("POST", { content })),

  history: (agent: string, id: string, before: string) =>
    request<History>(sessionURL(agent, id) + "/history?before=" + enc(before)),

  listFiles: async (agent: string, dir: string) =>
    (await request<{ entries: FileEntry[] }>(agentURL(agent) + "/files?path=" + enc(dir))).entries,

  readFile: (agent: string, path: string) =>
    request<FileContent>(agentURL(agent) + "/file?path=" + enc(path)),

  fileVersion: async (agent: string, path: string) =>
    (await request<{ version: string }>(agentURL(agent) + "/file/version?path=" + enc(path))).version,

  writeFile: async (agent: string, path: string, content: string) =>
    (await request<{ version: string }>(agentURL(agent) + "/file?path=" + enc(path), jsonBody("PUT", { content })))
      .version,
};
