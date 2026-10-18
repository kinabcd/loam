# channel-telegram

`gateway.Channel` 的 Telegram 實作（`"type": "telegram"`）。`TelegramChannel` 支援多 chat：一個 channel 實例可服務任意多個 chat，`allowed_chat_ids` 是 fail-closed 白名單（空＝拒絕所有人，見 `gateway/README.md` 第 5 節）。

## 同一個 token 共用一個 bot client

Bot API 只允許一個 token 同時有一個 client（long polling 連線）。所以同一個 token 的 `NewTelegramChannel` 會回傳共用同一個 bot client 的 wrapper：

- 每個 wrapper 有自己的 `name`（gateway.json 的 key）和自己的 `allowed_chat_ids` 白名單，白名單各自獨立過濾。
- 白名單在 shared 層、**下載媒體之前**就過濾：沒有任何 wrapper 的白名單收錄該 chat 時，直接丟掉、不花任何下載成本。
- 第一個 `Listen` 會啟動 bot；最後一個 callback 移除時 bot 才停止。
- 不同 token 之間完全獨立。

## 建構子與介面實作

- 建構子：`NewTelegramChannel(name, token string, allowedChatIDs []string) (*TelegramChannel, error)`——`allowedChatIDs` 為空表示拒絕所有人；非空則只處理清單內的 chat。
- `DraftSender`：`SendDraft` 底層呼叫 `bot.SendMessageDraft(ctx, &bot.SendMessageDraftParams{ChatID: target, DraftID: draftID, Text: text})`；draft ID 由 channel 自己產生（同一個 ctx 的多次呼叫共用同一個 ID），`SendDraft` 的 ctx done 時停掉該 draft 的 keep-alive 迴圈（見下）。
- typing 提示併在 draft 的 keep-alive 迴圈裡：draft 建立時先送一次 `SendChatAction("typing")`，之後每 4 秒（`typingInterval`）重送一次，ctx done 時停止。
- draft 與最終訊息都用 `renderOutboundMessage`（只列 tool 名稱、不帶輸出）。

## 實作上的坑（對真實 Telegram client 驗證過）

- **draft 結束只停 keep-alive 迴圈，不呼叫 Bot API**：Bot API 10.2（2026-07-14 changelog）文件說「傳空字串 `Text: ""` 的 `SendMessageDraft` 可以清掉 draft」，但對真實 client 手動測試後發現實際行為跟文件不符——送出空字串的 draft 不會清掉，而是顯示一個裸的「...」佔位符。所以 ctx done 時只停掉該 draft 的 keep-alive 迴圈（見下），真正的答案訊息用 `Send` 送出後，在聊天介面上本來就會直接取代掉 draft，不需要另外清除。
- **draft 會被 Telegram 自動清掉，需要 keep-alive**：一則 draft 若幾秒內沒有被重新送出（實測約 4 秒），Telegram 會把它清掉。串流期間若出現較長的靜音間隔（例如 agent 正在跑 tool call），draft 就會在答案還沒準備好之前消失。所以 `SendDraft` 會為每個 draft 起一個 keep-alive goroutine（`draftKeepAlive`），靜音超過 `draftKeepAliveInterval`（3 秒）就重送目前的文字；ctx 結束時停止。
- **draft 更新要節流**：Telegram 對同一個 draft 的更新頻率有限制。`SendDraft` 本身只更新該 draft 的文字，實際由 keep-alive 迴圈（見上）在靜音超過 `draftKeepAliveInterval`（3 秒）後才重送——所以 gateway 的 `replyTo` 不需要自己節流，每個 token 都呼叫 `SendDraft` 也不會超過這個頻率。
- **typing 提示約 5 秒過期**：`SendChatAction("typing")` 的提示本身約 5 秒後消失，所以 keep-alive 迴圈（見上）每 4 秒（`typingInterval`）重送一次來保持提示不中斷；typing 與 draft 共用同一個迴圈，ctx done 時一起停止。
- **`go-telegram/bot` 版本**：`SendMessageDraft`／`SendMessageDraftParams` 需要較新的版本（最早在本機快取的 `v1.19.0` 原始碼裡確認存在，含官方 `examples/streaming_draft` 範例）；目前 repo 鎖定 `v1.27.0`。升級這個 dependency 時要對照該版本的原始碼／changelog 確認 `SendMessageDraft` 的參數形狀沒有變動。
- **markdown 送出失敗要 fallback**：`Send`／`SendDraft` 先用 `goldmark-tgmd` 把內容轉成 Telegram markdown 再送；轉換或送出失敗時 fallback 成純文字重送一次（`Send` 會記一筆 log）。
- **`Listen` 非阻塞**：第一個 `Listen` 會先 `GetMe` 確認連線成功，再起 long polling 後立刻回傳（bot 的啟動／停止由 shared 層管理，見上）——符合 `gateway.Channel` 的「立即回傳、內部自行起 goroutine」約定，`gateway.Gateway.Run` 不需要再包一層 `go`。
