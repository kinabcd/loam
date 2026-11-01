# Web UI Plugin

`plugins/webui` 是一個 `gateway.Plugin`，在 `:7381` 提供一個 Web UI：內嵌的靜態頁面（Alpine.js，不使用 CDN）＋ REST API ＋ SSE 通知。

畫面分左右兩欄：左邊是 Agent 與 Session 的列表（一行 Agent 跟著多行屬於該 Agent 的 Session）；右邊依選取顯示 Agent 基本資訊（model、context window、建立新 Session 按鈕）或該 Session 的對話紀錄（可發送新訊息、stream 輸出、tool 執行紀錄以標籤顯示、點擊展開輸入參數與輸出）。

對話紀錄由 webui 顯示 session plugin 記錄的 pages（`plugins/session`），而非直接顯示 session 內容——原始 session 會壓縮，對話會消失。

## 1. 掛進 gateway 的 hook

- `HookGatewayStart`：啟動 HTTP server（`net.Listen` 在 `:7381`），ctx 結束時 `Shutdown`。
- `HookSessionAgentBuilt`：把一個 stream agent plugin 注入該 session 的 agent，讓它的執行事件透過 SSE 推給前端；同時記錄該 agent 的 tool emoji 供 history 渲染。
- `HookSessionUpdate`：session 的已存資料變動（回合存檔、摘要更新）時，經全域事件流通知前端重新載入列表。

## 2. REST API

| Method | Path | 說明 |
|---|---|---|
| `GET` | `/api/agents` | 所有 agent 及其 session 列表（id、updated_at、summary、message_count） |
| `GET` | `/api/agents/{name}` | 單一 agent 的資訊（model、context_window、max_steps、workspace） |
| `GET` | `/api/agents/{name}/sessions/{id}/history` | 對話紀錄，游標分頁（見下） |
| `POST` | `/api/agents/{name}/sessions` | 建立新 session，回傳 `{id}` |
| `PUT` | `/api/agents/{name}/sessions/{id}/summary` | 修改 session 摘要 `{summary}`，回 204；空字串表示讓它在下一輪重新產生 |
| `DELETE` | `/api/agents/{name}/sessions/{id}` | 刪除 session（歷史、頁面、摘要）；回 204，該 session 正在工作時回 409 |
| `POST` | `/api/agents/{name}/sessions/{id}/messages` | 發送訊息 `{content}`，走 gateway 內部訊息路徑（空 ChannelName、Target=session ID），立即回 202，結果經 SSE 流回 |

### 2.1 history 分頁

`GET .../history?before=<pageID>&limit=<n>`：

- `limit` 以 step 數計算，預設 30（上限 200）；回傳 `{pages: [...], has_more: bool}`，pages 依時間由舊到新。
- 整頁回傳：從最新頁往前收，收滿 `limit` 個 step 為止，所以實際 step 數可能略超 `limit`。
- 不帶 `before` 時從最新頁往前收；帶 `before` 時從該頁的前一頁往前收（`before` 未知回 404）。
- 前端先載入最新一批，使用者往上滑動時以 `before=<最舊頁 ID>` 取更早的頁並 prepend。

## 3. SSE

`GET /api/sessions/{id}/events`：所有 agent 的 session 共用一個 hub（以 session ID 為 key）。事件：

| 事件 | data | 說明 |
|---|---|---|
| `connected` | `{}` | 連線建立 |
| `state` | `{user, steps: [{text, tools}]}` | 訂閱時若該 session 有進行中的回合，作為 `connected` 後第一個事件送目前狀態（step 順序：step 文字、step tools） |
| `message` | `{content}` | 使用者訊息進入該 session（由 stream plugin 的 `HookBeforeChat` 轉發，涵蓋所有 channel） |
| `delta` | `{step, text}` | 文字增量（stream 輸出） |
| `step` | `{number, text}` | 一個 step 完成 |
| `tool_call` | `{step, id, name, emoji, input}` | tool 開始執行 |
| `tool_result` | `{step, id, name, output, is_error}` | tool 執行完成 |
| `done` | `{}` | 整個回答完成（前端此時重新拉取 history） |

每 15 秒送一個 keep-alive 註解行。訂閱者緩衝滿時該事件被丟棄（不阻塞 publisher）。

進行中的回合狀態（`state` 事件的來源）存在 hub 的記憶體中：`HookBeforeChat` 時建立、`HookAfterChat` 時清除，因此 gateway 重啟後不會保留。

`GET /api/events`：全域事件流（不分 session），用來即時更新左側列表。事件：

| 事件 | data | 說明 |
|---|---|---|
| `connected` | `{}` | 連線建立（前端此時重新載入列表） |
| `working` | `{session, working}` | 某個 session 開始／結束回合 |
| `session` | `{session}` | 某個 session 的已存資料有變動（回合存檔、摘要更新；來自 gateway 的 `HookSessionUpdate`） |

## 4. 對話紀錄渲染

`renderMessages` 把 provider messages 轉成前端顯示的形狀：

- user message → 文字 block。
- assistant message → 文字 ＋ tool calls（每個 tool call 是一個標籤：emoji ＋ name，點擊展開 input／output）。
- tool-result message → 折併進對應的 tool call（以 tool call ID 對照）；output 以 `error: ` 開頭時標記為錯誤。
- 壓縮摘要不寫入 pages，因此也不會顯示。

## 5. 檔案配置

```
plugins/webui/
  plugin.go     // gateway.Plugin：SSE hub、HookGatewayStart、HookSessionAgentBuilt、HookSessionUpdate、stream agent plugin
  server.go     // REST + SSE handlers、renderMessages
  embed.go      // go:embed web/*
  web/
    index.html  // 頁面結構（Alpine.js）
    style.css   // 樣式
    app.js      // 前端邏輯
    alpine.min.js // 內嵌的 Alpine.js（不使用 CDN）
    marked.min.js // 內嵌的 marked（Markdown 解析）
    purify.min.js // 內嵌的 DOMPurify（HTML 消毒）
```

第三方檔案皆為原樣複製，不使用 CDN：

| 檔案 | 版本 | 來源 |
|------|------|------|
| `alpine.min.js` | 3.17.5（npm 套件的 `dist/cdn.min.js`） | https://github.com/alpinejs/alpine |
| `marked.min.js` | 18.1.2（npm 套件的 `lib/marked.umd.js`） | https://github.com/markedjs/marked |
| `purify.min.js` | 3.4.17（npm 套件的 `dist/purify.min.js`） | https://github.com/cure53/DOMPurify |
