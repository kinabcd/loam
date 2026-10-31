# channel-telegram

`gateway.Channel` 的 Telegram 實作（`"type": "telegram"`）。`TelegramChannel` 支援多 chat：一個 channel 實例可服務任意多個 chat，`allowed_chat_ids` 是 fail-closed 白名單（空＝拒絕所有人，見 `gateway/README.md` 第 5 節）。

## 同一個 token 共用一個 bot client

Bot API 只允許一個 token 同時有一個 client（long polling 連線）。所以同一個 token 的 `NewTelegramChannel` 會回傳共用同一個 bot client 的 wrapper：

- 每個 wrapper 有自己的 `name`（gateway.json 的 key）和自己的 `allowed_chat_ids` 白名單，白名單各自獨立過濾。
- 白名單在 shared 層、**下載媒體之前**就過濾：沒有任何 wrapper 的白名單收錄該 chat 時，直接丟掉、不花任何下載成本。
- 第一個 `Listen` 會啟動 bot；最後一個 callback 移除時 bot 才停止。
- 不同 token 之間完全獨立。

## 指令選單 (`setMyCommands`)

`TelegramChannel` 實作 `gateway.CommandRegistrar`：`Agent.Start` 會把該 agent 的 slash 指令（`agent.Plugin.Commands`）傳給 `SetCommands`，再透過 `setMyCommands` 註冊到 bot，讓 Telegram 在輸入 `/` 時顯示。

- **scope 限定 chat**：選單以 `BotCommandScopeChat` 註冊，只對該 channel 的 `allowed_chat_ids` 白名單內的 chat 生效，不會影響同一個 bot 的其他 chat。
- **去重**：指令按名稱去重（先出現者勝出）。
- **非阻塞**：在獨立 goroutine 送出，API 慢也不會延遲 agent 啟動；失敗只記 log、不影響啟動。

## 訊息分段 (`renderOutboundMessage`)

由於 `SendMessage` 與 `SendMessageDraft` 有字數上限（`maxMessageLen` = 4096），若單則訊息超過上限將無法發出，因此使用 `renderOutboundMessage` 將內容切分為 `[]string`：

- **分段原則**：依 step 順序盡量塞滿每段，確保每段長度 $\le 4096$。
- **超長處理**：若單一 step 就超過 4096 字，依以下順序嘗試切分，切完後再盡量以段落塞滿每段上限：
  1. 開頭是 `# ` 的行
  2. 開頭是 `## ` 的行
  3. 開頭是 `### ` 的行
  4. 連換兩行（空行）
  5. 每個換行

  若某方法切完後任一段仍超過上限，就放棄該方法、回原狀改用下一個方法；若全部方法都失敗（單一換行就超長），則按位元組硬切。被切開的 step 會另起一段，不與前一個 step 合併。
- **Draft 策略**：由於同一時間只能有一則 draft，因此**只有最後一段使用 `SendMessageDraft`**；較早的段落則以 `SendMessage` 送出真訊息，並在文字變動時使用 `EditMessageText` 原地更新。
- **段落數動態調整**：串流中段落數會隨內容增減。變多時，原本的「最後一段（draft）」會降級成真訊息並用 `SendMessage` 補送；變少時，多餘的真訊息則從最後一段往前用 `DeleteMessage` 刪除。

## 建構子與介面實作

- 建構子：`NewTelegramChannel(name, token string, allowedChatIDs []string) (*TelegramChannel, error)`——`allowedChatIDs` 為空表示拒絕所有人；非空則只處理清單內的 chat。
- `DraftSender`：`SendDraft` 底層呼叫 `bot.SendMessageDraft(ctx, &bot.SendMessageDraftParams{ChatID: target, DraftID: draftID, Text: text})`；draft ID 由 channel 自己產生（同一個 ctx 的多次呼叫共用同一個 ID），`SendDraft` 的 ctx done 時停掉該 draft 的 keep-alive 迴圈（見下）。
- typing 提示併在 draft 的 keep-alive 迴圈裡：draft 建立時先送一次 `SendChatAction("typing")`，之後每 4 秒（`typingInterval`）重送一次，ctx done 時停止。
- **`Send`（最終訊息）複用 draft 已送出的段落**：`Send` 會先查該 chat 的 draft 狀態，把最終內容切成多段後，與 draft 期間已送出的真訊息逐段比對——文字有變的段落 `EditMessageText` 原地更新、沒變的跳過、多出來的段落才 `SendMessage` 補送；最終段落數比 draft 期間少時，多餘的真訊息用 `DeleteMessage` 刪掉。沒有 draft 狀態時（例如 plugin 跳過、直接 `Send`）就全部 `SendMessage`。

## Draft 迴圈

為了防止 Telegram 自動清除狀態，`SendDraft` 會啟動一個 `draftKeepAlive` goroutine：

- **存在的理由**：
    - **維持 Draft**：一則 draft 若約 4 秒內未更新，Telegram 會將其清掉。
    - **維持 Typing**：`SendChatAction("typing")` 提示約 5 秒後會消失。
- **運作機制**：迴圈每 1 秒 tick 一次：
    - **Typing 提示**：每 4 秒（`typingInterval`）重送一次，確保提示不中斷。
    - **Draft 更新**：若靜音超過 3 秒（`draftKeepAliveInterval`），重送最後一段（draft）以防止其消失。
    - **真訊息更新 (Work-driven)**：除最後一段外的所有段落，僅在文字有變動時才呼叫 `EditMessageText`，避免頻繁 API 呼叫撞到頻率限制。
- **結束時機與行為**：當 `SendDraft` 的 ctx done 時，只停掉該迴圈而不呼叫 Bot API 清除 draft。雖然文件建議傳空字串 `Text: ""` 可清掉 draft，但實測發現會顯示裸的「...」佔位符，因此直接停止迴圈，讓最終的 `Send` 訊息直接取代 draft 即可。

## 實作上的坑（對真實 Telegram client 驗證過）

- **markdown 送出失敗要 fallback**：`Send`／`SendDraft`／`EditMessageText` 都先用 `goldmark-tgmd` 把內容轉成 Telegram markdown 再送；轉換或送出失敗時 fallback 成純文字重送一次（會記一筆 log）。
- **`Listen` 非阻塞**：第一個 `Listen` 會先 `GetMe` 確認連線成功，再起 long polling 後立刻回傳（bot 的啟動／停止由 shared 層管理，見上）——符合 `gateway.Channel` 的「立即回傳、內部自行起 goroutine」約定，`gateway.Gateway.Run` 不需要再包一層 `go`。
