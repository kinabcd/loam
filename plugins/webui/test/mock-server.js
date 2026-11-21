// Minimal OpenAI-compatible chat-completions server for deterministic webui
// browser tests. Streams a fixed reply in chunks; the per-chunk delay is
// controlled by the DELAY_MS env var (set once at startup) so a turn can be
// made fast (normal scenarios) or slow (mid-turn restart scenario).
const http = require('http');

const PORT = 8901;
const DELAY_MS = parseInt(process.env.DELAY_MS || '0', 10);
// REPLY_WORDS controls the reply length so a turn can be made long (slow
// streaming) for the mid-turn restart scenario; defaults to the short reply
// FAIL_STATUS > 0 makes every chat request fail with that HTTP status, like a
// provider refusing to run inference.
const FAIL_STATUS = parseInt(process.env.FAIL_STATUS || '0', 10);
const REPLY_WORDS = parseInt(process.env.REPLY_WORDS || '0', 10);
// TOOL_MODE=1 makes a turn's first streamed request answer with a tool call
// (after 15 x DELAY_MS), and the request after the tool result answer with
// the user messages that followed that result.
const TOOL_MODE = process.env.TOOL_MODE === '1';
// CHUNK_LINES > 0 makes each of the REPLY_WORDS chunks a block of that many
// markdown list lines, so a single delta adds a lot of height
const CHUNK_LINES = parseInt(process.env.CHUNK_LINES || '0', 10);
// THINKING_WORDS > 0 streams that many reasoning_content chunks (one per
// DELAY_MS) before the reply
const THINKING_WORDS = parseInt(process.env.THINKING_WORDS || '0', 10);
const BASE_REPLY = 'This is a deterministic mock reply for the webui test.';
const CHUNKS = CHUNK_LINES > 0
  ? Array.from({ length: REPLY_WORDS || 1 }, (_, i) =>
    Array.from({ length: CHUNK_LINES }, (_, j) => '- item ' + i + '.' + j + '\n').join(''))
  : null;
const REPLY = CHUNKS
  ? CHUNKS.join('')
  : REPLY_WORDS > 0
    ? Array.from({ length: REPLY_WORDS }, (_, i) => 'word' + i).join(' ')
    : BASE_REPLY;

const server = http.createServer((req, res) => {
  if (req.method === 'POST' && req.url.endsWith('/chat/completions')) {
    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      let parsed = {};
      try { parsed = JSON.parse(body); } catch {}
      if (FAIL_STATUS > 0) {
        res.writeHead(FAIL_STATUS, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ error: { message: 'mock provider refuses to run inference', type: 'invalid_request_error' } }));
        return;
      }
      if (!parsed.stream) {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({
          id: 'cmpl-1',
          object: 'chat.completion',
          model: 'mock-model',
          choices: [{ index: 0, message: { role: 'assistant', content: REPLY }, finish_reason: 'stop' }],
          usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 },
        }));
        return;
      }
      res.writeHead(200, {
        'Content-Type': 'text/event-stream',
        'Cache-Control': 'no-cache',
        Connection: 'keep-alive',
      });
      const send = (obj) => res.write('data: ' + JSON.stringify(obj) + '\n\n');
      let reply = REPLY;
      if (TOOL_MODE) {
        const msgs = parsed.messages || [];
        const lastTool = msgs.map((m) => m.role).lastIndexOf('tool');
        // the turn starts after the last final answer (no tool calls)
        const turnStart = msgs.map((m) => m.role === 'assistant' && !(m.tool_calls || []).length).lastIndexOf(true);
        if (lastTool < turnStart) {
          setTimeout(() => {
            send({
              id: 'cmpl-1',
              object: 'chat.completion.chunk',
              choices: [{ index: 0, delta: { tool_calls: [{ index: 0, id: 'call_1', type: 'function', function: { name: 'read', arguments: '{"path":"."}' } }] }, finish_reason: null }],
            });
            send({ id: 'cmpl-1', object: 'chat.completion.chunk', choices: [{ index: 0, delta: {}, finish_reason: 'tool_calls' }] });
            res.write('data: [DONE]\n\n');
            res.end();
          }, 15 * DELAY_MS);
          return;
        }
        const after = msgs.slice(lastTool + 1).filter((m) => m.role === 'user');
        // without the time line the agent puts before each user message
        const text = (m) => (typeof m.content === 'string' ? m.content : (m.content || []).map((p) => p.text || '').join('')).replace(/^\[[^\]]*\]\n/, '');
        reply = after.length ? 'inserted after tool: ' + after.map(text).join(' | ') : 'nothing inserted';
      }
      const words = CHUNKS || reply.split(' ');
      let i = 0;
      let thought = 0;
      const tick = () => {
        if (thought < THINKING_WORDS) {
          send({
            id: 'cmpl-1',
            object: 'chat.completion.chunk',
            choices: [{ index: 0, delta: { reasoning_content: (thought ? ' ' : '') + 'thought' + thought }, finish_reason: null }],
          });
          thought++;
          setTimeout(tick, DELAY_MS);
        } else if (i < words.length) {
          send({
            id: 'cmpl-1',
            object: 'chat.completion.chunk',
            choices: [{ index: 0, delta: { content: (CHUNKS || !i ? '' : ' ') + words[i] }, finish_reason: null }],
          });
          i++;
          setTimeout(tick, DELAY_MS);
        } else {
          send({
            id: 'cmpl-1',
            object: 'chat.completion.chunk',
            choices: [{ index: 0, delta: {}, finish_reason: 'stop' }],
          });
          res.write('data: [DONE]\n\n');
          res.end();
        }
      };
      tick();
    });
    return;
  }
  res.writeHead(404, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify({ error: 'not found' }));
});

server.listen(PORT, '127.0.0.1', () => {
  console.log('mock-server listening on ' + PORT + ' delay=' + DELAY_MS);
});
