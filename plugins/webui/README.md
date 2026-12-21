# Web UI Plugin

`plugins/webui` 是一個 `gateway.Plugin`，在 `:7381` 提供一個 Web UI：內嵌的前端（Lit＋TypeScript，見 `web/README.md`）＋ REST API ＋ SSE 通知。

畫面分左右兩欄：左邊是 Agent 與 Session 的列表（一行 Agent 跟著多行屬於該 Agent 的 Session）；右邊依選取顯示 Agent 設定（按 agent 列的 ⚙ 進入；名稱、model 選單、max steps、workspace、LoamPath 可修改並儲存回 `gateway.json`，context window 顯示所選 model 的值）或該 Session 的對話紀錄（可發送新訊息、以輸入框左邊的迴紋針按鈕附加檔案（送出時上傳到 `<LoamPath>/media/`，訊息前面加上 `[uploaded: "<路徑>"]`，圖片另外附在訊息中並在對話中顯示）、agent 以 `show_to_user` 給使用者看的檔案顯示在該則訊息下（圖片直接顯示，其他檔案可下載）、對話中的圖片寬度最多 480px 與對話區的 2/3，點擊後在新分頁開啟原圖、回合進行中可按 ⤵（或 Enter）插入訊息、按 ■ 中斷、stream 輸出、tool 執行紀錄以標籤顯示，點擊後在右側面板顯示輸入參數與輸出）。

左邊欄最下方有一排圖示按鈕（瀏覽檔案列表時不顯示），把右邊換成設定頁：

- 🤖 Agents：agent 列表，可新增與刪除 agent，每個 agent 的 ⚙ 進入它的 Agent 設定。新增會以預設值建立一個 agent 並直接進入它的 Agent 設定。刪除只把 agent 從 `gateway.json` 移除並停止它，workspace 與 session 檔案留在磁碟上。
- 🔌 Providers：provider 列表，可新增與刪除 provider，每個 provider 的 ⚙ 進入它的設定頁，在那裡修改 type、base URL、API key、回應等候秒數、輸出中斷秒數（留空表示預設）與它的 models（名稱、model ID、context window、最多送出圖片數、temperature、top P、max output tokens、thinking）。新增會先跳出對話框輸入名稱，建立後直接進入設定頁；名稱之後不能改。API key 不會送到瀏覽器，只顯示是否已設定；編輯時留空表示不變。仍有 agent 使用的 provider 或 model 不能刪除。

螢幕窄（700px 以下）時左邊的列表是蓋滿整頁的抽屜：進入 Agent 設定、設定頁或選取 Session 後收起，以右邊左上角的 ☰ 叫回來。主要輸入是觸控螢幕的裝置上，Enter 是換行，訊息只能用按鈕發送或插入。

對話紀錄由 webui 顯示 session plugin 記錄的 pages（`plugins/session`），而非直接顯示 session 內容——原始 session 會壓縮，對話會消失。

## 1. 掛進 gateway 的 hook

- `HookGatewayStart`：啟動 HTTP server（`net.Listen` 在 `:7381`），ctx 結束時 `Shutdown`。
- `HookSessionAgentBuilt`：把一個 stream agent plugin 注入該 session 的 agent，讓它的執行事件透過 SSE 推給前端。
- `HookSessionUpdate`：session 的已存資料變動（回合存檔、摘要更新、刪除）時，推送最新的 session 列表（`sessions` 事件）。

## 2. REST API

路徑中的 `{agent}` 是 agent 的 ID（`gateway.json` 中 `agents` 的 key），不是顯示用的名稱；SSE 事件名 `session:{agent}/{id}`、`file:{agent}/{path}`、`dir:{agent}/{path}` 也一樣。

| Method | Path | 說明 |
|---|---|---|
| `GET` | `/api/agents` | agent 列表 `{agents: [{id, name, model, workspace}]}`，依名稱排序 |
| `POST` | `/api/agents` | 以預設值新增一個 agent（名稱 `New Agent`，其餘見 `gateway/README.md` 的 `Gateway.AddAgent`）並寫回 `gateway.json`，回 201 與該 agent 的資訊；沒有任何 model 可用時回 400 |
| `DELETE` | `/api/agents/{agent}` | 把 agent 從 `gateway.json` 移除並停止它，回 204；磁碟上的檔案不動 |
| `GET` | `/api/providers` | provider 列表 `{providers: [{name, type, base_url, has_api_key, response_timeout, idle_timeout, models}], types, default_response_timeout, default_idle_timeout}`，`types` 是可選的 provider type，timeout 單位是秒、0 表示預設；不含 API key |
| `POST` | `/api/providers` | 以預設值新增 provider `{name}`（type 為第一個可選的 type、沒有 model），回 201 與該 provider；名稱已存在回 409，名稱無效回 400 |
| `PUT` | `/api/providers/{name}` | 新增或覆寫 provider `{type, base_url, api_key, response_timeout, idle_timeout, models: [{name, id, context_window, max_images, temperature, top_p, max_output_tokens, thinking}]}` 並寫回 `gateway.json`，回傳該 provider；不帶 `api_key` 表示沿用已存的 key，數值為 `null`、timeout 為 0 表示用預設；設定無效或拿掉仍被 agent 使用的 model 回 400 |
| `DELETE` | `/api/providers/{name}` | 刪除 provider，回 204；仍有 agent 使用時回 409 |
| `GET` | `/api/agents/{agent}` | 單一 agent 的資訊：執行中的設定、`config`（`gateway.json` 中的設定）、`models`（可選的 model）、預設值 |
| `PUT` | `/api/agents/{agent}/config` | 修改 agent 設定 `{name, model, max_steps, workspace, loam_path}`（數字 0、字串空表示預設）並寫回 `gateway.json`，回傳更新後的資訊；設定無效回 400；agent 會以新設定重建（見 `gateway/README.md`） |
| `GET` | `/api/agents/{agent}/sessions/{id}/history` | 對話紀錄，游標分頁（見下） |
| `GET` | `/api/agents/{agent}/sessions/{id}/pages/{page}/messages/{index}` | 一則歷史訊息的完整內容（含 thinking 與 tool 的 input、output），`index` 是該訊息在 page 渲染結果中的位置 |
| `POST` | `/api/agents/{agent}/sessions` | 建立新 session，回傳 `{id}` |
| `PUT` | `/api/agents/{agent}/sessions/{id}/summary` | 修改 session 摘要 `{summary}`，回 204；空字串表示讓下一輪的訊息成為新摘要 |
| `DELETE` | `/api/agents/{agent}/sessions/{id}` | 刪除 session（歷史、頁面、摘要）；回 204，該 session 正在工作時回 409 |
| `POST` | `/api/agents/{agent}/sessions/{id}/messages` | 發送訊息 `{content, images}`（`images` 是以 media API 上傳的圖片路徑，附在訊息中，可省略；有圖片時 `content` 可為空；路徑不在 media 目錄或不是圖片回 400），走 gateway 內部訊息路徑（空 ChannelName、Target=session ID），立即回 202，結果經 SSE 流回 |
| `POST` | `/api/agents/{agent}/sessions/{id}/insert` | 把訊息 `{content, images}`（同 messages）插入該 session 執行中的回合（`Agent.InsertInput`），回 202；沒有回合在執行時回 409 |
| `POST` | `/api/agents/{agent}/sessions/{id}/cancel` | 中斷該 session 執行中的回合（`Agent.CancelTurn`），回 204；沒有回合在執行時回 409 |
| `POST` | `/api/agents/{agent}/media?name=` | 把 request body 存成 `<LoamPath>/media/` 下的新檔（檔名為時間加上 `name`，重複時加編號），回 201 與 `{path}`（絕對路徑）；超過 50MB 回 413 |
| `GET` | `/api/agents/{agent}/media?path=` | 讀 `<LoamPath>/media/` 中的檔案，`path` 為絕對路徑；不在 media 目錄中回 400（symlink 也不能指到目錄外）。圖片直接回傳，其他檔案一律以下載（`Content-Disposition: attachment`）回傳 |
| `GET` | `/api/agents/{agent}/files?path=` | 列出 workspace 內的目錄（目錄在前，依名稱排序），`path` 為相對於 workspace 的路徑，空表示根目錄 |
| `GET` | `/api/agents/{agent}/file?path=` | 讀文字檔，回 `{content, version, abs}`；圖片回 `{version, abs, image: true}`，其他二進位檔回 415，超過 2MB 回 413 |
| `GET` | `/api/agents/{agent}/file/raw?path=` | 讀 workspace 中的圖片原始內容；非圖片回 415 |
| `PUT` | `/api/agents/{agent}/file?path=` | 覆寫既有的文字檔 `{content}`，回新的 `{version}`；檔案不存在回 404 |

檔案 API 只能存取該 agent 的 workspace：`..` 與指向 workspace 外的 symlink 都會被拒絕（以 `os.Root` 實作）。

### 2.1 history 分頁

`GET .../history?before=<pageID>&limit=<n>`：

- `limit` 以 step 數計算，預設 30（上限 200）；回傳 `{pages: [...], has_more: bool}`，pages 依時間由舊到新。
- 整頁回傳：從最新頁往前收，收滿 `limit` 個 step 為止，所以實際 step 數可能略超 `limit`。
- 不帶 `before` 時從最新頁往前收；帶 `before` 時從該頁的前一頁往前收（`before` 未知回 404）。
- 前端先載入最新一批，使用者往上滑動時以 `before=<最舊頁 ID>` 取更早的頁並 prepend。
- 不含 thinking 與 tool 的 input、output，只保留顯示標籤所需的欄位（tool 的名稱、emoji、是否失敗、`shown`）。被省略的訊息帶 `has_thinking`（有 thinking 時）與 `detail: {page, index}`，前端開啟 tool 或 thinking 面板時才以 message API 讀入。

## 3. SSE

`GET /api/stream`：單一多工連線，所有 agent 的 session 共用一個 hub（以事件名為 key）。連線先收到 `id` 事件（連線 ID），前端再以 `POST /api/stream`（body `{id, seq, names}`）訂閱要收的事件名；同一條連線的請求以遞增的 `seq` 編號，server 忽略不比已接受的最新一個新的請求，避免晚到的舊請求蓋掉新請求；連線只收訂閱的事件（全域事件 `sessions` 連線一建立就會收到，不必等訂閱；`POST` 的 names 最多 256 個、每個最長 256 字元，超過或缺少 `seq` 回 400，未知連線 ID 回 404，前端失敗時會重試）。一個 session 的所有事件共用事件名 `session:{agent}/{id}`（子項目見下），全域事件用原名；前端訂閱的事件名就是它註冊的 listener 事件名，不需要另外設定。每個事件都是預設的 `message` 事件，data 為 `{"event": 事件名, "data": payload}`，前端只需一個 `onmessage` 處理、依事件名分派（下表的「payload」欄是 `data`）。事件：

| 事件 | payload | 說明 |
|---|---|---|
| `id` | 連線 ID（字串） | 連線建立時第一個事件，前端用它訂閱 session |
| `sessions` | `[{id, name, sessions: [{id, updated_at, summary, message_count, working}]}]` | 全域：所有 agent 及其 session 列表（側欄的唯一資料來源）。連線建立後立刻送一次；之後 session 開始／結束回合、已存資料變動（回合存檔、摘要更新、刪除）或新增／刪除／改名 agent 時再送，50ms 內的多次變動合併為一次 |
| `session:{agent}/{id}` | `{type, ...}` | 該 session 的所有事件共用這一個事件名，以 `type` 區分子項目（下表）。訂閱後 server 先送 `turn`、再送 `history` |
| `file:{agent}/{path}` | `{version}` | workspace 檔案的版本（修改時間與大小），檔案不存在時為 `""`。訂閱後立刻送一次目前的版本，之後 server 每秒檢查，變了才送 |
| `dir:{agent}/{path}` | `{entries}` 或 `{missing: true}` | workspace 目錄的列表（格式同 `GET /files`），`path` 為 `.` 表示根目錄；無法列出時為 `{missing: true}`。訂閱後立刻送一次，之後 server 每秒檢查，變了才送 |

`session:{agent}/{id}` 的子項目：

| type | 欄位 | 說明 |
|---|---|---|
| `history` | `{pages, has_more}` | 最近的 pages（step 數上限同 history API，同樣省略 thinking 與 tool 細節），訂閱後 server 主動送一次。有回合進行中時是「該回合開始時」的歷史，不含進行中的回合；更早的 pages 以 history API 的 `before` 取得 |
| `turn` | `{turn}` | 目前進行中的回合 `{id, messages, answered}`，沒有則為 `null`。`messages` 依序含該回合至今的所有訊息（user 與 assistant 可交錯，`{role, text, images, files, thinking, tool_calls, time}`；user 訊息的 `images` 是圖片 `{path}`（讀自的檔案，上傳的圖片以 media API 讀取）或沒有檔案時的 `{url}`（data URI），`files` 是其他附件的 `{media_type, filename}`），訂閱時與回合開始時送出 |
| `delta` | `{turn, index, role, text, thinking, images, files, time}` | 第 `index` 則訊息的文字或 thinking 增量（一次只帶其中一個）；`role` 為 `assistant`（streaming 輸出）或 `user`（插入的訊息，一次帶完整的文字與附件）。`index` 等於目前訊息數時表示新訊息，`time` 為該訊息的時間 |
| `tool-call` | `{turn, index, tool, time}` | 第 `index` 則 assistant 訊息開始執行 tool，`tool` 為 `{id, name, emoji, input, output, is_error, shown}`（`shown` 是成功的 `show_to_user` 給使用者看的檔案 `{path, image}`），`time` 同 `delta` |
| `tool-result` | `{turn, index, id, output, is_error, shown}` | tool 執行完成；`shown` 同 `tool-call` 的 `tool.shown` |
| `answer` | `{turn}` | 模型已回答完（前端停止輸入中指示） |
| `turn-done` | `{turn, messages}` | 回合結束。`messages` 是該回合存檔的內容（user 訊息加上模型的所有往返），以與 history API 相同的 `renderMessages` 渲染；前端直接併入 history，不需重拉 |

每 15 秒送一個 keep-alive 註解行。訂閱者緩衝滿時（不阻塞 publisher）server 直接關閉該連線，由瀏覽器重連後重新取得完整內容。

連線斷開時瀏覽器會自動重連（SSE 內建，`retry: 3000` 指定 3 秒後重試）；若瀏覽器放棄重連（`readyState` 變為 `CLOSED`），前端在 `onerror` 中 5 秒後手動重建 EventSource。每次連線（含重連與切換 session）都視為全新連線、完整重發：server 先送 `sessions`，前端訂閱 session 後 server 依序送 `turn` 與 `history`，`turn` 還原進行中的回合、`history` 還原歷史，不需另外呼叫 history API（它只用來載入更早的 pages）。

進行中的回合存在 hub 的記憶體中：`HookBeforeChat` 時建立、`HookAfterChat` 時清除，因此 gateway 重啟後不會保留。回合開始時 hub 記下該 session 已存檔的歷史終點（page 與訊息數），`history` 以此為界，所以回合不會同時出現在 `history` 與 `turn`；訂閱期間若有回合開始或結束，server 會重新取得 `turn` 與 `history`。

## 4. 對話紀錄渲染

`renderMessages` 把對話歷史轉成前端顯示的形狀：

- user message → 文字 block。
- assistant message → thinking ＋ 文字 ＋ tool calls（thinking 取自 reasoning part，顯示為 💭 標籤，點擊在右側面板顯示內容；每個 tool call 是一個標籤：emoji ＋ name，點擊展開 input／output）。emoji 取自 tool-call part 的 `ToolEmoji`，為空時由前端顯示預設圖示。
- tool-result message → 折併進對應的 tool call（以 tool call ID 對照）；output 以 `error: ` 開頭時標記為錯誤。
- 壓縮摘要不寫入 pages，因此也不會顯示。

前端把沒有文字的 assistant 訊息（只有 thinking 或 tool calls 的步驟）併進前一則 assistant 訊息的標籤列，所以連續使用 tool 時標籤橫向排列、放不下才換行；每個步驟的 💭 排在它的 tool 前面。有文字的訊息，💭 在文字上方。

每則訊息帶有 `Message.Time`（`time`），前端顯示在訊息下方；連續同一方的訊息只在最後一則顯示，併進標籤列的步驟以最後一步的時間為準。格式為當天只顯示時分，其他日期加上月日（跨年再加年份），滑鼠移上去顯示完整時間；沒有時間的舊訊息不顯示。進行中回合的時間由 hub 在訊息出現時記下，回合結束後換成存檔的時間。

### 4.1 tool 詳細面板

- 對話中的 tool 標籤點擊後，在右側面板顯示該 tool 的名稱、狀態（執行中、完成、失敗）、Input 與 Output，各有複製按鈕；再點一次同一個標籤、按 `Esc` 或 `✕` 關閉；`↑` `↓` 依對話順序切換上一個、下一個 tool 或 thinking（遇到 thinking 時換成 thinking 面板）。切換 session 時自動關閉。
- 面板記的是 tool 的 `id`，每次從目前的訊息中找最新資料，所以 tool 還在執行時會即時更新，回合結束後內容換成存檔版本也不會中斷。
- 螢幕寬（超過 900px）時面板與訊息區並排，不遮住訊息；拖曳面板左緣可調整寬度（寬度存在 `localStorage`，並保留側欄與訊息區的最小寬度）。螢幕窄時面板蓋滿整個畫面，以 `✕` 關閉。
- Output 超過 100000 字元時先只顯示前面一段，可按「顯示全部」。

### 4.2 thinking 面板

- 對話中的 💭 標籤點擊後，在右側面板顯示該則訊息的 thinking 與狀態（思考中、完成）；開關、`↑` `↓` 切換（跨 tool 與 thinking）與寬度都和 tool 面板相同。
- 面板記的是訊息本身，串流中的 thinking 會即時出現；捲到底部時會跟著新內容捲動。回合結束時換成存檔版本的同一則訊息。

### 4.3 檔案瀏覽器與編輯器

- 點 agent 列會讓左側邊欄上半只顯示該 agent 與它的 session，下半顯示 workspace 的檔案列表；最上方的 `←` 回到所有 agent 的列表。列表頂端顯示目前目錄（workspace 根為 `/`），`↑` 回上一層。
- 目錄在前、檔案在後，各有圖示；檔名只顯示一行，太長以省略號截斷。點目錄前的箭頭在原地展開（子項縮排一層），點目錄名稱則把目前目錄換成它。可見的目錄以 `dir:` 事件訂閱，其他地方新增或刪除的檔案會自動出現。
- 點文字檔會在右側開編輯器，標頭依序為檔名、同步標示、存檔（`Ctrl+S`）、縮小、關閉。同步標示比較編輯器內容與檔案最新內容：相同顯示 ✓，不同顯示 ↻ 重讀按鈕。開啟的檔案以 `file:` 事件訂閱；檔案被改動時，編輯器沒改過就自動換成最新內容，改過則保留目前內容，只讓標示變成重讀按鈕。
- 編輯器有自動換行與行號兩個開關（設定存在 `localStorage`）。行號開著時，點行號選取該行（`Ctrl`/`Cmd` 點為加減、`Shift` 點為選到上次點的行），輸入框上方會顯示選取，送出訊息時在開頭加上 `[selected: "絕對路徑" line:100,101]` 一行，成功送出後清除；只有檔案所屬的 agent 就是目前 session 的 agent 時才會附上。
- Markdown 檔（`.md`、`.markdown`）多一個 👁 開關（設定存在 `localStorage`），切換編輯與預覽。預覽一樣跟著檔案更新，內容取自編輯器目前的文字。預覽以區塊（段落、標題、程式碼、表格、每個清單項目）為單位，行號開著時左側顯示每個區塊的起始行，點它選取該區塊的所有行，按鍵規則與編輯器的行號相同。相對路徑的圖片從 workspace 讀取，相對路徑的連結在編輯器開啟。
- 點圖片會在同一個位置顯示圖片（標頭只有檔名、縮小、關閉，圖片被改動時自動更新），並直接把整個檔案當作選取，送出時在開頭加上 `[selected: "絕對路徑"]`。
- 編輯器、tool 面板與 thinking 面板共用右側位置與寬度，同時只開一個。
- 編輯器標頭的 — 會縮小檔案：關掉編輯器，在主區域右上角留下一顆顯示檔名的泡泡，點泡泡重新開啟。✕ 關閉則不留泡泡。編輯器裡的檔案被另一個檔案或 tool 面板取代時也會變成泡泡。泡泡最多 4 顆，新的在上。
- 開著的檔案與泡泡依 session 分開記（存在 `localStorage`，session 刪除後一併清掉）：切換 session 時，編輯器換成該 session 上次開著的檔案，沒有就關閉；有未存檔修改時先詢問，使用者不捨棄就留在原本的 session。還沒選 session 時開的檔案，會跟著進入接下來選的 session。
- 有泡泡時，對話標題列最右邊的 📄 按鈕（附泡泡數量）可隱藏或顯示泡泡。

## 5. 前端結構

前端在 `web/`，建置方式與第三方套件見 `web/README.md`。

每個區塊（側邊欄、檔案列表、agent 設定、對話區、編輯器、tool 面板、thinking 面板）是各自獨立的 Lit 元件（`web/src/components/`），彼此不直接呼叫對方的方法，只透過兩種方式溝通：

- 共用的 store（`web/src/store.ts`）：每個 store 有一個寫入者，其他區塊只讀取或呼叫它的方法；元件以 `StoreController` 在 store 變動時重繪。例如側邊欄改變 `nav`，對話區監看 `nav.key` 來切換 session；編輯器把選取的行號寫進 `attach`，對話區送訊息時取用。
- 事件（`store.ts` 的 `emit`／`on`）：用於「請求另一個區塊做事」，例如檔案列表發出 `file:open`，由編輯器接手。

右側面板由 `panel` store 協調：開啟前先 `request`，已開著的面板可用 guard 拒絕（編輯器有未存檔修改時會詢問使用者）。

## 6. 檔案配置

```
plugins/webui/
  plugin.go     // gateway.Plugin：SSE hub、HookGatewayStart、HookSessionAgentBuilt、HookSessionUpdate、stream agent plugin
  server.go     // REST + SSE handlers、renderMessages
  files.go      // workspace 檔案 API（列目錄、讀寫文字檔）
  watch.go      // 檢查被訂閱的 workspace 檔案與目錄，有變動時推送 file:／dir: 事件
  embed.go      // 以 web/dist 提供靜態檔案
  web/          // 前端（見 web/README.md）
```

## 7. 瀏覽器測試

`test/` 是一個 Playwright 瀏覽器測試，用真實的 gateway 執行檔＋一個 mock model server＋一個 reverse proxy 跑完整流程（重連、history、中斷還原、session 切換不重複、live 使用者訊息、回合結束不閃爍、刪除 session、thinking 面板與串流、連續 tool 的排列與面板切換）。

```bash
cd plugins/webui/test
./run.sh
```

`run.sh` 會先 `go tool make` 建置執行檔（含前端）、複製到 `test/`、`npm ci` 裝依賴（首次），再在 Playwright container（host networking）裡跑 `test.js`。需要 `podman` 與 `node`。
