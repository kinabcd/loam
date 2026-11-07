// Reverse proxy for the webui browser test. Forwards all requests to the
// gateway on 7381. Stopping this process drops the browser's SSE connection
// (simulating a network disconnect) without killing the gateway or its
// in-memory turn state.
const http = require('http');

const PORT = 7382;
const TARGET_HOST = '127.0.0.1';
const TARGET_PORT = 7381;

const server = http.createServer((req, res) => {
  const opts = {
    hostname: TARGET_HOST,
    port: TARGET_PORT,
    path: req.url,
    method: req.method,
    headers: { ...req.headers, host: `${TARGET_HOST}:${TARGET_PORT}` },
  };
  const proxyReq = http.request(opts, (proxyRes) => {
    res.writeHead(proxyRes.statusCode, proxyRes.headers);
    proxyRes.pipe(res);
    // when the upstream (gateway) closes the response, close the downstream
    // (browser) connection too, so the browser's EventSource sees the drop
    // and reconnects
    proxyRes.on('close', () => {
      if (!res.writableEnded) res.destroy();
    });
    proxyRes.on('error', () => {
      if (!res.writableEnded) res.destroy();
    });
  });
  proxyReq.on('error', (e) => {
    if (!res.headersSent) {
      res.writeHead(502, { 'Content-Type': 'text/plain' });
    }
    res.end('Bad Gateway: ' + e.message);
  });
  req.on('error', () => proxyReq.destroy());
  req.pipe(proxyReq);
});

server.listen(PORT, '127.0.0.1', () => {
  console.log('proxy listening on ' + PORT + ' -> ' + TARGET_HOST + ':' + TARGET_PORT);
});
