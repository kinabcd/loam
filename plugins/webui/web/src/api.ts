// The REST API's types and calls.

export interface SessionView {
  id: string;
  updated_at: string;
  summary: string;
  message_count: number;
  working: boolean;
}

export interface AgentView {
  id: string;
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
  shown?: ShownFile; // the file a show_to_user call showed
}

// a file the agent showed to the user, kept in the agent's media directory
export interface ShownFile {
  path: string;
  image: boolean;
}

// an image attached to a user message: the file it was read from, or else
// its data URI
export interface ViewImage {
  path?: string;
  url?: string;
}

// a non-image attachment of a user message
export interface ViewFile {
  media_type?: string;
  filename?: string;
}

export interface ViewMessage {
  role: string; // "user" or "assistant"
  text?: string;
  images?: ViewImage[];
  files?: ViewFile[];
  thinking?: string;
  tool_calls?: ViewTool[];
  time?: string; // RFC 3339; absent for messages saved before it was recorded
  // set on a history message whose thinking and tools' input and output were
  // left out, to be read with api.message
  has_thinking?: boolean;
  detail?: MessageRef;
}

// where a message whose details were left out is kept
export interface MessageRef {
  page: string;
  index: number;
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
  name: string;
  model: string;
  max_steps: number;
  workspace: string;
  loam_path: string;
}

export interface AgentInfo {
  id: string;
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

// One agent in the agent list.
export interface AgentSummary {
  id: string;
  name: string;
  model: string;
  workspace: string;
}

export interface AgentList {
  agents: AgentSummary[];
}

export interface Thinking {
  enabled: boolean;
  budget_tokens: number;
}

// One model of a provider; null leaves the provider's own default in effect.
export interface ProviderModel {
  name: string;
  id: string;
  context_window: number;
  // how many images of the history are sent; 0 means all
  max_images: number;
  temperature: number | null;
  top_p: number | null;
  max_output_tokens: number | null;
  thinking: Thinking | null;
}

// the timeouts are in seconds; 0 means the default
export interface Provider {
  name: string;
  type: string;
  base_url: string;
  has_api_key: boolean;
  response_timeout: number;
  idle_timeout: number;
  models: ProviderModel[];
}

export interface ProviderList {
  providers: Provider[];
  types: string[];
  default_response_timeout: number;
  default_idle_timeout: number;
}

// What is saved for a provider; without api_key the saved key is kept.
export interface ProviderInput {
  type: string;
  base_url: string;
  api_key?: string;
  response_timeout: number;
  idle_timeout: number;
  models: ProviderModel[];
}

// names of the image files that can be attached to a message and shown
export const IMAGE_EXT = /\.(jpe?g|png|gif|webp)$/i;

export interface FileEntry {
  name: string;
  is_dir: boolean;
}

export interface FileContent {
  content: string;
  version: string;
  abs: string;
  image?: boolean; // an image has no content; it is shown from rawFileURL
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
  // carries either text or thinking
  | {
      type: "delta";
      turn: string;
      index: number;
      role: string;
      text?: string;
      thinking?: string;
      images?: ViewImage[];
      files?: ViewFile[];
      time: string;
    }
  | { type: "tool-call"; turn: string; index: number; tool: ViewTool; time: string }
  | {
      type: "tool-result";
      turn: string;
      index: number;
      id: string;
      output: string;
      is_error: boolean;
      shown?: ShownFile;
    }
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
  agents: () => request<AgentList>("/api/agents"),

  // adds an agent with default settings
  createAgent: () => request<AgentInfo>("/api/agents", { method: "POST" }),

  deleteAgent: (agent: string) => request<void>(agentURL(agent), { method: "DELETE" }),

  providers: () => request<ProviderList>("/api/providers"),

  // adds a provider with default settings and no models
  createProvider: (name: string) => request<Provider>("/api/providers", jsonBody("POST", { name })),

  setProvider: (name: string, provider: ProviderInput) =>
    request<Provider>("/api/providers/" + enc(name), jsonBody("PUT", provider)),

  deleteProvider: (name: string) => request<void>("/api/providers/" + enc(name), { method: "DELETE" }),

  agent: (agent: string) => request<AgentInfo>(agentURL(agent)),

  setAgentConfig: (agent: string, config: AgentConfig) =>
    request<AgentInfo>(agentURL(agent) + "/config", jsonBody("PUT", config)),

  createSession: (agent: string) =>
    request<{ id: string }>(agentURL(agent) + "/sessions", { method: "POST" }),

  setSummary: (agent: string, id: string, summary: string) =>
    request<void>(sessionURL(agent, id) + "/summary", jsonBody("PUT", { summary })),

  deleteSession: (agent: string, id: string) =>
    request<void>(sessionURL(agent, id), { method: "DELETE" }),

  // images are paths returned by uploadMedia, attached to the message
  sendMessage: (agent: string, id: string, content: string, images: string[] = []) =>
    request<void>(sessionURL(agent, id) + "/messages", jsonBody("POST", { content, images })),

  // the URL of a file in the agent's media directory
  mediaURL: (agent: string, path: string) => agentURL(agent) + "/media?path=" + enc(path),

  // saves the file in the agent's media directory and returns its absolute path
  uploadMedia: async (agent: string, file: File) =>
    (await request<{ path: string }>(agentURL(agent) + "/media?name=" + enc(file.name), { method: "POST", body: file }))
      .path,

  cancelTurn: (agent: string, id: string) => request<void>(sessionURL(agent, id) + "/cancel", { method: "POST" }),

  insertInput: (agent: string, id: string, content: string, images: string[] = []) =>
    request<void>(sessionURL(agent, id) + "/insert", jsonBody("POST", { content, images })),

  history: (agent: string, id: string, before: string) =>
    request<History>(sessionURL(agent, id) + "/history?before=" + enc(before)),

  // a history message in full
  message: (agent: string, id: string, ref: MessageRef) =>
    request<ViewMessage>(sessionURL(agent, id) + "/pages/" + enc(ref.page) + "/messages/" + ref.index),

  listFiles: async (agent: string, dir: string) =>
    (await request<{ entries: FileEntry[] }>(agentURL(agent) + "/files?path=" + enc(dir))).entries,

  readFile: (agent: string, path: string) =>
    request<FileContent>(agentURL(agent) + "/file?path=" + enc(path)),

  // the URL of an image in the workspace; version makes a changed image load anew
  rawFileURL: (agent: string, path: string, version: string) =>
    agentURL(agent) + "/file/raw?path=" + enc(path) + "&v=" + enc(version),

  writeFile: async (agent: string, path: string, content: string) =>
    (await request<{ version: string }>(agentURL(agent) + "/file?path=" + enc(path), jsonBody("PUT", { content })))
      .version,
};
