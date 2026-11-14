# Web UI Plugin

`plugins/webui` 是一個 `gateway.Plugin`，在 `:7381` 提供一個 Web UI：內嵌的靜態頁面（Alpine.js，不使用 CDN）＋ REST API ＋ SSE 通知。

畫面分左右兩欄：左邊是 Agent 與 Session 的列表（一行 Agent 跟著多行屬於該 Agent 的 Session）；右邊依選取顯示 Agent 設定（model 選單、max steps、workspace、LoamPath 可修改並儲存回 `gateway.json`，context window 顯示所選 model 的值；建立新 Session 按鈕）或該 Session 的對話紀錄（可發送新訊息、stream 輸出、tool 執行紀錄以標籤顯示，點擊後在右側面板顯示輸入參數與輸出）。

對話紀錄由 webui 顯示 session plugin 記錄的 pages（`plugins/session`），而非直接顯示 session 內容——原始 session 會壓縮，對話會消失。

## 1. 掛進 gateway 的 hook

- `HookGatewayStart`：啟動 HTTP server（`net.Listen` 在 `:7381`），ctx 結束時 `Shutdown`。
- `HookSessionAgentBuilt`：把一個 stream agent plugin 注入該 session 的 agent，讓它的執行事件透過 SSE 推給前端；同時記錄該 agent 的 tool emoji 供 history 渲染。
- `HookSessionUpdate`：session 的已存資料變動（回合存檔、摘要更新、刪除）時，推送最新的 session 列表（`sessions` 事件）。

## 2. REST API

| Method | Path | 說明 |
|---|---|---|
| `GET` | `/api/agents/{name}` | 單一 agent 的資訊：執行中的設定、`config`（`gateway.json` 中的設定）、`models`（可選的 model）、預設值 |
| `PUT` | `/api/agents/{name}/config` | 修改 agent 設定 `{model, max_steps, workspace, loam_path}`（數字 0、字串空表示預設）並寫回 `gateway.json`，回傳更新後的資訊；設定無效回 400；agent 會以新設定重建（見 `gateway/README.md`） |
| `GET` | `/api/agents/{name}/sessions/{id}/history` | 對話紀錄，游標分頁（見下） |
| `POST` | `/api/agents/{name}/sessions` | 建立新 session，回傳 `{id}` |
| `PUT` | `/api/agents/{name}/sessions/{id}/summary` | 修改 session 摘要 `{summary}`，回 204；空字串表示讓它在下一輪重新產生 |
| `DELETE` | `/api/agents/{name}/sessions/{id}` | 刪除 session（歷史、頁面、摘要）；回 204，該 session 正在工作時回 409 |
| `POST` | `/api/agents/{name}/sessions/{id}/messages` | 發送訊息 `{content}`，走 gateway 內部訊息路徑（空 ChannelName、Target=session ID），立即回 202，結果經 SSE 流回 |
| `GET` | `/api/agents/{name}/files?path=` | 列出 workspace 內的目錄（目錄在前，依名稱排序），`path` 為相對於 workspace 的路徑，空表示根目錄 |
| `GET` | `/api/agents/{name}/file?path=` | 讀文字檔，回 `{content, version, abs}`；二進位檔回 415，超過 2MB 回 413 |
| `GET` | `/api/agents/{name}/file/version?path=` | 只回檔案目前的 `{version}`（修改時間與大小），給前端偵測檔案是否被改動 |
| `PUT` | `/api/agents/{name}/file?path=` | 覆寫既有的文字檔 `{content}`，回新的 `{version}`；檔案不存在回 404 |

檔案 API 只能存取該 agent 的 workspace：`..` 與指向 workspace 外的 symlink 都會被拒絕（以 `os.Root` 實作）。

### 2.1 history 分頁

`GET .../history?before=<pageID>&limit=<n>`：

- `limit` 以 step 數計算，預設 30（上限 200）；回傳 `{pages: [...], has_more: bool}`，pages 依時間由舊到新。
- 整頁回傳：從最新頁往前收，收滿 `limit` 個 step 為止，所以實際 step 數可能略超 `limit`。
- 不帶 `before` 時從最新頁往前收；帶 `before` 時從該頁的前一頁往前收（`before` 未知回 404）。
- 前端先載入最新一批，使用者往上滑動時以 `before=<最舊頁 ID>` 取更早的頁並 prepend。

## 3. SSE

`GET /api/stream`：單一多工連線，所有 agent 的 session 共用一個 hub（以事件名為 key）。連線先收到 `id` 事件（連線 ID），前端再以 `POST /api/stream`（body `{id, seq, names}`）訂閱要收的事件名；同一條連線的請求以遞增的 `seq` 編號，server 忽略不比已接受的最新一個新的請求，避免晚到的舊請求蓋掉新請求；連線只收訂閱的事件（全域事件 `sessions` 連線一建立就會收到，不必等訂閱；`POST` 的 names 最多 64 個、每個最長 256 字元，超過或缺少 `seq` 回 400，未知連線 ID 回 404，前端失敗時會重試）。一個 session 的所有事件共用事件名 `session:{agent}/{id}`（子項目見下），全域事件用原名；前端訂閱的事件名就是它註冊的 listener 事件名，不需要另外設定。每個事件都是預設的 `message` 事件，data 為 `{"event": 事件名, "data": payload}`，前端只需一個 `onmessage` 處理、依事件名分派（下表的「payload」欄是 `data`）。事件：

| 事件 | payload | 說明 |
|---|---|---|
| `id` | 連線 ID（字串） | 連線建立時第一個事件，前端用它訂閱 session |
| `sessions` | `[{name, sessions: [{id, updated_at, summary, message_count, working}]}]` | 全域：所有 agent 及其 session 列表（側欄的唯一資料來源）。連線建立後立刻送一次；之後 session 開始／結束回合或已存資料變動（回合存檔、摘要更新、刪除）時再送，50ms 內的多次變動合併為一次 |
| `session:{agent}/{id}` | `{type, ...}` | 該 session 的所有事件共用這一個事件名，以 `type` 區分子項目（下表）。訂閱後 server 先送 `turn`、再送 `history` |

`session:{agent}/{id}` 的子項目：

| type | 欄位 | 說明 |
|---|---|---|
| `history` | `{pages, has_more}` | 最近的 pages（step 數上限同 history API），訂閱後 server 主動送一次。有回合進行中時是「該回合開始時」的歷史，不含進行中的回合；更早的 pages 以 history API 的 `before` 取得 |
| `turn` | `{turn}` | 目前進行中的回合 `{id, messages, answered}`，沒有則為 `null`。`messages` 依序含該回合至今的所有訊息（user 與 assistant 可交錯，`{role, text, tool_calls}`），訂閱時與回合開始時送出 |
| `delta` | `{turn, index, role, text}` | 第 `index` 則訊息的文字增量；`role` 為 `assistant`（streaming 輸出）或 `user`。`index` 等於目前訊息數時表示新訊息 |
| `tool-call` | `{turn, index, tool}` | 第 `index` 則 assistant 訊息開始執行 tool，`tool` 為 `{id, name, emoji, input, output, is_error}` |
| `tool-result` | `{turn, index, id, output, is_error}` | tool 執行完成 |
| `answer` | `{turn}` | 模型已回答完（前端停止輸入中指示） |
| `turn-done` | `{turn, messages}` | 回合結束。`messages` 是該回合存檔的內容（user 訊息加上模型的所有往返），以與 history API 相同的 `renderMessages` 渲染；前端直接併入 history，不需重拉 |

每 15 秒送一個 keep-alive 註解行。訂閱者緩衝滿時（不阻塞 publisher）server 直接關閉該連線，由瀏覽器重連後重新取得完整內容。

連線斷開時瀏覽器會自動重連（SSE 內建，`retry: 3000` 指定 3 秒後重試）；若瀏覽器放棄重連（`readyState` 變為 `CLOSED`），前端在 `onerror` 中 5 秒後手動重建 EventSource。每次連線（含重連與切換 session）都視為全新連線、完整重發：server 先送 `sessions`，前端訂閱 session 後 server 依序送 `turn` 與 `history`，`turn` 還原進行中的回合、`history` 還原歷史，不需另外呼叫 history API（它只用來載入更早的 pages）。

進行中的回合存在 hub 的記憶體中：`HookBeforeChat` 時建立、`HookAfterChat` 時清除，因此 gateway 重啟後不會保留。回合開始時 hub 記下該 session 已存檔的歷史終點（page 與訊息數），`history` 以此為界，所以回合不會同時出現在 `history` 與 `turn`；訂閱期間若有回合開始或結束，server 會重新取得 `turn` 與 `history`。

## 4. 對話紀錄渲染

`renderMessages` 把 provider messages 轉成前端顯示的形狀：

- user message → 文字 block。
- assistant message → 文字 ＋ tool calls（每個 tool call 是一個標籤：emoji ＋ name，點擊展開 input／output）。
- tool-result message → 折併進對應的 tool call（以 tool call ID 對照）；output 以 `error: ` 開頭時標記為錯誤。
- 壓縮摘要不寫入 pages，因此也不會顯示。

### 4.1 tool 詳細面板

- 對話中的 tool 標籤點擊後，在右側面板顯示該 tool 的名稱、狀態（執行中、完成、失敗）、Input 與 Output，各有複製按鈕；再點一次同一個標籤、按 `Esc` 或 `✕` 關閉；`↑` `↓` 切換對話中的上一個、下一個 tool。切換 session 時自動關閉。
- 面板記的是 tool 的 `id`，每次從目前的訊息中找最新資料，所以 tool 還在執行時會即時更新，回合結束後內容換成存檔版本也不會中斷。
- 螢幕寬（超過 900px）時面板與訊息區並排，不遮住訊息；拖曳面板左緣可調整寬度（寬度存在 `localStorage`，並保留側欄與訊息區的最小寬度）。螢幕窄時面板蓋滿整個畫面，以 `✕` 關閉。
- Output 超過 100000 字元時先只顯示前面一段，可按「顯示全部」。

### 4.2 檔案瀏覽器與編輯器

- agent 列的 📁 按鈕會讓左側邊欄上半只顯示該 agent 與它的 session，下半顯示 workspace 的檔案列表；最上方的 `←` 回到所有 agent 的列表。列表頂端顯示目前目錄（workspace 根為 `/`），`↑` 回上一層。
- 目錄在前、檔案在後，各有圖示；檔名只顯示一行，太長以省略號截斷。點目錄前的箭頭在原地展開（子項縮排一層），點目錄名稱則把目前目錄換成它。可見的目錄每 2 秒重新列出，所以其他地方新增或刪除的檔案會自動出現。
- 點文字檔會在右側開編輯器，標頭依序為檔名、同步標示、存檔（`Ctrl+S`）、關閉。同步標示比較編輯器內容與檔案最新內容：相同顯示 ✓，不同顯示 ↻ 重讀按鈕。每 2 秒檢查檔案版本；檔案被改動時，編輯器沒改過就自動換成最新內容，改過則保留目前內容，只讓標示變成重讀按鈕。
- 編輯器有自動換行與行號兩個開關（設定存在 `localStorage`）。行號開著時，點行號選取該行（`Ctrl`/`Cmd` 點為加減、`Shift` 點為選到上次點的行），輸入框上方會顯示選取，送出訊息時在開頭加上 `[selected: "絕對路徑" line:100,101]` 一行，成功送出後清除；只有檔案所屬的 agent 就是目前 session 的 agent 時才會附上。
- 編輯器與 tool 面板共用右側位置與寬度，同時只開一個。

## 5. 前端結構

每個區塊（側邊欄、檔案列表、對話區、編輯器）是各自獨立的 Alpine 元件，彼此不直接呼叫對方的方法，只透過兩種方式溝通：

- 共用的 store（`stores.js`）：每個 store 有一個寫入者，其他區塊只讀取或呼叫它的方法。例如側邊欄改變 `nav`，對話區監看 `nav.key` 來切換 session；編輯器把選取的行號寫進 `attach`，對話區送訊息時取用。
- 事件（`bus.js`）：用於「請求另一個區塊做事」，例如檔案列表發出 `file:open`，由編輯器接手。

右側面板由 `panel` store 協調：開啟前先 `request`，已開著的面板可用 guard 拒絕（編輯器有未存檔修改時會詢問使用者）。

## 6. 檔案配置

```
plugins/webui/
  plugin.go     // gateway.Plugin：SSE hub、HookGatewayStart、HookSessionAgentBuilt、HookSessionUpdate、stream agent plugin
  server.go     // REST + SSE handlers、renderMessages
  files.go      // workspace 檔案 API（列目錄、讀寫文字檔）
  embed.go      // go:embed web/*
  web/
    index.html  // 頁面結構（Alpine.js）
    style.css   // 樣式
    app.js      // 組裝：註冊 store 與元件、啟動 Alpine、連上 SSE
    stores.js   // 區塊間共用的狀態：nav（目前的 agent/session）、browse、openFile、attach、conn
    panel.js    // 右側面板（tool 詳細、編輯器）同一時間只開一個，共用可拖曳的寬度
    tools.js    // tool 詳細面板的狀態與呈現
    sidebar.js  // 左側的 agent / session 列表
    filebrowser.js // 左側的 workspace 檔案列表
    chat.js     // 對話區：history、進行中的 turn、輸入框、捲動
    editor.js   // 右側的文字編輯器
    markdown.js // Markdown 轉 HTML（marked + DOMPurify）
    bus.js      // 區塊間的請求事件（例如檔案列表要求編輯器開檔）
    stream.js   // 整個頁面共用的 SseClient 實例
    sse.js      // SseClient（ES module）：單一多工 SSE 連線，斷線自動重連
    alpine.esm.js // 內嵌的 Alpine.js（ES module，不使用 CDN）
    marked.esm.js // 內嵌的 marked（Markdown 解析，ES module）
    purify.es.js  // 內嵌的 DOMPurify（HTML 消毒，ES module）
```

第三方檔案皆為原樣複製，不使用 CDN：

| 檔案 | 版本 | 來源 |
|------|------|------|
| `alpine.esm.js` | 3.17.5（npm 套件的 `dist/module.esm.min.js`） | https://github.com/alpinejs/alpine |
| `marked.esm.js` | 18.1.2（npm 套件的 `lib/marked.esm.js`，移除 sourceMappingURL） | https://github.com/markedjs/marked |
| `purify.es.js` | 3.4.17（npm 套件的 `dist/purify.es.mjs`，移除 sourceMappingURL；改名 `.js` 以確保 MIME type） | https://github.com/cure53/DOMPurify |

## 7. 瀏覽器測試

`test/` 是一個 Playwright 瀏覽器測試，用真實的 gateway 執行檔＋一個 mock model server＋一個 reverse proxy 跑完整流程（重連、history、中斷還原、session 切換不重複、live 使用者訊息、回合結束不閃爍、刪除 session）。

```bash
cd plugins/webui/test
./run.sh
```

`run.sh` 會先 `go tool make` 建置執行檔、複製到 `test/`、`npm ci` 裝依賴（首次），再在 Playwright container（host networking）裡跑 `test.js`。需要 `podman` 與 `node`。
