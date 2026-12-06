// Browser test for the webui SSE streaming. Run via run.sh, which builds the
// binary and runs this file inside the Playwright container (host networking)
// so it can reach the gateway on 127.0.0.1:7381 and the mock model on
// 127.0.0.1:8901.
//
// Scenarios:
//   1. reconnect: restart gateway while a session is selected -> live dot
//      goes gray then green, agent list + history refresh.
//   2. select a session loads /history exactly once.
//   3. disconnect mid-turn (drop the reverse proxy, gateway stays up) ->
//      after reconnect the state event restores the in-progress view and the
//      turn keeps streaming to completion.
//   4. delete the selected session -> back to the un-subscribed state.
//   5. no duplicate streaming after switching sessions mid-turn.
//   6. a message sent from the UI shows via the live "message" event while
//      the turn is in flight.
const { firefox } = require('playwright');
const { spawn } = require('child_process');
const fs = require('fs');
const path = require('path');

const WORK = __dirname;
const BIN = path.join(WORK, 'loam-linux-amd64');
const WEBUI = 'http://127.0.0.1:7381';      // gateway (direct, for the test's own API calls)
const WEBUI_PROXY = 'http://127.0.0.1:7382'; // reverse proxy the browser connects through
const MOCK_PORT = 8901;
const AGENT = 'assistant';

let mockProc = null;
let gwProc = null;
let proxyProc = null;
const results = [];

function log(...a) { console.log(new Date().toISOString().slice(11, 19), ...a); }
function sleep(ms) { return new Promise((r) => setTimeout(r, ms)); }

function startMock(delayMs, replyWords, chunkLines, failStatus, toolMode, thinkingWords) {
  mockProc = spawn('node', [path.join(WORK, 'mock-server.js')], {
    cwd: WORK,
    env: { ...process.env, DELAY_MS: String(delayMs), REPLY_WORDS: String(replyWords || 0), CHUNK_LINES: String(chunkLines || 0), FAIL_STATUS: String(failStatus || 0), TOOL_MODE: toolMode ? '1' : '0', THINKING_WORDS: String(thinkingWords || 0) },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  mockProc.stdout.on('data', (d) => log('[mock]', d.toString().trim()));
  mockProc.stderr.on('data', (d) => log('[mock!]', d.toString().trim()));
}

function stopMock() {
  if (mockProc) { mockProc.kill('SIGKILL'); mockProc = null; }
}

function startGateway() {
  gwProc = spawn(BIN, ['--gateway', '-config_dir', WORK], {
    cwd: WORK,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  gwProc.stdout.on('data', (d) => log('[gw]', d.toString().trim()));
  gwProc.stderr.on('data', (d) => log('[gw!]', d.toString().trim()));
}

function stopGateway() {
  if (gwProc) { gwProc.kill('SIGINT'); gwProc = null; }
}

function startProxy() {
  proxyProc = spawn('node', [path.join(WORK, 'proxy.js')], {
    cwd: WORK,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  proxyProc.stdout.on('data', (d) => log('[proxy]', d.toString().trim()));
  proxyProc.stderr.on('data', (d) => log('[proxy!]', d.toString().trim()));
}

function stopProxy() {
  if (proxyProc) { proxyProc.kill('SIGKILL'); proxyProc = null; }
}

async function restartProxy() {
  stopProxy();
  await sleep(300);
  startProxy();
  const ok = await waitHttp(WEBUI_PROXY + `/api/agents/${AGENT}`);
  if (!ok) throw new Error('proxy did not come back up');
}

async function waitHttp(url, ms = 15000) {
  const t0 = Date.now();
  while (Date.now() - t0 < ms) {
    try {
      const r = await fetch(url);
      if (r.status < 500) return true;
    } catch {}
    await sleep(200);
  }
  return false;
}

async function restartGateway() {
  stopGateway();
  await sleep(700);
  startGateway();
  const ok = await waitHttp(WEBUI + `/api/agents/${AGENT}`);
  if (!ok) throw new Error('gateway did not come back up');
}

// seed a session with one page of history on disk (before the gateway starts)
// waits until the open panel has read in the details the history left out
async function detailsLoaded(page) {
  await waitFor(async () => (await page.locator('#tool-panel .inner, #thinking-panel .body').filter({ hasText: '載入中' }).count()) === 0, 3000, 'details loaded').catch(() => {});
}

function seedSession(id, userText, assistantText) {
  const dir = path.join(WORK, '.loam', 'sessions', id);
  fs.mkdirSync(dir, { recursive: true });
  const now = new Date().toISOString();
  const page = {
    session_id: id,
    id: 'page-seed',
    prev_page_id: '',
    created_at: now,
    messages: [
      { role: 'user', content: [{ type: 'text', text: userText }] },
      { role: 'assistant', content: [{ type: 'text', text: assistantText }] },
    ],
  };
  fs.writeFileSync(path.join(dir, 'page-seed.json'), JSON.stringify(page));
  const sess = { id, created_at: now, updated_at: now, messages: [], last_page: 'page-seed' };
  fs.writeFileSync(path.join(WORK, '.loam', 'sessions', id + '.json'), JSON.stringify(sess));
}

// seed a session whose page has two tool calls: one that succeeds, one that fails
function seedToolSession(id) {
  const dir = path.join(WORK, '.loam', 'sessions', id);
  fs.mkdirSync(dir, { recursive: true });
  const now = new Date().toISOString();
  const text = (role, s) => ({ role, content: [{ type: 'text', text: s }] });
  const page = {
    session_id: id,
    id: 'page-tools',
    prev_page_id: '',
    created_at: now,
    messages: [
      text('user', 'run two tools'),
      {
        role: 'assistant',
        content: [
          { type: 'text', text: 'running them' },
          { type: 'tool-call', toolcallid: 'tc1', toolname: 'exec', toolinput: { cmd: 'ls -la' } },
          { type: 'tool-call', toolcallid: 'tc2', toolname: 'read_file', toolinput: { path: '/nope' } },
        ],
      },
      {
        role: 'tool',
        content: [
          { type: 'tool-result', toolcallid: 'tc1', toolname: 'exec', tooloutput: 'file-one.txt\nfile-two.txt' },
          { type: 'tool-result', toolcallid: 'tc2', toolname: 'read_file', tooloutput: 'error: no such file' },
        ],
      },
      text('assistant', 'all done'),
    ],
  };
  fs.writeFileSync(path.join(dir, page.id + '.json'), JSON.stringify(page));
  const sess = { id, created_at: now, updated_at: new Date().toISOString(), messages: [], last_page: page.id };
  fs.writeFileSync(path.join(WORK, '.loam', 'sessions', id + '.json'), JSON.stringify(sess));
}

// seed a session whose last turn is a chain of text-less steps with thinking
// and tool calls, then a final answer; earlier turns make it scroll
function seedChainSession(id) {
  const dir = path.join(WORK, '.loam', 'sessions', id);
  fs.mkdirSync(dir, { recursive: true });
  const now = new Date().toISOString();
  const call = (tc, name, input) => ({ type: 'tool-call', tool_call_id: tc, tool_name: name, tool_input: input });
  const result = (tc, name, out) => ({ role: 'tool', content: [{ type: 'tool-result', tool_call_id: tc, tool_name: name, tool_output: out }] });
  const page = {
    session_id: id,
    id: 'page-chain',
    prev_page_id: '',
    created_at: now,
    messages: [
      ...Array.from({ length: 20 }, (_, i) => [
        { role: 'user', content: [{ type: 'text', text: 'filler ' + i }] },
        // long enough to wrap differently when a side panel narrows the page
        { role: 'assistant', content: [{ type: 'text', text: 'reply ' + i + ' ' + 'words '.repeat(60) }] },
      ]).flat(),
      { role: 'user', content: [{ type: 'text', text: 'chain of tools' }] },
      { role: 'assistant', content: [{ type: 'reasoning', text: 'first plan' }, call('c1', 'exec', { cmd: 'one' })] },
      result('c1', 'exec', 'out one'),
      { role: 'assistant', content: [{ type: 'reasoning', text: 'second plan' }, call('c2', 'exec', { cmd: 'two' })] },
      result('c2', 'exec', 'out two'),
      { role: 'assistant', content: [call('c3', 'exec', { cmd: 'three' })] },
      result('c3', 'exec', 'out three'),
      { role: 'assistant', content: [{ type: 'text', text: 'chain done' }] },
    ],
  };
  fs.writeFileSync(path.join(dir, page.id + '.json'), JSON.stringify(page));
  const sess = { id, created_at: now, updated_at: new Date().toISOString(), messages: [], last_page: page.id };
  fs.writeFileSync(path.join(WORK, '.loam', 'sessions', id + '.json'), JSON.stringify(sess));
}

// seed a session with n linked pages (one user and one assistant message each)
function seedPagedSession(id, n) {
  const dir = path.join(WORK, '.loam', 'sessions', id);
  fs.mkdirSync(dir, { recursive: true });
  const now = new Date().toISOString();
  for (let i = 0; i < n; i++) {
    const page = {
      session_id: id,
      id: 'page-' + String(i).padStart(3, '0'),
      prev_page_id: i ? 'page-' + String(i - 1).padStart(3, '0') : '',
      created_at: now,
      messages: [
        { role: 'user', content: [{ type: 'text', text: 'user ' + i }] },
        { role: 'assistant', content: [{ type: 'text', text: 'assistant ' + i + '\n' + Array.from({ length: 6 }, (_, j) => 'detail ' + j).join('\n') }] },
      ],
    };
    fs.writeFileSync(path.join(dir, page.id + '.json'), JSON.stringify(page));
  }
  const sess = { id, created_at: now, updated_at: new Date().toISOString(), messages: [], last_page: 'page-' + String(n - 1).padStart(3, '0') };
  fs.writeFileSync(path.join(WORK, '.loam', 'sessions', id + '.json'), JSON.stringify(sess));
}

async function api(method, p, body) {
  const r = await fetch(WEBUI + p, {
    method,
    headers: body ? { 'Content-Type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  return { status: r.status, json: r.status === 204 ? null : await r.json().catch(() => null) };
}

async function createSession() {
  const r = await api('POST', `/api/agents/${AGENT}/sessions`);
  return r.json.id;
}

async function sendMessage(id, content) {
  return api('POST', `/api/agents/${AGENT}/sessions/${id}/messages`, { content });
}

async function waitFor(fn, ms, what) {
  const t0 = Date.now();
  while (Date.now() - t0 < ms) {
    if (await fn()) return true;
    await sleep(150);
  }
  throw new Error('timeout waiting for: ' + what);
}

async function check(name, cond, detail) {
  const ok = !!cond;
  results.push({ name, ok, detail });
  log((ok ? 'PASS' : 'FAIL') + ' - ' + name + (detail ? ' :: ' + detail : ''));
  return ok;
}

async function dumpDebug(page, tag) {
  try {
    const shot = path.join(WORK, 'debug-' + tag + '.png');
    await page.screenshot({ path: shot, fullPage: true });
    const sidebar = await page.locator('#sidebar .agent-list').innerText().catch(() => '');
    const conv = await page.locator('#conversation #messages').innerText().catch(() => '');
    const convVisible = await page.locator('#conversation').isVisible().catch(() => false);
    log('[debug ' + tag + '] screenshot=' + shot);
    log('[debug ' + tag + '] convVisible=' + convVisible);
    log('[debug ' + tag + '] sidebar=' + JSON.stringify(sidebar.slice(0, 400)));
    log('[debug ' + tag + '] conversation=' + JSON.stringify(conv.slice(0, 400)));
  } catch (e) { log('[debug ' + tag + '] dump failed: ' + e.message); }
}

// click a session row by index (0 = newest). Each scenario has exactly one
// session, so index 0 is the one we created. Returns true if clicked.
// whether the composer shows the stop button of a running turn
async function turnBusy(page) {
  return (await page.locator('#composer button.stop').count()) > 0;
}

async function clickSessionRow(page, index) {
  const rows = page.locator('.session-row');
  const n = await rows.count();
  const texts = [];
  for (let i = 0; i < n; i++) texts.push((await rows.nth(i).innerText()).replace(/\s+/g, ' '));
  log('session rows (' + n + '): ' + JSON.stringify(texts));
  if (index >= n) return false;
  await rows.nth(index).click();
  return true;
}

// agentsList returns the agents and their sessions as the server pushes them
// in the first event of a new stream connection.
async function agentsList() {
  const ac = new AbortController();
  try {
    const res = await fetch(WEBUI + '/api/stream', { signal: ac.signal });
    const dec = new TextDecoder();
    let buf = '';
    for await (const chunk of res.body) {
      buf += dec.decode(chunk, { stream: true });
      for (const line of buf.split('\n')) {
        if (!line.startsWith('data: ')) continue;
        try {
          const ev = JSON.parse(line.slice(6));
          if (ev.event === 'sessions') return ev.data;
        } catch {}
      }
    }
    return [];
  } catch {
    return [];
  } finally {
    ac.abort();
  }
}

// wait until the session appears in the agent list. A session is only
// persisted once its first message is dispatched (async), so a just-created
// session may not be listed yet.
async function waitSessionInList(id, ms = 10000) {
  const t0 = Date.now();
  while (Date.now() - t0 < ms) {
    const a = (await agentsList())[0];
    if (a && a.sessions && a.sessions.some((s) => s.id === id)) return true;
    await sleep(200);
  }
  return false;
}

// wait until the session list shows a non-empty summary (summary generation
// is async and runs after the turn), so the row is fully populated
async function waitSummary(page, ms = 15000) {
  const t0 = Date.now();
  while (Date.now() - t0 < ms) {
    const a = (await agentsList())[0];
    if (a && a.sessions && a.sessions.length && a.sessions[0].summary) return true;
    await sleep(300);
  }
  return false;
}

// ---- scenario 1: reconnect -------------------------------------------------
async function scenario1(page) {
  log('=== scenario 1: reconnect ===');
  const id = await createSession();
  await sendMessage(id, 'hello scenario 1');
  // wait for the turn to finish so history has a user + assistant message
  await waitFor(async () => {
    const r = await api('GET', `/api/agents/${AGENT}/sessions/${id}/history`);
    const msgs = (r.json.pages || []).flatMap((p) => p.messages);
    return msgs.some((m) => m.role === 'assistant');
  }, 15000, 'assistant reply in history');

  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.agent-row');
  // select the session
  await page.waitForSelector('.session-row', { timeout: 10000 });
  await waitSummary(page);
  const clicked = await clickSessionRow(page, 0);
  if (!clicked) { await dumpDebug(page, 's1-norow'); throw new Error('s1: no session row'); }
  try {
    await page.waitForSelector('#conversation .msg', { timeout: 10000 });
  } catch (e) { await dumpDebug(page, 's1-nomsg'); throw e; }
  await check('s1: live dot green before restart', await page.locator('#conv-header .dot.live').count() === 1);
  const histBefore = await page.locator('#conversation .msg').count();
  log('s1: history messages before restart =', histBefore);

  // restart the gateway
  await restartGateway();
  // live dot should go gray (disconnected)
  await waitFor(async () => (await page.locator('#conv-header .dot.live').count()) === 0, 8000, 'live dot gray after restart');
  await check('s1: live dot gray after restart', (await page.locator('#conv-header .dot.live').count()) === 0);

  // then reconnect -> green again
  await waitFor(async () => (await page.locator('#conv-header .dot.live').count()) === 1, 15000, 'live dot green after reconnect');
  await check('s1: live dot green after reconnect', (await page.locator('#conv-header .dot.live').count()) === 1);

  // history still present (refreshed)
  await waitFor(async () => (await page.locator('#conversation .msg').count()) >= 2, 10000, 'history refreshed');
  const histAfter = await page.locator('#conversation .msg').count();
  await check('s1: history present after reconnect', histAfter >= 2, `before=${histBefore} after=${histAfter}`);

  // agent list refreshed: the session row is present (it was the only one)
  await waitFor(async () => (await page.locator('.session-row').count()) >= 1, 10000, 'session row in agent list after reconnect');
  await check('s1: agent list refreshed (session row present)', (await page.locator('.session-row').count()) >= 1);
}

// ---- scenario 2: history comes over the stream --------------------------------------
async function scenario2(page) {
  log('=== scenario 2: history comes over the stream ===');
  const id = 'seeded-' + Date.now().toString(36);
  seedSession(id, 'seeded user message', 'seeded assistant message');
  // restart gateway so it picks up the seeded session from disk
  await restartGateway();

  let historyCalls = 0;
  await page.route('**/api/agents/*/sessions/*/history', (route) => {
    historyCalls++;
    route.continue();
  });
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.agent-row');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) { await dumpDebug(page, 's2-norow'); throw new Error('s2: no session row'); }
  await page.waitForSelector('#conversation .msg', { timeout: 10000 });
  // let any duplicate request settle
  await sleep(1500);
  await check('s2: no /history request needed (history arrives over the stream)', historyCalls === 0, `calls=${historyCalls}`);
  const body = await page.locator('#conversation #messages').innerText();
  await check('s2: seeded messages rendered', body.includes('seeded user message') && body.includes('seeded assistant message'));
}

// ---- scenario 8: opening a session scrolls to the bottom -------------------
async function scenario8(page) {
  log('=== scenario 8: session opens scrolled to the bottom ===');
  const id = 'long-' + Date.now().toString(36);
  const long = Array.from({ length: 120 }, (_, i) => 'line ' + i).join('\n');
  seedSession(id, 'long user message', long);
  let failures = 0;
  for (let i = 0; i < 5; i++) {
    await page.goto(WEBUI_PROXY + '/');
    await page.waitForSelector('.session-row', { timeout: 10000 });
    if (!(await clickSessionRow(page, 0))) { await dumpDebug(page, 's8-norow'); throw new Error('s8: no session row'); }
    await page.waitForSelector('#conversation .msg', { timeout: 10000 });
    await sleep(400);
    const gap = await page.evaluate(() => {
      const el = $q('#messages');
      return el.scrollHeight - el.scrollTop - el.clientHeight;
    });
    if (gap > 5) failures++;
    log('s8: attempt ' + i + ' gap=' + gap);
  }
  await check('s8: always scrolled to the bottom when a session opens', failures === 0, `failures=${failures}/5`);
}

// ---- scenario 10: a multi-page session opens at the bottom -------------------
// Opening must not load older pages by itself: that would push the content
// down and leave the view away from the bottom.
async function scenario10(page) {
  log('=== scenario 10: multi-page session opens at the bottom ===');
  const id = 'paged-' + Date.now().toString(36);
  seedPagedSession(id, 20);
  let loadOlderCalls = 0;
  await page.route('**/api/agents/*/sessions/*/history?before=*', (route) => {
    loadOlderCalls++;
    route.continue();
  });
  let worst = 0;
  for (let i = 0; i < 6; i++) {
    await page.goto(WEBUI_PROXY + '/');
    await page.waitForSelector('.session-row', { timeout: 10000 });
    if (!(await clickSessionRow(page, 0))) throw new Error('s10: no session row');
    await page.waitForSelector('#conversation .msg', { timeout: 10000 });
    await sleep(500);
    const gap = await page.evaluate(() => {
      const el = $q('#messages');
      return el.scrollHeight - el.scrollTop - el.clientHeight;
    });
    worst = Math.max(worst, gap);
    log('s10: attempt ' + i + ' gap=' + gap + ' olderLoads=' + loadOlderCalls);
  }
  // scrolling up afterwards still loads older pages
  const before = await page.locator('#conversation .msg').count();
  await page.evaluate(() => { $q('#messages').scrollTop = 0; });
  await waitFor(async () => (await page.locator('#conversation .msg').count()) > before, 8000, 'older pages loaded on scroll up');
  const loadedOnScroll = loadOlderCalls;
  await check('s10: scrolling to the top loads older pages', loadedOnScroll >= 1, `loads=${loadedOnScroll}`);
  await page.unroute('**/api/agents/*/sessions/*/history?before=*');
  await check('s10: opens at the bottom', worst <= 5, `worst gap=${worst}`);
  await check('s10: opening loads no older pages', loadedOnScroll === 1, `loads before scrolling up were ${loadedOnScroll - 1}`);
}

// ---- scenario 11: follows the bottom while streaming multi-line markdown ----
async function scenario11(page) {
  log('=== scenario 11: follows the bottom while streaming markdown ===');
  stopMock();
  startMock(60, 40, 8);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);
  const id = await createSession();
  await sendMessage(id, 'markdown scenario 11');
  if (!(await waitSessionInList(id))) throw new Error('s11: session not in list');
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s11: no session row');
  await page.waitForSelector('#conversation .msg', { timeout: 10000 });
  let worst = 0, samples = 0;
  const gaps = [];
  const t0 = Date.now();
  while (Date.now() - t0 < 30000) {
    const s = await page.evaluate(() => {
      const el = $q('#messages');
      return { gap: el.scrollHeight - el.scrollTop - el.clientHeight, busy: !!$q('#composer button.stop') };
    });
    if (s.busy) { samples++; worst = Math.max(worst, s.gap); gaps.push(Math.round(s.gap)); }
    else if (samples > 5) break;
    await sleep(100);
  }
  log('s11: samples=' + samples + ' worst gap=' + worst + ' gaps=' + gaps.join(','));
  await check('s11: stays at the bottom while streaming', samples > 5 && worst <= 40, `samples=${samples} worst gap=${worst}`);
}

// ---- scenario 12: tool detail side panel -----------------------------------
async function scenario12(page) {
  log('=== scenario 12: tool detail panel ===');
  const id = 'tools-' + Date.now().toString(36);
  seedToolSession(id);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s12: no session row');
  await page.waitForSelector('.tool-tag', { timeout: 10000 });
  const panel = page.locator('#tool-panel');
  const box = (sel) => page.locator(sel).boundingBox();

  await check('s12: panel hidden until a tool is selected', !(await panel.isVisible()));
  await page.locator('.tool-tag').nth(0).click();
  await waitFor(async () => await panel.isVisible(), 3000, 'tool panel opens').catch(() => {});
  await check('s12: panel opens on click', await panel.isVisible());
  await detailsLoaded(page);
  const text = await page.locator('#tool-panel .inner').innerText();
  await check('s12: panel shows the tool', text.includes('exec') && text.includes('ls -la') && text.includes('file-two.txt'), text.replace(/\s+/g, ' ').slice(0, 120));
  await check('s12: selected tag highlighted', (await page.locator('.tool-tag.selected').count()) === 1);

  // wide screen: the panel sits beside the messages, not over them
  const pb = await box('#tool-panel'), mb = await box('#messages');
  await check('s12: panel does not cover messages on a wide screen', pb.x >= mb.x + mb.width - 1, `panel.x=${pb.x} messages.right=${mb.x + mb.width}`);

  // dragging the left edge resizes it
  const rb = await box('#tool-panel loam-panel-resizer');
  await page.mouse.move(rb.x + rb.width / 2, rb.y + rb.height / 2);
  await page.mouse.down();
  await page.mouse.move(rb.x + rb.width / 2 - 120, rb.y + rb.height / 2, { steps: 5 });
  await page.mouse.up();
  const pb2 = await box('#tool-panel'), mb2 = await box('#messages');
  await check('s12: panel widens when dragged', Math.abs(pb2.width - pb.width - 120) <= 6, `before=${pb.width} after=${pb2.width}`);
  await check('s12: messages stay beside the widened panel', pb2.x >= mb2.x + mb2.width - 1);

  // the failed tool, and stepping back with the previous button
  await page.locator('.tool-tag').nth(1).click();
  await detailsLoaded(page);
  const t2 = await page.locator('#tool-panel .inner').innerText();
  await check('s12: failed tool shown with its state', t2.includes('read_file') && t2.includes('失敗') && t2.includes('no such file'));
  await page.locator('#tool-panel button[title^="上一個"]').click();
  await check('s12: previous button selects the earlier tool', (await page.locator('#tool-panel .inner').innerText()).includes('ls -la'));

  // clicking the selected tag again, or Esc, closes it
  await page.locator('.tool-tag').nth(0).click();
  await check('s12: clicking the selected tool closes the panel', !(await panel.isVisible()));
  await page.locator('.tool-tag').nth(0).click();
  await page.keyboard.press('Escape');
  await sleep(200);
  await check('s12: Esc closes the panel', !(await panel.isVisible()));

  // narrow screen: the panel covers the page and has a close button
  await page.setViewportSize({ width: 600, height: 800 });
  await page.locator('.tool-tag').nth(0).click();
  const nb = await box('#tool-panel'), nm = await box('#messages');
  await check('s12: panel covers the messages on a narrow screen', nb.x <= nm.x && nb.x + nb.width >= nm.x + nm.width, `panel=${nb.x}+${nb.width} messages=${nm.x}+${nm.width}`);
  await page.locator('#tool-panel button.close').click();
  await check('s12: close button hides the panel', !(await panel.isVisible()));
  await page.setViewportSize({ width: 1280, height: 800 });
}

// ---- scenario 13: file browser and editor -----------------------------------
async function scenario13(page) {
  log('=== scenario 13: file browser and editor ===');
  const fx = path.join(WORK, 'fx-files');
  fs.rmSync(fx, { recursive: true, force: true });
  fs.mkdirSync(path.join(fx, 'sub', 'deep'), { recursive: true });
  fs.writeFileSync(path.join(fx, 'note.txt'), 'first');
  fs.writeFileSync(path.join(fx, 'bin.dat'), Buffer.from([0, 1, 2, 255]));
  fs.writeFileSync(path.join(fx, 'sub', 'in.txt'), 'inside');
  fs.writeFileSync(path.join(fx, 'sub', 'deep', 'x.txt'), 'deep');
  fs.writeFileSync(path.join(fx, 'a-very-long-file-name-that-must-be-cut-off-with-an-ellipsis-instead-of-wrapping.txt'), 'long');
  const sleepMs = sleep;
  try {
    await page.goto(WEBUI_PROXY + '/');
    await page.waitForSelector('.agent-row');
    await page.locator('.agent-row').first().click();
    await page.waitForSelector('.file-row');
    const hh = await page.evaluate(() => ({ a: $q('.agent-list').getBoundingClientRect().height, f: $q('.file-pane').getBoundingClientRect().height }));
    await check('s13: sessions and files each take half of the sidebar', Math.abs(hh.a - hh.f) <= 2 && hh.f > 100, JSON.stringify(hh));
    await check('s13: back button shown above', await page.locator('#sidebar header button[title^="返回"]').isVisible());
    await check('s13: path shows / at the workspace root', (await page.locator('.file-dir').innerText()) === '/');
    // go into fx-files
    await page.locator('.file-row', { hasText: 'fx-files' }).locator('.file-name').click();
    await page.waitForSelector('.file-row:has-text("note.txt")');
    await check('s13: path updates when entering a directory', (await page.locator('.file-dir').innerText()) === '/fx-files');
    const names = await page.locator('.file-row .file-name').allInnerTexts();
    await check('s13: directories listed before files', names[0] === 'sub', names.join(','));
    // names stay on one line
    const h = await page.evaluate(() => {
      const el = [...$qa('.file-name')].find(e => e.textContent.startsWith('a-very-long'));
      const cs = getComputedStyle(el);
      return { overflow: el.scrollWidth > el.clientWidth, ws: cs.whiteSpace, to: cs.textOverflow };
    });
    await check('s13: long names are truncated on one line', h.overflow && h.ws === 'nowrap' && h.to === 'ellipsis', JSON.stringify(h));
    // arrow expands in place with indentation
    const subRow = page.locator('.file-row').filter({ has: page.locator('.file-name', { hasText: /^sub$/ }) });
    await subRow.locator('.arrow').click();
    await page.waitForSelector('.file-row:has-text("in.txt")');
    await check('s13: arrow switches to down arrow', (await subRow.locator('.arrow').innerText()) === '▾');
    const pad = async (t) => parseInt(await page.locator('.file-row', { hasText: t }).first().evaluate(e => e.style.paddingLeft), 10);
    await check('s13: children indented one level', (await pad('in.txt')) > (await pad('note.txt')));
    await check('s13: path unchanged by expanding', (await page.locator('.file-dir').innerText()) === '/fx-files');
    await subRow.locator('.arrow').click();
    await check('s13: arrow collapses', (await page.locator('.file-row:has-text("in.txt")').count()) === 0);

    // files created elsewhere appear without reopening
    fs.writeFileSync(path.join(fx, 'created-later.txt'), 'new');
    await waitFor(async () => (await page.locator('.file-row:has-text("created-later.txt")').count()) === 1, 8000, 'new file listed');
    await check('s13: new file appears in the list', true);
    fs.rmSync(path.join(fx, 'created-later.txt'));
    await waitFor(async () => (await page.locator('.file-row:has-text("created-later.txt")').count()) === 0, 8000, 'removed file dropped');
    await check('s13: removed file disappears from the list', true);

    // open a text file in the editor
    page.once('dialog', (d) => d.accept());
    await page.locator('.file-row', { hasText: 'bin.dat' }).click();
    await sleep(300);
    await check('s13: binary file is not opened', !(await page.locator('#editor-panel').isVisible()));
    await page.locator('.file-row', { hasText: 'note.txt' }).click();
    await page.waitForSelector('#editor-panel textarea');
    const ta = page.locator('#editor-panel textarea');
    await check('s13: editor shows the content', (await ta.inputValue()) === 'first');
    await check('s13: header shows file name', (await page.locator('#editor-panel header').innerText()).includes('note.txt'));
    await check('s13: in-sync tick shown', await page.locator('#editor-panel .sync-ok').isVisible());

    // external change, editor untouched: reloads by itself
    fs.writeFileSync(path.join(fx, 'note.txt'), 'second!');
    await waitFor(async () => (await ta.inputValue()) === 'second!', 8000, 'auto reload');
    await check('s13: untouched editor follows the file', true);

    // edited editor keeps its text, tick becomes reload button
    await ta.fill('mine');
    fs.writeFileSync(path.join(fx, 'note.txt'), 'third!!');
    await waitFor(async () => await page.locator('#editor-panel button.reload').isVisible(), 8000, 'reload button');
    await sleep(2600); // let the poll pick up the new content
    await check('s13: edited editor keeps its text', (await ta.inputValue()) === 'mine');
    await check('s13: tick replaced by reload button', !(await page.locator('#editor-panel .sync-ok').isVisible()));
    await page.locator('#editor-panel button.reload').click();
    await sleep(100);
    const rv = await ta.inputValue(), tick = await page.locator('#editor-panel .sync-ok').isVisible();
    await check('s13: reload button loads latest', rv === 'third!!' && tick, JSON.stringify({ rv, tick }));

    // wrap toggle
    const ws = () => ta.evaluate(e => getComputedStyle(e).whiteSpace);
    const before = await ws();
    await page.locator('#editor-panel button.wrap-toggle').click();
    await check('s13: wrap toggle switches line wrapping', before === 'pre' && (await ws()) === 'pre-wrap', before + ' -> ' + (await ws()));
    await page.locator('#editor-panel button.wrap-toggle').click();

    // a long file scrolls inside the editor, never the page
    await ta.fill(Array.from({ length: 3000 }, (_, i) => 'line ' + i).join('\n'));
    await page.locator('#editor-panel button.lines-toggle').click();
    await page.locator('#editor-panel button.wrap-toggle').click();
    await sleep(500);
    const pg = await page.evaluate(() => ({ doc: document.documentElement.scrollHeight, win: innerHeight, body: document.body.scrollHeight }));
    await check('s13: long file does not make the page scroll', pg.doc <= pg.win && pg.body <= pg.win, JSON.stringify(pg));
    await page.locator('#editor-panel button.lines-toggle').click();
    await page.locator('#editor-panel button.wrap-toggle').click();
    // line numbers follow wrapped lines
    await ta.fill('one\n' + 'long '.repeat(120) + '\nthree');
    await page.locator('#editor-panel button.wrap-toggle').click();
    await page.locator('#editor-panel button.lines-toggle').click();
    await page.waitForSelector('#editor-panel .gutter pre');
    await sleep(500);
    const rowsOf = async () => (await page.locator('#editor-panel .gutter pre').innerText()).split('\n');
    const r1 = await rowsOf();
    await check('s13: wrapped line takes extra rows in the gutter', r1.length > 5 && r1[0] === '1' && r1[1] === '2' && r1[r1.length - 1] === '3', JSON.stringify(r1));
    await page.locator('#editor-panel button.wrap-toggle').click();
    await sleep(300);
    const r2 = await rowsOf();
    await check('s13: without wrapping there is one row per line', r2.join(',') === '1,2,3', JSON.stringify(r2));
    await page.locator('#editor-panel button.lines-toggle').click();
    await check('s13: line number toggle hides the gutter', !(await page.locator('#editor-panel .gutter').isVisible()));

    // edit and save
    await ta.fill('saved by ui');
    await page.locator('#editor-panel button[title^="存檔"]').click();
    await waitFor(async () => fs.readFileSync(path.join(fx, 'note.txt'), 'utf8') === 'saved by ui', 5000, 'file saved');
    await sleepMs(2500);
    await check('s13: saving keeps the editor in sync', (await ta.inputValue()) === 'saved by ui' && await page.locator('#editor-panel .sync-ok').isVisible());

    // pick lines in the gutter to send with the next message; the selection
    // shows in the open conversation
    if (!(await clickSessionRow(page, 0))) throw new Error('s13: no session row');
    await page.waitForSelector('#composer textarea');
    await ta.fill('l1\nl2\nl3\nl4\nl5\nl6');
    await page.locator('#editor-panel button.lines-toggle').click();
    await page.waitForSelector('#editor-panel .gutter pre');
    const ln = (n, modifiers = []) => page.locator('#editor-panel .gutter-inner').click({ position: { x: 8, y: (n - 1) * 18 + 9 }, modifiers });
    const chip = async () => (await page.locator('.sel-chip .sel-text').textContent()) || '';
    await ln(2);
    await ln(4);
    await check('s13: a plain click selects only that line', (await chip()).includes('note.txt:4') && !(await chip()).includes('2'), await chip());
    await check('s13: the selected line is highlighted', (await page.locator('#editor-panel .sel-bar').count()) === 1);
    await ln(2);
    await ln(5, ['Shift']);
    await check('s13: shift-click selects the range', (await chip()).includes('note.txt:2-5'), await chip());
    await ln(1, ['Control']);
    await check('s13: ctrl-click adds a line', (await chip()).includes('note.txt:1-5'), await chip());
    await ln(3, ['Control']);
    await check('s13: chip shows the selection', (await page.locator('.sel-chip').innerText()).includes('note.txt:1-2,4-5'), await page.locator('.sel-chip').innerText());
    await page.locator('#editor-panel button.lines-toggle').click();
    // close
    page.once('dialog', (d) => d.accept());
    await page.locator('#editor-panel button.close').click();
    await waitFor(async () => !(await page.locator('#editor-panel').isVisible()), 3000, 'editor closes').catch(() => {});
    await check('s13: close button hides the editor', !(await page.locator('#editor-panel').isVisible()));
    await page.locator('#sidebar button[title^="返回"]').click();
    await check('s13: back hides the file list', !(await page.locator('.file-pane').isVisible()) && await page.locator('.agent-row').first().isVisible());
    // the selection is sent with the message
    if (!(await clickSessionRow(page, 0))) throw new Error('s13: no session row');
    await page.waitForSelector('#composer textarea');
    const reqP = page.waitForRequest((r) => r.method() === 'POST' && r.url().includes('/messages'));
    await page.locator('#composer textarea').fill('hello there');
    await page.locator('#composer button.send').click();
    const body = JSON.parse((await reqP).postData());
    await check('s13: message carries file and lines', /^\[selected: ".*\/fx-files\/note\.txt" line:1,2,4,5\]\nhello there$/.test(body.content), JSON.stringify(body.content));
    await waitFor(async () => !(await page.locator('.sel-chip').isVisible()), 5000, 'chip cleared');
    await check('s13: selection cleared after sending', !(await page.locator('.sel-chip').isVisible()));
  } finally {
    fs.rmSync(fx, { recursive: true, force: true });
  }
}

// ---- scenario 14: a huge file with line numbers and wrapping stays responsive
async function scenario14(page) {
  log('=== scenario 14: large file reload ===');
  const fx = path.join(WORK, 'fx-big');
  fs.rmSync(fx, { recursive: true, force: true });
  fs.mkdirSync(fx, { recursive: true });
  const mk = (tag) => Array.from({ length: 20000 }, (_, i) => 'line ' + i + ' ' + tag + ' lorem ipsum dolor sit amet consectetur adipiscing elit sed do eiusmod tempor').join('\n');
  fs.writeFileSync(path.join(fx, 'big.txt'), mk('first'));
  try {
    await page.goto(WEBUI_PROXY + '/');
    await page.evaluate(() => { localStorage.setItem('editorWrap', '1'); localStorage.setItem('editorLines', '1'); });
    await page.reload();
    await page.waitForSelector('.agent-row');
    await page.locator('.agent-row').first().click();
    await page.waitForSelector('.file-row');
    await page.locator('.file-row', { hasText: 'fx-big' }).locator('.file-name').click();
    await page.locator('.file-row', { hasText: 'big.txt' }).click();
    const ta = page.locator('#editor-panel textarea');
    await waitFor(async () => (await ta.inputValue()).includes('first'), 10000, 'big file opened');
    await sleep(1500);
    const t0 = Date.now();
    fs.writeFileSync(path.join(fx, 'big.txt'), mk('second'));
    await waitFor(async () => (await ta.inputValue()).includes('second'), 15000, 'big file reloaded');
    const ms = Date.now() - t0;
    await check('s14: external change of a 20000-line file shows quickly', ms < 6000, ms + 'ms');
    await page.evaluate(() => { localStorage.removeItem('editorWrap'); localStorage.removeItem('editorLines'); });
  } finally {
    fs.rmSync(fx, { recursive: true, force: true });
  }
}

// ---- scenario 15: streaming into a long markdown history does not freeze the page
function seedHeavySession(id, pages) {
  const dir = path.join(WORK, '.loam', 'sessions', id);
  fs.mkdirSync(dir, { recursive: true });
  const now = new Date().toISOString();
  const md = (i) => ['## Heading ' + i, ...Array.from({ length: 12 }, (_, j) => '- item **' + j + '** with `code` and [link](http://example.com/' + j + ')'), '```js', ...Array.from({ length: 15 }, (_, j) => 'const v' + j + ' = ' + j + ';'), '```', '| a | b |', '|---|---|', '| 1 | 2 |'].join('\n');
  for (let i = 0; i < pages; i++) {
    const page = { session_id: id, id: 'page-' + String(i).padStart(3, '0'), prev_page_id: i ? 'page-' + String(i - 1).padStart(3, '0') : '', created_at: now,
      messages: [{ role: 'user', content: [{ type: 'text', text: 'question ' + i }] }, { role: 'assistant', content: [{ type: 'text', text: md(i) }] }] };
    fs.writeFileSync(path.join(dir, page.id + '.json'), JSON.stringify(page));
  }
  const sess = { id, created_at: now, updated_at: now, messages: [], last_page: 'page-' + String(pages - 1).padStart(3, '0') };
  fs.writeFileSync(path.join(WORK, '.loam', 'sessions', id + '.json'), JSON.stringify(sess));
}
async function scenario15(page) {
  log('=== scenario 15: streaming with a long history ===');
  stopMock();
  startMock(40, 60, 6);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);
  const id = 'heavy-' + Date.now().toString(36);
  seedHeavySession(id, 60);
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  await page.locator('.session-row', { hasText: id }).click();
  await page.waitForSelector('#conversation .msg', { timeout: 10000 });
  const shown = await page.locator('#messages .msg').count();
  await sleep(1000);
  await page.evaluate(() => {
    window.__gaps = []; let last = performance.now();
    window.__hb = setInterval(() => { const now = performance.now(); window.__gaps.push(now - last - 10); last = now; }, 10);
  });
  await page.locator('#composer textarea').fill('go');
  await page.locator('#composer button.send').click();
  await waitFor(async () => !(await turnBusy(page)), 120000, 'turn done');
  const r = await page.evaluate(() => {
    clearInterval(window.__hb);
    const g = window.__gaps;
    return { worst: Math.round(Math.max(...g)), stalled: Math.round(g.filter(x => x > 30).reduce((a, b) => a + b, 0)) };
  });
  log(`s15: ${shown} messages shown, worst stall ${r.worst}ms, total stalled ${r.stalled}ms`);
  await check('s15: streaming does not freeze the page', shown >= 20 && r.stalled < 800, JSON.stringify({ shown, ...r }));
}

// ---- scenario 16: a refused request shows the error instead of hanging -----
async function scenario16(page) {
  log('=== scenario 16: provider refuses the request ===');
  stopMock();
  startMock(0, 0, 0, 400);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);
  const id = 'refused-' + Date.now().toString(36);
  seedSession(id, 'earlier question', 'earlier answer');
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  await page.locator('.session-row', { hasText: id }).click();
  await page.waitForSelector('#conversation .msg', { timeout: 10000 });
  await page.locator('#composer textarea').fill('this will be refused');
  await page.locator('#composer button.send').click();
  const errorMsg = () => page.locator('.msg.assistant', { hasText: '發生錯誤' });
  await waitFor(async () => (await errorMsg().count()) === 1, 15000, 'error message shown').catch(() => {});
  await check('s16: the error is shown as an assistant message', (await errorMsg().count()) === 1);
  const text = (await errorMsg().first().innerText().catch(() => '')) || '';
  await check('s16: the error says why', text.includes('refuses to run inference') || text.includes('400'), text);
  await check('s16: the user message is kept', (await page.locator('.msg.user', { hasText: 'this will be refused' }).count()) === 1);
  await check('s16: no longer waiting for an answer', !(await page.locator('.typing .dots').isVisible()) && !(await turnBusy(page)));
  await waitFor(async () => !(await page.locator('.session-row', { hasText: id }).locator('.working-dot').isVisible().catch(() => false)), 5000, 'working dot off').catch(() => {});
  await check('s16: the session is not marked working', !(await page.locator('.session-row', { hasText: id }).locator('.working-dot').isVisible()));
  // it was recorded like any answer, so it survives a reload
  await page.reload();
  await page.waitForSelector('.session-row', { timeout: 10000 });
  // the row now shows the session's summary instead of its id; it is the newest
  if (!(await clickSessionRow(page, 0))) throw new Error('s16: no session row');
  await page.waitForSelector('#conversation .msg', { timeout: 10000 });
  await waitFor(async () => (await errorMsg().count()) === 1, 10000, 'error after reload').catch(() => {});
  await check('s16: the error is still there after a reload', (await errorMsg().count()) === 1 && (await page.locator('.msg.user', { hasText: 'this will be refused' }).count()) === 1);
  stopMock();
  startMock(0);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);
}

// ---- scenario 9: stays at the bottom when switching sessions mid-turn -------
async function scenario9(page) {
  log('=== scenario 9: bottom while switching sessions mid-turn ===');
  stopMock();
  startMock(100, 400);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);
  const id = 'busy-' + Date.now().toString(36);
  seedSession(id, 'busy user message', Array.from({ length: 120 }, (_, i) => 'line ' + i).join('\n'));
  await sendMessage(id, 'continue scenario 9');
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s9: no session row');
  await page.waitForSelector('#conversation .msg', { timeout: 10000 });
  const gapOf = () => page.evaluate(() => {
    const el = $q('#messages');
    return el.scrollHeight - el.scrollTop - el.clientHeight;
  });
  let worst = 0;
  for (let i = 0; i < 6; i++) {
    await page.locator('.session-row').nth(1).click();
    await sleep(120 + i * 40);
    await page.locator('.session-row').nth(0).click();
    await sleep(500);
    const gap = await gapOf();
    worst = Math.max(worst, gap);
    log('s9: round ' + i + ' gap=' + gap);
  }
  await check('s9: at the bottom after switching back mid-turn', worst <= 40, `worst gap=${worst}`);
}

// ---- scenario 3: disconnect mid-turn (via proxy) --------------------------
async function scenario3(page) {
  log('=== scenario 3: disconnect mid-turn (proxy) ===');
  // long, slow reply so the turn is still in flight when we drop the proxy
  // (300 words x 100ms ~= 30s, far longer than the disconnect window). The
  // gateway keeps running, so the in-memory turn survives and the browser
  // restores the in-progress view from the state event on reconnect.
  stopMock();
  startMock(100, 300);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);

  const id = await createSession();
  // send the message first: dispatch triggers BeforeChat which persists the
  // (empty) session, so it appears in the list before the page loads and is
  // row 0 (newest). The slow mock keeps the turn in flight.
  await sendMessage(id, 'slow turn scenario 3');
  if (!(await waitSessionInList(id))) { await dumpDebug(page, 's3-nolist'); throw new Error('s3: session not in list'); }
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.agent-row');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) { await dumpDebug(page, 's3-norow'); throw new Error('s3: no session row'); }
  await page.waitForSelector('#conversation', { timeout: 10000 });
  // wait for the user message + streaming to appear (restored from the state
  // event, since the turn is in progress)
  await waitFor(async () => (await page.locator('#conversation .msg.user').count()) >= 1, 8000, 'user message shown');
  await check('s3: user message shown mid-turn', (await page.locator('#conversation .msg.user').count()) >= 1);
  // wait until a streaming assistant bubble is visible (turn in flight)
  await waitFor(async () => (await page.locator('#conversation .msg.assistant').count()) >= 1, 8000, 'streaming assistant bubble');
  log('s3: turn in flight, dropping the proxy');
  stopProxy();

  // live dot goes gray (disconnected)
  await waitFor(async () => (await page.locator('#conv-header .dot.live').count()) === 0, 8000, 'live dot gray after proxy drop');
  await check('s3: live dot gray after proxy drop', (await page.locator('#conv-header .dot.live').count()) === 0);

  // restore the proxy -> the browser reconnects (EventSource retry: 3000)
  await restartProxy();
  await waitFor(async () => (await page.locator('#conv-header .dot.live').count()) === 1, 15000, 'reconnect after proxy restore');
  await check('s3: live dot green after reconnect', (await page.locator('#conv-header .dot.live').count()) === 1);

  // the state event restores the in-progress view: user message + a streaming
  // assistant bubble with the partial text, and sending stays on
  await waitFor(async () => (await page.locator('#conversation .msg.assistant').count()) >= 1, 10000, 'streaming bubble restored');
  const userCount = await page.locator('#conversation .msg.user').count();
  const bubbleText = await page.locator('#conversation .msg.assistant .bubble').first().innerText().catch(() => '');
  log('s3: after reconnect user=' + userCount + ' bubbleText=' + JSON.stringify(bubbleText.slice(0, 60)));
  await check('s3: user message restored', userCount === 1, `user=${userCount}`);
  await check('s3: streaming bubble restored with partial text', bubbleText.length > 0, `len=${bubbleText.length}`);
  await check('s3: stop button shown (turn in progress)', (await turnBusy(page)) === true);

  // the turn keeps streaming after reconnect and eventually completes
  await waitFor(async () => (await turnBusy(page)) === false, 40000, 'turn completes after reconnect');
  await check('s3: turn completes after reconnect (send button back)', (await turnBusy(page)) === false);
  const finalText = await page.locator('#conversation .msg.assistant .bubble').last().innerText().catch(() => '');
  await check('s3: full reply rendered', finalText.length > bubbleText.length, `before=${bubbleText.length} after=${finalText.length}`);
}

// ---- scenario 21: provider timeouts and image limit on the provider page ---
async function scenario21(page) {
  log('=== scenario 21: provider settings ===');
  // saving rewrites the config file, which belongs to the repository
  const configPath = path.join(WORK, 'gateway.json');
  const original = fs.readFileSync(configPath, 'utf8');
  try {
    await providerTimeouts(page, configPath);
  } finally {
    fs.writeFileSync(configPath, original);
  }
}

async function providerTimeouts(page, configPath) {
  const savedTimeouts = () => {
    const p = JSON.parse(fs.readFileSync(configPath, 'utf8')).providers.mock;
    return { response: p.response_timeout, idle: p.idle_timeout, images: p.models.default.max_images };
  };
  const openMock = async () => {
    await page.goto(WEBUI_PROXY + '/');
    await page.locator('footer button[title="Providers"]').click();
    await page.locator('.item', { hasText: 'mock' }).locator('button[title="Provider 設定"]').click();
    await page.waitForSelector('#response-timeout', { timeout: 10000 });
  };
  await openMock();
  await check('s21: empty means the default', (await page.inputValue('#response-timeout')) === '' &&
    (await page.getAttribute('#response-timeout', 'placeholder')) === '預設 600' &&
    (await page.getAttribute('#idle-timeout', 'placeholder')) === '預設 300');
  const maxImages = page.getByLabel('最多送出圖片數');
  await check('s21: no image limit by default', (await maxImages.inputValue()) === '' && (await maxImages.getAttribute('placeholder')) === '不限');
  await page.fill('#response-timeout', '900');
  await page.fill('#idle-timeout', '120');
  await maxImages.fill('6');
  await page.locator('button.save').click();
  await waitFor(async () => savedTimeouts().response === 900, 5000, 'timeouts saved').catch(() => {});
  const saved = savedTimeouts();
  await check('s21: settings written to the config', saved.response === 900 && saved.idle === 120 && saved.images === 6, JSON.stringify(saved));
  await openMock();
  await check('s21: settings shown after a reload', (await page.inputValue('#response-timeout')) === '900' &&
    (await page.inputValue('#idle-timeout')) === '120' && (await maxImages.inputValue()) === '6');
  // back to the defaults, so the other scenarios run as before
  await page.fill('#response-timeout', '');
  await page.fill('#idle-timeout', '');
  await maxImages.fill('');
  await page.locator('button.save').click();
  await waitFor(async () => savedTimeouts().response === undefined, 5000, 'timeouts cleared').catch(() => {});
  const cleared = savedTimeouts();
  await check('s21: clearing removes them from the config', cleared.response === undefined && cleared.idle === undefined && cleared.images === undefined, JSON.stringify(cleared));
}

// ---- scenario 5: no duplicate streaming after a session switch ------------
// Regression test: SseClient used to install a new EventSource dispatch
// handler on every addEventListener, so switching sessions accumulated
// duplicates and each delta was applied N times (text shown N times).
// ---- scenario 17: interrupting a running turn -------------------------------
async function scenario17(page) {
  log('=== scenario 17: interrupt a running turn ===');
  stopMock();
  startMock(100, 300);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);

  const id = await createSession();
  await sendMessage(id, 'interrupt scenario 17');
  if (!(await waitSessionInList(id))) throw new Error('s17: session not in list');
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s17: no session row');
  await waitFor(async () => ((await page.locator('#conversation .msg.assistant .bubble').first().innerText().catch(() => '')) || '').length > 10, 15000, 'streaming started');
  await check('s17: stop button shown while the turn runs', await turnBusy(page));

  await page.locator('#composer button.stop').click();
  await waitFor(async () => !(await turnBusy(page)), 10000, 'turn interrupted').catch(() => {});
  await check('s17: turn ends after stop', !(await turnBusy(page)));
  const last = async () => (await page.locator('#conversation .msg.assistant .bubble').last().innerText().catch(() => '')) || '';
  await check('s17: the turn ends with the interrupted reply', (await last()).includes('使用者中斷'), await last());
  await check('s17: send button back', (await page.locator('#composer button.send').count()) === 1);

  // the interrupted turn is recorded
  await page.reload();
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s17: no session row after reload');
  await waitFor(async () => (await last()).includes('使用者中斷'), 10000, 'interrupted reply after reload').catch(() => {});
  await check('s17: interrupted reply still there after a reload', (await last()).includes('使用者中斷'), await last());
}

// ---- scenario 18: inserting a message into a running turn -------------------
async function scenario18(page) {
  log('=== scenario 18: insert into a running turn ===');
  stopMock();
  startMock(100, 0, 0, 0, true); // the tool call comes after 1.5s
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);

  const id = await createSession();
  await sendMessage(id, 'warmup scenario 18');
  if (!(await waitSessionInList(id))) throw new Error('s18: session not in list');
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s18: no session row');
  await waitFor(async () => !(await turnBusy(page)), 15000, 'warmup turn done');

  // a turn whose first step calls a tool
  await page.fill('#composer textarea', 'insert scenario 18');
  await page.locator('#composer button.send').click();
  await waitFor(async () => await turnBusy(page), 5000, 'turn started');
  await check('s18: insert button shown while the turn runs', (await page.locator('#composer button.insert').count()) === 1);
  await page.fill('#composer textarea', 'look at this too');
  await page.locator('#composer button.insert').click();
  await waitFor(async () => (await page.locator('#conversation .msg.pending').count()) === 1, 3000, 'pending shown').catch(() => {});
  await check('s18: the inserted message waits at the bottom', (await page.locator('#conversation .msg.pending').count()) === 1);

  await waitFor(async () => !(await turnBusy(page)), 20000, 'turn done').catch(() => {});
  const users = await page.locator('#conversation .msg.user .bubble').allInnerTexts();
  const last = (await page.locator('#conversation .msg.assistant .bubble').last().innerText().catch(() => '')) || '';
  await check('s18: the model got the message after the tool result', last.includes('inserted after tool: look at this too'), last);
  await check('s18: the message shows in the turn', users[users.length - 1] === 'look at this too', JSON.stringify(users.slice(-2)));
  await check('s18: nothing left waiting', (await page.locator('#conversation .msg.pending').count()) === 0);
}

// ---- scenario 19: streamed thinking in its panel ----------------------------
async function scenario19(page) {
  log('=== scenario 19: thinking panel ===');
  stopMock();
  startMock(100, 0, 0, 0, false, 30); // 3s of thinking before the reply
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);

  const id = await createSession();
  await sendMessage(id, 'warmup scenario 19');
  if (!(await waitSessionInList(id))) throw new Error('s19: session not in list');
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s19: no session row');
  await waitFor(async () => !(await turnBusy(page)), 15000, 'warmup turn done');

  const chips = () => page.locator('#conversation .tool-tag.thinking');
  const before = await chips().count();
  const panel = page.locator('#thinking-panel');
  const body = () => page.locator('#thinking-panel .body').innerText().catch(() => '');
  await page.fill('#composer textarea', 'think scenario 19');
  await page.locator('#composer button.send').click();
  await waitFor(async () => (await chips().count()) > before, 5000, 'thinking chip shown').catch(() => {});
  await check('s19: a thinking chip shows while the model thinks', (await chips().count()) > before);
  await chips().last().click();
  await check('s19: the chip opens the thinking panel', await panel.isVisible());
  await check('s19: the panel says it is thinking', (await page.locator('#thinking-panel .status').innerText()) === '思考中…');
  const early = await body();
  await sleep(800);
  const later = await body();
  await check('s19: thinking streams into the panel', later.length > early.length && later.startsWith(early), `early=${early.length} later=${later.length}`);

  await waitFor(async () => !(await turnBusy(page)), 15000, 'turn done').catch(() => {});
  await check('s19: the panel stays open after the turn ends', await panel.isVisible());
  await check('s19: the panel shows the whole thinking', (await body()).trim().endsWith('thought29'), await body());
  await check('s19: the panel says it is done', (await page.locator('#thinking-panel .status').innerText()) === '完成');

  // recorded thinking comes back with the history
  await page.keyboard.press('Escape');
  await check('s19: Esc closes the panel', !(await panel.isVisible()));
  await page.reload();
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s19: no session row after reload');
  await waitFor(async () => (await chips().count()) > before, 10000, 'chip after reload').catch(() => {});
  await chips().last().click();
  await detailsLoaded(page);
  await check('s19: recorded thinking shows after a reload', (await body()).includes('thought0 thought1'), await body());
  await chips().last().click();
  await check('s19: clicking the chip again closes the panel', !(await panel.isVisible()));
}

// ---- scenario 20: a chain of steps in one row, stepped through in order ------
async function scenario20(page) {
  log('=== scenario 20: tool chain row and panel stepping ===');
  const id = 'chain-' + Date.now().toString(36);
  seedChainSession(id);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s20: no session row');
  await page.waitForSelector('#conversation .tool-tag', { timeout: 10000 });

  const tags = page.locator('#conversation .tool-tag');
  const labels = (await tags.allInnerTexts()).map((t) => t.replace(/\s+/g, ' ').trim());
  await check('s20: the chain\'s tags in order', JSON.stringify(labels) === JSON.stringify(['💭', '🔧 exec', '💭', '🔧 exec', '🔧 exec']), JSON.stringify(labels));
  const ys = [];
  for (let i = 0; i < (await tags.count()); i++) ys.push(Math.round((await tags.nth(i).boundingBox()).y));
  await check('s20: the chain takes one row', new Set(ys).size === 1, JSON.stringify(ys));
  await check('s20: the chain is one message', (await page.locator('#conversation .msg.assistant .tools:not([hidden])').count()) === 1);

  const toolPanel = page.locator('#tool-panel');
  const thinkPanel = page.locator('#thinking-panel');
  const body = () => page.locator('#thinking-panel .body').innerText().catch(() => '');
  const toolText = () => page.locator('#tool-panel .inner').innerText().catch(() => '');
  await tags.nth(0).click();
  await detailsLoaded(page);
  await check('s20: the first thinking opens', (await thinkPanel.isVisible()) && (await body()) === 'first plan', await body());
  await check('s20: nothing before the first detail', await page.locator('#thinking-panel button[title="上一個"]').isDisabled());
  await page.locator('#thinking-panel button[title="下一個"]').click();
  await detailsLoaded(page);
  await check('s20: next goes from thinking to its tool', (await toolPanel.isVisible()) && !(await thinkPanel.isVisible()) && (await toolText()).includes('one'), await toolText());
  await page.locator('#tool-panel button[title="下一個"]').click();
  await detailsLoaded(page);
  await check('s20: next goes from a tool to the next thinking', (await thinkPanel.isVisible()) && (await body()) === 'second plan', await body());
  await page.locator('#thinking-panel button[title="上一個"]').click();
  await check('s20: previous goes back to the tool', (await toolPanel.isVisible()) && (await toolText()).includes('out one'), await toolText());
  await tags.nth(4).click();
  await check('s20: nothing after the last detail', await page.locator('#tool-panel button[title="下一個"]').isDisabled());
  await page.keyboard.press('Escape');

  // swapping the panels keeps the conversation where it is
  const top = () => page.evaluate(() => window.$q('#messages').scrollTop);
  await tags.nth(0).click();
  await sleep(200);
  const before = await top();
  for (const i of [1, 2, 3]) {
    await tags.nth(i).click();
    await sleep(200);
  }
  await page.locator('#tool-panel button[title="上一個"]').click();
  await sleep(200);
  await check('s20: swapping thinking and tool panels does not scroll the conversation', (await top()) === before, `before=${before} after=${await top()}`);
  await page.keyboard.press('Escape');
}

async function scenario5(page) {
  log('=== scenario 5: no duplicate streaming after session switch ===');
  // slow mock so the turn is in flight while we switch sessions
  stopMock();
  startMock(100, 300);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);

  const id = await createSession();
  await sendMessage(id, 'switch scenario 5');
  if (!(await waitSessionInList(id))) { await dumpDebug(page, 's5-nolist'); throw new Error('s5: session not in list'); }
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.agent-row');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) { await dumpDebug(page, 's5-norow'); throw new Error('s5: no session row'); }
  // wait for streaming to be visible and a few words to have arrived
  await waitFor(async () => {
    const t = await page.locator('#conversation .msg.assistant .bubble').first().innerText().catch(() => '');
    return t.includes('word10');
  }, 10000, 'streaming with word10');

  // switch to another session (row 1) and back (row 0) mid-stream. The send
  // button is the switch signal: it is disabled while viewing the in-flight
  // session A, and becomes enabled when viewing a non-working session.
  log('s5: switching away and back mid-stream');
  await page.locator('.session-row').nth(1).click();
  await waitFor(async () => (await turnBusy(page)) === false, 8000, 'switched away (send enabled)');
  await sleep(500);
  await page.locator('.session-row').nth(0).click();
  await waitFor(async () => (await turnBusy(page)) === true, 8000, 'switched back (send disabled)');

  // wait for the turn to complete, then the reply must appear exactly once
  await waitFor(async () => (await turnBusy(page)) === false, 40000, 'turn completes');
  const finalText = (await page.locator('#conversation .msg.assistant .bubble').last().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
  const expected = Array.from({ length: 300 }, (_, i) => 'word' + i).join(' ');
  log('s5: final len=' + finalText.length + ' expected len=' + expected.length);
  await check('s5: reply not duplicated after session switch', finalText === expected, `len=${finalText.length} expected=${expected.length}`);
}

// ---- scenario 6: live user message via the "message" SSE event -----------
// Regression test: selecting a session fires a burst of #sendListen POSTs
// (one per newly-subscribed event name). Without debouncing they could arrive
// out of order and drop the {id}:message subscription, so a message sent from
// the UI would not show until the turn's done-refresh.
async function scenario6(page) {
  log('=== scenario 6: live user message via message event ===');
  stopMock();
  startMock(100, 100); // slow enough that the turn is in flight while we check
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);

  const id = await createSession();
  // send one message via the API so the session is persisted and listed;
  // wait for that turn to finish so the UI send below starts a fresh turn
  await sendMessage(id, 'warmup scenario 6');
  await waitFor(async () => {
    const r = await api('GET', `/api/agents/${AGENT}/sessions/${id}/history`);
    const msgs = (r.json.pages || []).flatMap((p) => p.messages);
    return msgs.some((m) => m.role === 'assistant');
  }, 15000, 'warmup turn done');
  if (!(await waitSessionInList(id))) { await dumpDebug(page, 's6-nolist'); throw new Error('s6: session not in list'); }
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.agent-row');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) { await dumpDebug(page, 's6-norow'); throw new Error('s6: no session row'); }
  await page.waitForSelector('#conversation', { timeout: 10000 });

  // send from the UI composer; the user bubble must appear via the live
  // "message" event while the turn is still in flight (send disabled)
  const text = 'live message scenario 6';
  await page.locator('#composer textarea').fill(text);
  await page.locator('#composer button.send').click();

  await waitFor(async () => {
    const t = await page.locator('#conversation .msg.user').last().innerText().catch(() => '');
    return t.includes(text);
  }, 8000, 'live user message shown');
  const userText = await page.locator('#conversation .msg.user').last().innerText().catch(() => '');
  const sendDisabled = await turnBusy(page);
  log('s6: userText=' + JSON.stringify(userText.slice(0, 40)) + ' sendDisabled=' + sendDisabled);
  await check('s6: live user message content shown', userText.includes(text), `text=${JSON.stringify(userText.slice(0, 40))}`);
  await check('s6: shown while turn in flight (live event, not done-refresh)', sendDisabled === true, `sendDisabled=${sendDisabled}`);

  // let the turn finish so later scenarios start clean
  await waitFor(async () => (await turnBusy(page)) === false, 40000, 'turn completes');
}

// ---- scenario 7: no flicker when a turn finishes ---------------------------
// The streamed turn must be replaced by the recorded one in a single step: the
// number of messages and the last reply's length never shrink while the turn
// completes.
async function scenario7(page) {
  log('=== scenario 7: no flicker at turn completion ===');
  stopMock();
  startMock(100, 60);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);

  const id = await createSession();
  await sendMessage(id, 'warmup scenario 7');
  await waitFor(async () => {
    const r = await api('GET', `/api/agents/${AGENT}/sessions/${id}/history`);
    return (r.json.pages || []).flatMap((p) => p.messages).some((m) => m.role === 'assistant');
  }, 30000, 'warmup turn recorded');
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) throw new Error('s7: no session row');
  await waitFor(async () => (await page.locator('#conversation .msg').count()) >= 2, 10000, 'session history shown');

  await page.evaluate(() => {
    const root = $q('#conversation').shadowRoot;
    window.__samples = [];
    // sampling starts once the new turn's streaming bubble exists
    const base = root.querySelectorAll('.msg').length;
    let armed = false;
    const sample = () => {
      const msgs = root.querySelectorAll('.msg');
      if (!armed && msgs.length < base + 2) return;
      armed = true;
      const last = [...root.querySelectorAll('.msg.assistant .bubble')].pop();
      window.__samples.push({ n: msgs.length, len: last ? last.innerText.length : 0 });
    };
    new MutationObserver(sample).observe(root, { childList: true, subtree: true, characterData: true });
  });
  await page.fill('#composer textarea', 'flicker scenario 7');
  await page.locator('#composer button.send').click();
  await waitFor(async () => (await turnBusy(page)) === true, 10000, 'turn started');
  await waitFor(async () => (await turnBusy(page)) === false, 40000, 'turn completes');
  await sleep(500);
  const samples = await page.evaluate(() => window.__samples);
  let shrank = null;
  for (let i = 1; i < samples.length; i++) {
    if (samples[i].n < samples[i - 1].n || samples[i].len < samples[i - 1].len) { shrank = { i, prev: samples[i - 1], cur: samples[i] }; break; }
  }
  await check('s7: content never shrinks while the turn completes', samples.length > 2 && !shrank, shrank ? JSON.stringify(shrank) : `samples=${samples.length}`);
}

// ---- scenario 4: delete selected session ----------------------------------
async function scenario4(page) {
  log('=== scenario 4: delete selected session ===');
  const id = await createSession();
  await page.goto(WEBUI_PROXY + '/');
  await page.waitForSelector('.agent-row');
  await page.waitForSelector('.session-row', { timeout: 10000 });
  if (!(await clickSessionRow(page, 0))) { await dumpDebug(page, 's4-norow'); throw new Error('s4: no session row'); }
  await page.waitForSelector('#conversation', { timeout: 10000 });
  await check('s4: session selected (conversation shown)', await page.locator('#conversation').isVisible());
  const beforeCount = await page.locator('.session-row').count();

  // delete via the UI button (auto-accepts confirm())
  page.once('dialog', (d) => d.accept());
  await page.locator('.session-row .delete-btn').first().click();
  // back to the un-subscribed state: conversation hidden, agent info shown
  await waitFor(async () => !(await page.locator('#conversation').isVisible()), 8000, 'conversation hidden after delete');
  await check('s4: back to un-subscribed state (conversation hidden)', !(await page.locator('#conversation').isVisible()));
  // session gone from the list (count drops by one)
  await waitFor(async () => (await page.locator('.session-row').count()) === beforeCount - 1, 8000, 'session removed from list');
  await check('s4: session removed from list', (await page.locator('.session-row').count()) === beforeCount - 1, `before=${beforeCount} after=${await page.locator('.session-row').count()}`);
  // backend confirms deletion
  const r = await api('GET', `/api/agents/${AGENT}/sessions/${id}/history`);
  await check('s4: session deleted on backend', r.status === 404 || (r.json && (r.json.pages || []).length === 0), `status=${r.status}`);
}

(async () => {
  fs.rmSync(path.join(WORK, '.loam'), { recursive: true, force: true });
  startMock(0);
  await waitHttp(`http://127.0.0.1:${MOCK_PORT}/v1/models`, 5000);
  startGateway();
  if (!(await waitHttp(WEBUI + `/api/agents/${AGENT}`, 20000))) throw new Error('gateway did not start');
  startProxy();
  if (!(await waitHttp(WEBUI_PROXY + `/api/agents/${AGENT}`, 10000))) throw new Error('proxy did not start');

  const browser = await firefox.launch({ headless: true });
  try {
    const ctx = await browser.newContext();
    // querySelector and querySelectorAll that also look inside the
    // components' shadow roots
    await ctx.addInitScript(() => {
      const all = (root, sel, out) => {
        out.push(...root.querySelectorAll(sel));
        for (const el of root.querySelectorAll('*')) if (el.shadowRoot) all(el.shadowRoot, sel, out);
        return out;
      };
      window.$qa = (sel) => all(document, sel, []);
      window.$q = (sel) => window.$qa(sel)[0] || null;
    });
    const page = await ctx.newPage();
    page.on('console', (m) => { if (m.type() === 'error') log('[page-console-error]', m.text()); });
    page.on('pageerror', (e) => log('[page-error]', e.message));

    await scenario1(page);
    await scenario2(page);
    await scenario8(page);
    await scenario9(page);
    await scenario10(page);
    await scenario11(page);
    await scenario12(page);
    await scenario13(page);
    await scenario14(page);
    await scenario15(page);
    await scenario16(page);
    await scenario3(page);
    await scenario17(page);
    await scenario18(page);
    await scenario19(page);
    await scenario20(page);
    await scenario21(page);
    await scenario5(page);
    await scenario6(page);
    await scenario7(page);
    await scenario4(page);
  } finally {
    await browser.close();
    stopProxy();
    stopGateway();
    stopMock();
  }

  const failed = results.filter((r) => !r.ok);
  log('=================================');
  log(`TOTAL ${results.length}, PASS ${results.length - failed.length}, FAIL ${failed.length}`);
  for (const r of results) log((r.ok ? '  PASS' : '  FAIL') + '  ' + r.name + (r.detail ? '  :: ' + r.detail : ''));
  process.exit(failed.length ? 1 : 0);
})().catch((e) => {
  log('FATAL', e && e.stack ? e.stack : e);
  stopProxy();
  stopGateway();
  stopMock();
  process.exit(2);
});
