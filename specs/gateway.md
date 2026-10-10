# Loam Gateway 模式計劃書

狀態：**已實作第一版，並已對真實 Telegram bot 完成端到端驗證**。`gateway/`、`plugins/channel-console/`、`plugins/channel-telegram/`、`cmd/loam/gateway.go` 已依本文件寫完，通過 `go build ./...`／`go test ./... -race`；先用 console channel plugin（mock channel，見第 2、3 節）跑過一輪端到端手動驗證（一般訊息回覆、typing／draft 串流、`/session` 狀態與切換、cron 工作建立與到點觸發），之後接上真實 Telegram bot 又跑了一輪，過程中發現並修正兩個真實 bug（thinking 內容外洩、回覆被 memory flush 拖住，見第 6.1、10 節）。與原始設計不同的地方會標註「**實作修正**」；索引見第 10 節。
範圍：`cmd/loam --gateway`（新檔案 `cmd/loam/gateway.go`）＋ 新套件 `gateway/`；channel 介面（`Channel` 等）放在 `gateway/` 本身，各 channel 實作做成獨立 plugin 套件（`plugins/channel-console/`、`plugins/channel-telegram/`，見第 3 節）。原本規劃不修改 `agent/` 現有行為（只新增一個 cron plugin，放在 `gateway/` 底下），但實測 Telegram 時發現的兩個 bug 根源在 `agent/` 這一層（見第 6.1、10 節），因此 `agent/agent.go`／`plugins/session/plugin.go`（當時在 `agent/`，現已移到 `plugins/session/`）也一併修正——詳見 `specs/agent-harness.md` 第 4、10 節。

## 0. 這份文件跟 `specs/agent-harness.md` 的關係

`agent-harness.md` 描述的 `agent.Agent`／`agent.Process`／`agent.Plugin`／provider 設定（`ProviderConfig`／`ModelConfig`）等型別是本文件的基礎，gateway 模式**直接重用**這些型別，不重新發明；gateway 新增的是「怎麼把多個 channel 的訊息路由給多個 agent，並讓每個 agent 都能長期運行、被動接收訊息」這一層。

## 1. 設計摘要

| 項目 | 說明 |
|---|---|
| channel 介面與實作 | `Channel` 介面與訊息型別放在 `gateway/`（`gateway/channels.go`）；各 channel 實作（console／telegram）做成獨立 plugin 套件（`plugins/channel-console/`、`plugins/channel-telegram/`），透過 `gateway.ChannelProvider` 掛進 gateway（見第 3 節） |
| cron 操作介面 | 只做成 agent 工具（`goai.Tool`），讓 LLM 在對話中自己新增／刪除／查詢排程；不做人類直接管理的 CLI 指令。Plugin 放在 `gateway/` 目錄（不是 `agent/`） |
| agent／channel 綁定關係 | 1 對多：一個 agent 可以同時綁定多個 channel 實例（例如同時服務 Telegram 跟未來的 Slack）；一個 channel 實例也可以同時被多個 agent 綁定，不做限制或去重 |
| Session 對應策略 | 依 `(channel 實例名稱, chat/sender ID)` 分別開獨立 session；聊天中可用 `/session` 指令切換這個 (channel, chat) 目前對應到哪個 session |
| 進入點 | `cmd/loam/gateway.go`；CLI 用 `--gateway` 觸發，且**必須是第一個參數**（`os.Args[1] == "--gateway"`），後面接 gateway 專屬的 flag |
| gateway 設定檔 | `<config_dir>/gateway.json`：多個 agent（各自可設定綁定的 channel／model／workspace／loam_path 等）、多組 providers/models、多個 channels |
| cron 設定檔 | `<loam_path>/cron.json`（每個 agent 自己的 loam_path 下，各 agent 的排程互相獨立） |
| `/session` 指令 | 打 `/session`（無參數）時第一行顯示目前 session 狀態，後面接上完整的 session 列表；沒有獨立的 `/session list` |
| cron 增刪查範圍 | `cron_list`／`cron_delete` 是整個 agent 的範圍，不分頻道／不分聊天視窗，互相可見、可刪除 |
| `allowed_chat_ids` | 留空／不填＝**拒絕所有人**（fail-closed） |
| 正在輸入／串流輸出 | 用 `SendChatAction`（`"typing"`）當處理中的提示；用 Telegram Bot API 的 `sendMessageDraft` 把 LLM 的文字輸出即時串流給使用者看（見第 6.1 節） |
| cron 觸發目標 | 一般訊息：從哪個 (channel, target) 進來就回到那個 (channel, target)。cron 工作**一律在建立時綁定**建立當下所在的 (channel, target)，觸發時也只回到那一個 (channel, target)；不做廣播。綁定若之後在 `channel_sessions.json` 對應表（見 5.1）裡已經找不到，觸發時跳過該 job 並記一筆 warning（見第 7 節）|

## 2. 套件與檔案配置

```
gateway/
  gateway.go          // Gateway 主結構：載入設定、依 plugin 的 ChannelProvider 建立 channels、組 agents、Run(ctx) 阻塞執行
  config.go           // GatewayConfig／ChannelConfig／GatewayAgentConfig 型別 + LoadConfig(path)
  channels.go         // Channel 介面 + InboundMessage／OutboundMessage／TypingIndicator／DraftSender（見第 3 節）
  plugin.go           // gateway.Plugin（ChannelProviders／HookGatewayStart）+ ChannelProvider 介面 + Plugins 集合
  router.go           // 收到 InboundMessage 後：決定 session、處理 /session 指令、呼叫 agent.Process、送出回覆
                       // 實作修正（新增，原草案沒有）：per-(agent, channel, target) 的 mutex 序列化，見第 6 節
  session_router.go   // (channel, chatID) -> session ID 的對應表，持久化在 <loam_path> 下
  cron.go             // CronStore（讀寫 <loam_path>/cron.json）+ Scheduler（定時檢查、到點觸發）
  plugin_cron.go      // NewCronPlugin(store *CronStore) *agent.Plugin：cron_add/cron_delete/cron_list 工具
  *_test.go           // 含 fake_channel_test.go（in-package 的 fake Channel／ChannelProvider，避免 import cycle）

plugins/channel-console/
  console.go          // ConsoleChannel：stdin/stdout 的 mock channel，讓 gateway 可以在沒有真實
                      // Telegram token 的情況下端到端驗證（見第 3 節）
  plugin.go           // Provider（gateway.ChannelProvider，Name()=="console"）+ NewPlugin() *gateway.Plugin

plugins/channel-telegram/
  telegram.go         // TelegramChannel（重寫以支援多 chat／可設定白名單）
  media.go            // 圖片/檔案下載工具函式（IsAudioFile／DownloadFile／ResizeMax1024 等）
  plugin.go           // Provider（gateway.ChannelProvider，Name()=="telegram"）+ NewPlugin() *gateway.Plugin
  README.md           // Telegram 實作上的坑（draft keep-alive／節流／ClearDraft no-op 等，見第 3 節）

cmd/loam/
  gateway.go          // --gateway 進入點：解析 gateway 專屬 flag、載入 gateway.json、把 channel plugin 傳進 gateway.New
  main.go             // 在最開頭偵測 os.Args[1] == "--gateway"，分流到 gateway.go；其餘現有 CLI 行為不變
```

`gateway/` 會 import `agent/`（沿用 `agent.Agent`／`agent.AgentConfig`／`agent.Plugin`）與 `oneshot/`（沿用 `oneshot.ProviderConfig`／`oneshot.ModelConfig`／`oneshot.BuildModel`／`oneshot.BuildExtraOptions`）；`agent/` 與 `oneshot/` 都不會 import `gateway/`。channel plugin 套件（`plugins/channel-*`）會 import `gateway/`（為了實作 `gateway.Channel`／`gateway.ChannelProvider`），但 `gateway/` 本身**不** import 任何 channel plugin——channel 是透過 `gateway.New(cfg, plugins...)` 的參數由呼叫端（`cmd/loam/gateway.go`）注入的，所以不會有循環依賴。

## 3. Channel 介面與 channel plugin

`Channel` 介面與訊息型別放在 `gateway/` 本身（`gateway/channels.go`）；各 channel 實作（console／telegram）做成獨立 plugin 套件，透過 `gateway.ChannelProvider` 掛進 gateway。

原來的 `TelegramChannel` 把「單一 chat 白名單」與「單一收件目標」寫死在結構裡（`chatId` 單值、`Send` 永遠送給 `c.chatId`），這在 gateway 要服務多個 chat／多個 agent 共用一個 channel 實例時不夠用。重新設計如下：

```go
// gateway/channels.go
type Channel interface {
    Name() string
    Listen(ctx context.Context, callback func(InboundMessage)) error
    Send(ctx context.Context, target string, msg OutboundMessage) error
}

type InboundMessage struct {
    ChannelName string            // 這則訊息是從哪個 channel 實例來的（對應 gateway.json 的 key）
    Sender      string            // 使用者識別碼（例如 Telegram user ID，可能帶 username）
    Target      string            // 回覆時要送去哪裡（例如 Telegram chat ID；私訊/群組都可能不同於 Sender）
    Content     string
    Media       []string
    Metadata    map[string]string
}

type OutboundMessage struct {
    Content string
}

// TypingIndicator 是可選能力：channel 若能顯示「正在輸入」之類的提示就實作這個介面，
// router 會用型別斷言（type assertion）偵測，不支援的 channel 就跳過，不強制所有 channel 都要有。
type TypingIndicator interface {
    SendTyping(ctx context.Context, target string) error
}

// DraftSender 是可選能力：channel 若支援「串流／逐步更新一則還沒送出的訊息」就實作這個介面
// （Telegram 對應 sendMessageDraft，見第 6.1 節）。同樣用型別斷言偵測，不支援的 channel
// （例如未來的 Slack）就直接跳過串流、退化成等 Process 完全結束才 Send 一次。
type DraftSender interface {
    SendDraft(ctx context.Context, target, draftID, text string) error
    ClearDraft(ctx context.Context, target, draftID string) error
}
```

**實作修正（新增，原草案沒有）**：channel 不再由 `gateway` 內部用 `switch cc.Type` 建立，改成由 plugin 提供。`gateway/plugin.go` 定義 `ChannelProvider` 介面與 `gateway.Plugin`：

```go
// gateway/plugin.go
// ChannelProvider 建立某一種 type 的 Channel 實例。Provider 的 Name 對應
// gateway.json 的 "type" 欄位；gateway 用 channel 的 key 加上它的 config
// 呼叫 New 來建立實例（見第 8 節）。
type ChannelProvider interface {
    // Name 回傳這個 provider 處理的 channel type（gateway.json 的 "type"）。
    Name() string
    // New 用 cc 建立 Channel。name 是該 channel 在 gateway.json 的 key，
    // 應成為建立出來的 Channel 的 Name。
    New(name string, cc ChannelConfig) (Channel, error)
}

// Plugin 透過可選 hook 延伸 Gateway 的行為；任何欄位都可以留 nil（該 hook 會被跳過）。
type Plugin struct {
    // ChannelProviders 回傳這個 plugin 提供的 channel provider。
    ChannelProviders func() []ChannelProvider
    // HookGatewayStart 在 Gateway.Run 裡、任何 channel 的 Listen 迴圈啟動前執行一次。
    HookGatewayStart func(ctx context.Context, g *Gateway)
}
```

- `Send` 多一個 `target string` 參數（原本隱含在 `TelegramChannel.chatId`），因為現在一個 channel 實例要服務多個 chat。
- `TelegramChannel` 的建構子改成：`NewTelegramChannel(name, token string, allowedChatIDs []string) (*TelegramChannel, error)`——`allowedChatIDs` 為空表示拒絕所有人（見第 9 節）；非空則只處理清單內的 chat。內部原本就已經用 `map[string]int64`／`sync.Map` 依 chatID 分開追蹤 placeholder／thinking 狀態，這部分邏輯基本不用大改，只是 `isAllowed` 改成查清單、非空才允許，`Send` 改成吃外部傳入的 target 而不是固定值。
- `TelegramChannel` 額外實作 `TypingIndicator`（底層呼叫 `bot.SendChatAction(ctx, &bot.SendChatActionParams{ChatID: target, Action: models.ChatActionTyping})`）與 `DraftSender`（`SendDraft` 底層呼叫 `bot.SendMessageDraft(ctx, &bot.SendMessageDraftParams{ChatID: target, DraftID: draftID, Text: text})`）。Telegram 實作上的坑（`SendMessageDraft` 的 dependency 版本要求、draft 會被自動清掉所以要 keep-alive、更新要節流、typing 提示約 5 秒過期等）見 `plugins/channel-telegram/README.md`。
- **實作修正**：`TelegramChannel.ClearDraft` 是 no-op（不送空字串 draft 去清除）——Bot API 文件跟真實行為不符，原因與細節見 `plugins/channel-telegram/README.md`。`DraftSender` 介面本身不變（`ConsoleChannel.ClearDraft` 仍照原邏輯清掉終端機那一行，兩種 channel 的實作各自決定 `ClearDraft` 該做什麼），`replyTo`（6.1）呼叫 `ds.ClearDraft(...)` 的程式碼也不用改。
- **實作修正（新增，原草案沒有）**：`plugins/channel-console/console.go` 的 `ConsoleChannel`，一個 stdin/stdout 的 mock channel，同時實作 `Channel`／`TypingIndicator`／`DraftSender` 三個介面（typing 只寫 debug log，draft 直接把文字覆寫在同一行、清 draft 時把那一行清空），用來在沒有真實 Telegram token 的情況下端到端驗證整條路徑（typing／draft 串流／`/session`／cron），對應 gateway.json 的 `"type": "console"`。額外提供 `Inject(msg InboundMessage)` 方法，繞過 stdin 直接把一則訊息送進去，方便測試與手動驅動。`Listen` 本身立刻回傳、內部另開一個 goroutine 逐行讀 stdin（`TelegramChannel.Listen` 也是同樣的「立即回傳、內部自行起 goroutine」形狀，靠 `go c.bot.Start(ctx)`）——因此 `gateway.Gateway.Run`（第 8 節）呼叫 `ch.Listen(ctx, ...)` 時**不需要**再包一層 `go`，Listen 的介面約定就是非阻塞。
- **實作修正（新增，原草案沒有）**：每個 channel plugin 套件（`plugins/channel-console/`、`plugins/channel-telegram/`）各有一個 `Provider` 實作 `gateway.ChannelProvider`（`Name()` 回傳 `"console"`／`"telegram"`，`New(name, cc)` 建立對應的 channel），並提供 `NewPlugin() *gateway.Plugin` 把 provider 包成 plugin，讓 `cmd/loam/gateway.go` 可以直接 `gateway.New(cfg, channelconsole.NewPlugin(), channeltelegram.NewPlugin())`。

## 4. `gateway.json` 格式

放在 `<config_dir>/config.json` 旁邊（同一個 `-config_dir`，見第 8 節）。

```json
{
  "providers": {
    "anthropic-main": {
      "type": "anthropic",
      "models": {
        "sonnet": { "id": "claude-sonnet-4-20260101" }
      }
    }
  },
  "channels": {
    "telegram-main": {
      "type": "telegram",
      "token": "<telegram-bot-token>",
      "allowed_chat_ids": ["123456789"]
    }
  },
  "agents": {
    "assistant": {
      "channels": ["telegram-main"],
      "model": "anthropic-main/sonnet",
      "workspace": "/home/user/loam-workspace",
      "loam_path": "",
      "max_steps": 0
    }
  }
}
```

- `providers`：**直接重用** `oneshot.ProviderConfig`／`oneshot.ModelConfig`（跟 `config.json` 的 `providers` 完全同一種 Go 型別／JSON 形狀），所有 agent 共用這個 provider/model 池。
- `channels`：每個 entry 的 `type` 欄位對應一個 `ChannelProvider` 的 `Name()`（見第 3 節）；目前實作 `"type": "telegram"` 與 `"type": "console"`（**實作修正**：console 是原草案沒有的 mock channel，見第 3 節）。`allowed_chat_ids` 空陣列／不填＝拒絕所有人（fail-closed，見第 9 節），必須明確列出至少一個 chat ID 才會處理任何訊息，兩種 channel type 都適用同一條規則。之後要加其他管道（Slack 等）就新增一個 channel plugin 套件、提供對應的 `ChannelProvider`，再在 `cmd/loam/gateway.go` 把它的 `NewPlugin()` 傳進 `gateway.New` 即可，`gateway.json` 直接寫新的 `type`。
- `agents.<name>.channels`：這個 agent 綁定哪些 channel 實例名稱（1 對多，見第 1 節）。
- `agents.<name>.model`：`<provider key>/<model key>`，語法跟 `config.json` 的 `model` 欄位一致，用同一個 `Config.Resolve` 邏輯解析。
- `agents.<name>.workspace`／`loam_path`：`loam_path` 留空則預設 `<workspace>/.loam`（跟 CLI 模式的 `-loam-path` 預設邏輯一致）。
- `agents.<name>.max_steps`：0／不填則用 `agent.DefaultMaxSteps`（100）。

```go
// gateway/config.go
type GatewayConfig struct {
    Providers map[string]oneshot.ProviderConfig `json:"providers"`
    Channels  map[string]ChannelConfig        `json:"channels"`
    Agents    map[string]GatewayAgentConfig   `json:"agents"`
}

type ChannelConfig struct {
    Type           string   `json:"type"` // "telegram" 或 "console"（實作修正：console 見第 3 節）
    Token          string   `json:"token,omitempty"` // console 不需要，實作改成 omitempty
    AllowedChatIDs []string `json:"allowed_chat_ids,omitempty"`
}

type GatewayAgentConfig struct {
    Channels  []string `json:"channels"`
    Model     string   `json:"model"`
    Workspace string   `json:"workspace"`
    LoamPath  string   `json:"loam_path,omitempty"`
    MaxSteps  int      `json:"max_steps,omitempty"`
}

func LoadConfig(path string) (*GatewayConfig, error)
```

啟動時（`gateway.New`）會驗證：plugin 提供的 `ChannelProvider` 之間沒有重複的 `Name()`、每個 agent 的 `model` 能在 `Providers` 裡解析出來、`channels` 清單裡的每個名字都存在於 `Channels`——任何一項失敗就直接 fail-fast 退出，不嘗試部分啟動。

## 5. Session 對應與 `/session` 指令

### 5.1 (channel, chat) → session 的對應表

新增 `gateway/session_router.go`，管理 `<loam_path>/channel_sessions.json`：

```json
{
  "telegram-main:123456789": "0195f...-session-uuid"
}
```

- key 格式：`<channelName>:<Target>`（用 `InboundMessage.ChannelName` + `InboundMessage.Target`，同一個群組/同一個私訊對話視為同一個 key）。
- `gateway.SessionRouter` 提供兩個方法：
  - `EnsureSession(channel, target string) (sessionID string, error)`：查表拿到 session ID；查表 miss（第一次跟這個 agent 對話）→ 產生新 ID、寫回對應表。**不讀 session 檔**——只需要 ID 的呼叫端（例如組 agent）不用白讀一次磁碟。
  - `Lookup(channel, target string) (sessionID string, ok bool)`：純查表，查不到就回傳 `ok=false`，**不會**順便建立新 entry；給 7.2 節的 `resolveTarget` 判斷「這個綁定是否還有效」用。
- 這一層完全獨立於 `session.Store`（`plugins/session`）既有的 `LAST`（那個是給 CLI 的 `-c` 用的全域指標，跟 gateway 的「每個 channel+chat 各自一個指標」是不同機制，兩者互不影響、各自運作）。

### 5.2 `/session` 指令

在 `router.go` 裡，收到訊息後**先**檢查內容是不是以 `/session` 開頭；是的話直接在 gateway 層處理，不會進到 `agent.Process`：

| 指令 | 行為 |
|---|---|
| `/session` | 回覆內容第一行是目前這個 (channel, chat) 對應到的 session ID 與 `Summary`，接著直接列出這個 agent 底下的完整 session 列表（重用 `Store.List()`，格式類似 CLI `-r`） |
| `/session new` | 建立新 session、更新對應表、回覆新的 session ID |
| `/session <id>` | 切換對應表指向 `<id>`（該 ID 不存在就依 `Store.Load` 語意建立空的）、回覆切換結果 |

## 6. 訊息處理流程（`gateway/router.go`）

1. 每個 channel 實例呼叫 `Listen(ctx, callback)`；`callback` 收到 `InboundMessage` 後，依 `ChannelName` 找出所有綁定了這個 channel 的 agent（可能不只一個，見第 1 節），對每個 agent 各自 `go r.dispatch(ctx, ga, ch, msg)`——不同 agent、不同 (channel, target) 之間完全平行處理，互不等待。
2. **實作修正（新增，原草案沒有討論這個情境）**：`dispatch` 一開始先取得（並鎖住）這個 `(agent 名稱, ChannelName, Target)` 三元組專屬的 `*sync.Mutex`（`Router.conversationLock`，第一次用到才建立，之後常駐不釋放），整個 `dispatch` 函式期間持有這個鎖，`defer` 釋放。原因：手動端到端測試時真的撞到——同一個聊天視窗連續發兩則訊息，前一則還在跑（LLM 呼叫中）、後一則（例如 `/session`）搶先跑完先回，使用者看到的回覆順序跟實際發送順序不一致；更嚴重的是，兩個 `dispatch` 若真的同時各自 `EnsureSession`／`agent.Process`／`Store.Save` 同一個 session，會是一個 lost-update race（後寫入的 `Store.Save` 蓋掉先寫入的，悄悄丟失一輪對話歷史）。加鎖後，同一個 (agent, channel, target) 的訊息永遠依序處理，不同對話仍完全平行。
3. 鎖住之後，若內容是 `/session` 指令（見 5.2）：處理完直接 `Send` 回覆，流程結束，不呼叫 LLM。
4. 否則：依 (ChannelName, Target) 找到／建立 session（見 5.1），組出這個 agent 的 `*agent.Agent`（`Plugins` 跟 CLI 模式一樣的組合 + `gateway.NewCronPlugin(...)`，見第 7 節），用 `gateway.WithChannelContext(ctx, ChannelName, Target)`（context key，做法類似 `agent.WithStreamSink`）把當前頻道身份放進 `ctx`——`cron_add` 工具建立「綁定當前聊天」的 job 時需要讀出這個值（見 7.3），呼叫 `router.replyTo(ctx, agent, channel, target, msg.Content)`（見 6.1，統一處理「正在輸入」提示、串流、送出最終回覆）。
5. 任何一步出錯（LLM 呼叫失敗、工具失敗、Send 失敗）都記錄 log，並盡量把「發生錯誤：...」這類簡短訊息回覆給使用者，不讓 goroutine 靜默死掉；單一 agent／channel 的錯誤不影響其他 agent／channel 繼續運作。

### 6.1 正在輸入提示與串流輸出（`router.replyTo`）

處理中即時把文字串流給使用者看，用 Telegram 的 `sendMessageDraft`（見第 3 節的 `DraftSender` 介面）；只對「有實作 `TypingIndicator`／`DraftSender` 的 channel」才做這兩件事，其他 channel 一律退化成「等結果出來送一次」。

**實作修正（新增，原草案沒有討論這個情境）——真正送出的時機點，改成不等 `agent.Process` 整個回傳**：原草案的版本是 `result, err = ag.Process(ctx, userInput)` 跑完、拿到完整回傳值之後才呼叫 `ch.Send`。實測對真實 Telegram bot 手動驗證時發現：`Process` 內部在真正送出答案前，還會依序跑 compaction／summary／`Store.Save`／`AfterChat`（`MemoryPlugin` 的 flush sub-agent，實測跑一次要 10~20 秒），導致每則回覆都要多等這一大段時間才顯示在 Telegram 上——這段等待對使用者來說毫無意義，答案其實早就生成好了。修法是在 `agent/agent.go` 新增 `agent.WithAnswerHook(ctx, hook)`（見 `specs/agent-harness.md` 第 4、10 節）：`Process` 一旦把模型的答案併入 Session，就立刻呼叫這個 hook，時間點在 compaction／summary／`Store.Save`／`AfterChat` 之前；`replyTo` 改成把「送出真正的訊息、停止 typing、清 draft」全部搬進這個 hook 裡，`ag.Process` 之後的程式碼只需要處理「hook 從沒被呼叫過就代表生成本身失敗」的錯誤情境（成功之後才失敗，例如 `Store.Save` 出錯，只記 log，不會在使用者已經收到正確答案後又送一次「發生錯誤」造成困惑）：

```go
// gateway/router.go
func replyTo(ctx context.Context, ag *agent.Agent, ch Channel, target, userInput string) {
    var stopTyping func()
    if ti, ok := ch.(TypingIndicator); ok {
        stopTyping = startTypingLoop(ctx, ti, target, 4*time.Second)
    }
    defer func() {
        if stopTyping != nil {
            stopTyping()
        }
    }()

    var ds DraftSender
    var draftID string
    if d, ok := ch.(DraftSender); ok {
        ds = d
        draftID = uuid.NewV7().String()
        var textSoFar strings.Builder
        lastFlush := time.Now()
        ctx = agent.WithStreamSink(ctx, func(ev agent.StreamEvent) {
            if ev.Type != "text_delta" {
                return // 只串流最終答案文字；thinking_delta 不顯示給使用者看
            }
            textSoFar.WriteString(ev.Delta)
            if time.Since(lastFlush) < 700*time.Millisecond {
                return // 節流：Telegram 對同一個 draft 的更新頻率有限制，不要每個 token 都打一次 API
            }
            lastFlush = time.Now()
            ds.SendDraft(ctx, target, draftID, textSoFar.String())
        })
    }

    // 答案一準備好（AppendResult 之後，compaction/summary/Save/AfterChat 之前）
    // 就立刻送出，不等 Process 整個回傳——見上方說明。
    sent := false
    ctx = agent.WithAnswerHook(ctx, func(result *goai.TextResult) {
        sent = true
        if stopTyping != nil {
            stopTyping()
            stopTyping = nil
        }
        ch.Send(ctx, target, OutboundMessage{Content: result.Text})
        if ds != nil {
            // 先送出真正的訊息、確認送出後才清 draft，避免「draft 已經清空、真正訊息還沒送到」
            // 中間出現肉眼可見的空白。
            ds.ClearDraft(context.WithoutCancel(ctx), target, draftID)
        }
    })

    _, err := ag.Process(ctx, userInput)
    if err == nil {
        return // 已經在 hook 裡送出了
    }
    if sent {
        // 答案已經送到使用者手上，Process 是在那之後的 housekeeping 才失敗
        // （例如 Store.Save）——只記 log，不要在成功回覆之後又送一次錯誤訊息。
        slog.Warn("gateway: post-answer processing failed", "error", err)
        return
    }

    ch.Send(ctx, target, OutboundMessage{Content: "發生錯誤：" + err.Error()})
    if ds != nil {
        ds.ClearDraft(context.WithoutCancel(ctx), target, draftID)
    }
}
```

- 節流間隔（範例用 700ms）、typing 提示間隔（範例用 4 秒）都是暫定數字，實作後可依實際使用體感調整；數字背後的原因（Telegram 對同一個 draft 的更新頻率有限制、typing 提示約 5 秒過期）見 `plugins/channel-telegram/README.md`。
- 串流目前只送 `text_delta`（最終答案文字），不送 `thinking_delta`（模型的 reasoning）；之後如果想讓 thinking 也串流出去，只要在 sink 裡多處理 `thinking_delta` 這個 case 即可。
- **實作修正（新增，原草案沒有討論這個情境）**：`goai`（`v0.9.4`）的 `StreamText` 路徑本身有個既有行為——`TextResult.Text` 會夾帶 reasoning 文字（`GenerateText` 沒有這個問題），實測時在 Telegram 上直接看到回覆開頭多了一段模型自己的推理文字。這個問題已經在 `agent/agent.go` 的 `processStream` 修掉（改用 `Steps[i].Text` 重建 `Text`，見 `specs/agent-harness.md` 第 4、10 節），所以這裡 `result.Text` 拿到的已經是乾淨文字，`replyTo` 不需要自己再處理一次。

## 7. Cron 功能

cron 工作建立時**一律綁定**呼叫 `cron_add` 當下所在的 (channel, target)，到點只回那裡；不做廣播。綁定的 (channel, target) 到了觸發那一刻，若已經不在 `channel_sessions.json`（5.1 節那個 (channel, target)→session 對應表）裡，該次觸發直接跳過並記一筆 warning（見 7.2）。`cron_list`／`cron_delete` 是**整個 agent**範圍，不分建立來源。

### 7.1 `<loam_path>/cron.json`

```json
{
  "jobs": [
    {
      "id": "0195f...",
      "schedule": "0 9 * * *",
      "prompt": "提醒使用者今天要交報告",
      "channel": "telegram-main",
      "target": "123456789",
      "created_at": "2026-08-15T10:00:00Z",
      "next_run_at": "2026-08-16T09:00:00Z",
      "last_run_at": "2026-08-15T09:00:03Z"
    }
  ]
}
```

- `schedule`：標準 5 欄位 cron 表達式，用 `github.com/adhocore/gronx` 驗證格式（`gronx.IsValid`）、算下一次要跑的時間（`gronx.NextTickAfter`）。
- `prompt`：時間到了要告訴 agent 做什麼。
- `channel`／`target`：必填；建立時綁定當下所在的 (channel, target)，觸發時也只回到那一個 (channel, target)。`CronStore.Add` 會拒絕兩者留空的 job。
- `next_run_at`：這個 job 下一次應該觸發的時間點，Scheduler 拿它跟 `now` 比較來決定要不要觸發（見 7.2），不是每次 tick 都重新用 `schedule` 算「現在算不算到期」。`cron_add` 建立時、以及每次觸發完之後都會重新計算並寫回這個欄位。
- `last_run_at`：Scheduler 每次成功觸發後更新，純粹給 `cron_list`／除錯用，不參與觸發判斷。

### 7.2 Scheduler（`gateway/cron.go`）

- 每個 agent 各自一個 `CronStore` + Scheduler（因為 `cron.json` 在各自的 `loam_path` 下）。
- **啟動時**：對這個 agent 底下的每一個 job，用 `gronx.NextTickAfter(job.Schedule, time.Now(), false)` 算出 `next_run_at` 並寫回 `cron.json`（不管 job 原本有沒有 `next_run_at`，一律以啟動當下重新算一次）。這樣 gateway 停機期間錯過的觸發時機不會累積成一堆補跑，重新啟動後永遠是從「現在之後最近一次」開始算。
- **固定間隔**（例如每 20～30 秒）tick 一次，對每個 job **直接比較 `job.NextRunAt` 跟 `now`**（`!job.NextRunAt.After(now)` 就算到期）——不在每次 tick 呼叫 `gronx.IsDue`。
- 觸發後：用 `gronx.NextTickAfter(job.Schedule, now, false)` 重新算下一次的 `next_run_at`，連同 `last_run_at = now` 一起寫回 `cron.json`。
- 觸發時先確認綁定還有效（`resolveTarget`）：
  ```go
  func (s *Scheduler) resolveTarget(job Job) (channel, target string, ok bool) {
      if _, mapped := s.agent.Sessions.Lookup(job.Channel, job.Target); mapped {
          return job.Channel, job.Target, true
      }
      return "", "", false
  }
  ```
  查 `channel_sessions.json`（5.1 節的對應表，用 `SessionRouter.Lookup(channel, target) (sessionID string, ok bool)`）：有找到 entry 才算仍綁定，找不到就**跳過這次觸發並記一筆 warning**（沒有廣播 fallback）——這裡判斷用的是 session 對應表，不是 `allowed_chat_ids`。
- **決定用哪個 session 實際呼叫 `agent.Process`**：用 5.1 節那個 (channel, target) 對應的一般 session（把排程訊息當成「這個聊天自己發的一則訊息」）。用 `job.Prompt` 當作使用者輸入呼叫**一次** `agent.Process`，把結果存回這個 session（`agent.Process` 內部已經會自己 append／存檔，不用額外處理）。
- 完成後對那一個 (channel, target) 呼叫一次 `router.replyTo`（見 6.1）——跟一般入站訊息走完全相同的路徑，所以 typing／draft 串流等處理都照樣適用。
- 呼叫失敗只記 log、更新 `last_run_at`（避免同一個壞掉的 job 每 20～30 秒狂重試），不讓整個 Scheduler 掛掉。

### 7.3 `gateway/plugin_cron.go`：agent 工具

```go
func NewCronPlugin(store *CronStore) *agent.Plugin
```

暴露三個 `goai.Tool`（用 `goai.NewTool`）：

- `cron_add(schedule string, prompt string)`：驗證 `schedule`（`gronx.IsValid`），用 `gronx.NextTickAfter(schedule, time.Now(), false)` 算出初始的 `next_run_at`。從 `ctx` 讀出目前的 (channel, target)（見第 6 節 `gateway.WithChannelContext`）寫進 job 的 `channel`／`target`；`ctx` 裡沒有頻道身份就回傳錯誤（理論上不會發生）。寫入 `cron.json`，回傳新 job 的 `id`。
- `cron_delete(id string)`：刪除指定 job（這個 agent 底下的任何 job 都能刪，不分建立來源）。
- `cron_list()`：列出這個 agent 底下**所有** job，回傳 `schedule`／`prompt`／`id`／`next_run_at`／`last_run_at`，並標明每個 job 綁定到哪個 (channel, target)。

## 8. `cmd/loam/gateway.go`：CLI 進入點

`main()` 最開頭（在原本的 `flag.Parse()` 之前）：

```go
if len(os.Args) > 1 && os.Args[1] == "--gateway" {
    runGateway(os.Args[2:])
    return
}
```

`runGateway(args []string)` 用**自己獨立的一個 `flag.FlagSet`**解析 `args`（不是 `--gateway` 之後接原本 CLI 的 `-mode`／`-session`／`-r` 等——那些跟 daemon 模式無關）：

| Flag | 說明 |
|---|---|
| `-config_dir` | `gateway.json` 的所在目錄，預設同 CLI 模式（`os.UserConfigDir()/loam`） |
| `-debug` | 開 debug log，沿用現有 `slogext` handler |

流程：載入 `<config_dir>/gateway.json` → 把 channel plugin（`channelconsole.NewPlugin()`、`channeltelegram.NewPlugin()`）傳進 `gateway.New` → `gateway.New` 驗證設定、收集所有 plugin 的 `ChannelProvider`、對每個 `channels` entry 依 `type` 找到對應 provider 並呼叫 `provider.New(name, cc)` 建立 `Channel` 實例 → 對每個 agent 建立對應的 `*gateway.Agent`（內部持有 `agent.AgentConfig` 範本、綁定的 channel 名稱、`CronStore`+Scheduler）→ `Run` 先呼叫 `plugins.HookGatewayStart(ctx, g)`，再讓每個 channel 各自呼叫 `channel.Listen(ctx, router.Handle)`（**實作修正**：不需要外面再包一層 `go`——`Listen` 的介面約定就是立刻回傳、內部自己起 goroutine，見第 3 節 `ConsoleChannel`／`TelegramChannel` 的說明）→ 每個 agent 的 Scheduler 各自 `go scheduler.Run(ctx)` → `main` 用 `signal.NotifyContext(context.Background(), os.Interrupt)` 建立 ctx 傳進 `runGateway`，收到中斷訊號後 `cancel()` 讓所有 goroutine 優雅結束。

## 9. 安全性與已知取捨

- `allowed_chat_ids` 留空＝拒絕所有人（fail-closed）；必須明確設定至少一個 chat ID，這個 channel 才會處理任何訊息。這跟現有 `TelegramChannel` 目前寫死「只認一個 chatId」是同一個保守方向，只是允許清單擴充成多個。
- cron 工具目前沒有上限（同一個 agent 可以無限新增 job），可能被誤用（例如使用者不小心設了大量重複排程）——暫不做數量上限，先接受這個風險，之後有需要再加。
- Scheduler 觸發時呼叫 `agent.Process`：job 跟一般訊息共用**同一個 session**（5.1 節那個 (channel, target) 對應的 session）——會一起被 `agent-harness.md` 4.1／4.2 節的 Session Summary／Compaction 機制影響，這是預期行為（排程訊息本質上就是那個 session 對話串的一部分）。
- 一個 channel 實例被多個 agent 同時綁定時，若同一則訊息被多個 agent 各自回覆，使用者會收到多則回應——不做限制、不做去重，由使用者自己決定要不要這樣設定。

## 10. 實作紀錄

第一版實作已完成，對應檔案與本文件第 2 節列的檔案配置一致（`gateway/gateway.go`、`config.go`、`channels.go`、`plugin.go`、`router.go`、`session_router.go`、`cron.go`、`plugin_cron.go`，加上 `plugins/channel-console/`（`console.go`、`plugin.go`）、`plugins/channel-telegram/`（`telegram.go`、`media.go`、`plugin.go`），以及 `cmd/loam/gateway.go` 與 `cmd/loam/main.go` 的分流邏輯）。

**驗證方式**：

- `go build ./...`／`go test ./... -race` 全部通過。
- `gateway/*_test.go` 覆蓋：`GatewayConfig.Validate` 的成功／各種失敗路徑、`SessionRouter` 的查表／建立／覆寫／跨實例重新載入、`CronStore` 的新增（含無效 schedule 拒絕、缺 channel/target 拒絕）／刪除／查詢／更新／`RecomputeAll`、`Scheduler.resolveTarget` 的兩種情境（綁定且仍有效、綁定但對應表已找不到＝跳過）、`cron_add` 工具本身（含沒有 channel context 時回傳錯誤）、`Router.Handle`／`dispatch` 透過 mock 的 `fakeModel` + `fakeConsoleChannel`（in-package 的 fake Channel，見 `fake_channel_test.go`）驗證訊息回覆、`/session` 狀態顯示與 `new`／`<id>` 切換、不同聊天各自獨立的 session、`gateway.New` 透過 `ChannelProvider` 建立 channel（含 unknown type 報錯、重複 provider `Name` 報錯）與 `HookGatewayStart` 觸發（見 `plugin_test.go`）。
- 額外用 console channel plugin（`plugins/channel-console`，第 3 節）對真實 `openai-compat` 端點（`https://loquat.lospot.tw/v1`）跑過手動端到端驗證：一般訊息的 typing／draft 串流與最終回覆、`/session` 指令、cron 工作透過 `cron_add` 工具建立後在下一個到期的分鐘邊界確實觸發（同一顆 (channel, target) 前後兩次觸發都正確送達並延續同一個 session）。
- 之後也接上真實 Telegram bot（`plugins/channel-telegram` 的 `"type": "telegram"`，token／chat_id 由使用者提供）跑過手動端到端驗證，過程中抓到並修正第 6.1 節說明的兩個真實 bug（見下方）；修完後在同一個 bot 上重新驗證：回覆不再夾帶 thinking 文字，且回覆送達時間不再被 `MemoryPlugin` 的 flush sub-agent（log 顯示單次跑 10~20 秒）拖住。

**實測時發現並修正的 4 個真實 bug**：

1. `Router.Handle`（第 6 節）原草案沒有討論「同一個 (agent, channel, target) 收到兩則相近時間的訊息」該怎麼處理——每則訊息各自起一個 `go dispatch(...)`，完全沒有序列化。手動測試時真的撞到：對同一個聊天視窗先發一則會讓模型跑比較久的訊息，15 秒後再發 `/session`，結果 `/session`（同步、幾乎不耗時）先跑完先回覆，先發的那則訊息的真正回覆反而後到——不只是使用者體感上的順序錯亂，更本質的問題是兩個 `dispatch` 若真同時對同一個 session 各自 `EnsureSession`／`Process`／`Store.Save`，屬於 lost-update race，可能悄悄丟失一輪對話歷史。修法是在 `Router` 上加一個 `conversationLock(agentName, channel, target)`（延遲建立、常駐的 `map[string]*sync.Mutex`），`dispatch` 一開始就鎖住整個函式（`defer` 解鎖），確保同一個對話永遠依序處理，不同對話仍完全平行——見第 6 節、`gateway/router.go`。修完後重新跑過同一組手動測試，順序問題消失。
2. 接上真實 Telegram 後，收到的回覆開頭多了一段模型自己的推理文字（例如「The user is requesting a one-sentence reply. It's simple.」才接真正的答案）——根源是 `agent/agent.go`（`specs/agent-harness.md` 第 4、10 節）：`goai` 的 `StreamText` 路徑回傳的 `TextResult.Text` 會夾帶 reasoning 文字，`replyTo`（6.1）直接把 `result.Text` 當最終訊息送出，因此把 thinking 也一起送給了使用者。修法在 `agent/` 這一層（`processStream` 改用 `Steps[i].Text` 重建 `Text`），gateway 端不需要額外處理，見第 6.1 節與 `agent/agent_test.go` 的 `TestProcessStreamStripsReasoningFromResultText`。
3. 使用者實測時回報：Telegram 收到最終回覆前會卡一段時間才顯示——原因是 `replyTo` 原本等 `ag.Process` 整個回傳（內部依序跑完 compaction／summary／`Store.Save`／`AfterChat`，`AfterChat` 會觸發 `MemoryPlugin` 的 flush sub-agent，實測一次要 10~20 秒）才呼叫 `ch.Send`。修法是新增 `agent.WithAnswerHook`（`specs/agent-harness.md` 第 4、10 節），讓 `replyTo` 在答案準備好的當下就送出，`Process` 之後的 housekeeping（含 flush）在背景跑完才真正回傳——見第 6.1 節與 `agent/agent_test.go` 的 `TestProcessAnswerHookFiresBeforeAfterChat`。
4. `TelegramChannel.ClearDraft`（第 3 節）原本照 Bot API 文件送空字串 draft 來清除，使用者實測發現真實行為是顯示一個「...」佔位符，不是清空。修法是改成 no-op，讓真正的答案訊息（`Send`）自然取代 draft——見 `plugins/channel-telegram/README.md`。

除此之外，實作內容與本文件其他章節描述的行為一致；`ConsoleChannel`（mock channel，原草案沒有）與 `Router.Handle`/`Gateway.Run` 呼叫 `Listen` 不需要額外包一層 `go` 的細節，已直接反映在第 2、3、4、8 節，不在此重複列出。
