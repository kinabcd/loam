import { SseClient } from './sse.js';

// The page's one SSE connection. It lives outside any component's reactive
// state because Alpine wraps state values in a Proxy, which breaks the
// client's #private fields.
export const stream = new SseClient();
