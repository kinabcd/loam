# Loam Gateway 模式

`loam --gateway` 啟動的 daemon 模式：把多個 channel 的訊息路由給多個 agent，每個 agent 長期運行、被動接收訊息。CLI 進入點見 `cmd/loam/README.md`。

## 1. 實作一個新的 channel plugin

`Channel` 介面與訊息型別放在 `gateway/` 本身（`gateway/channels.go`）；每個 channel 實作做成獨立 plugin 套件（`plugins/channel-<name>/`），透過 `gateway.ChannelProvider` 掛進 gateway。

### 1.1 要實作的介面

**`Channel`**（必選）：

| 方法 | 說明 |
|---|---|
| `Name` | channel 實例名稱 |
| `Listen` | 接收訊息；必須非阻塞（立刻回傳、內部自行起 goroutine）；必須可多次呼叫（每次註冊一個 callback，該次 ctx done 時移除，全部移除後可自行停止內部資源） |
| `Send` | 送出訊息給指定 target |

**`DraftSender`**（可選）：

| 方法 | 說明 |
|---|---|
| `SendDraft` | 串流／逐步更新一則還沒送出的訊息；ctx done 時 draft 結束（channel 自行產生 draft ID） |

gateway 在開始處理時會先送一個空的 `SendDraft` 當作「處理中」提示。

不實作 `DraftSender` 就退化成等 Process 完全結束才 `Send` 一次。

**`CommandRegistrar`**（可選）：

| 方法 | 說明 |
|---|---|
| `SetCommands` | 註冊 agent 的 slash 指令選單（例如 Telegram 的 `setMyCommands`） |

`Agent.Start` 時呼叫；不實作就不發布指令選單。

### 1.2 把 channel 包成 plugin

實作 `gateway.ChannelProvider`（`Type()` 回傳 gateway.json 的 `type` 字串、`New(name, cc)` 用 config 建立 `Channel` 實例），提供 `NewPlugin() *gateway.Plugin`，在 `cmd/loam/gateway.go` 把 `NewPlugin()` 傳進 `gateway.New`，並在 `gateway.json` 的 `channels` 加一個對應的 entry（見第 3 節）。

## 2. 現有的 plugin

| Plugin | 位置 | 說明 |
|---|---|---|
| `console`（channel） | `plugins/channel-console/` | stdin/stdout 的 CLI 交互 channel |
| `telegram`（channel） | `plugins/channel-telegram/` | Telegram Bot API（多 chat、白名單） |
| `session-command` | `plugins/session-command/` | `/session` 指令（查看／新建／切換 session） |
| `cron` | `plugins/cron/` | 定時任務（`/cron` 指令、`cron_add` 等工具） |
| `webui` | `plugins/webui/` | Web UI（`:7381`，REST + SSE，對話紀錄顯示） |

gateway 本身不實作 agent plugin；每個 gateway agent 預設掛上的 agent plugin（`agentsmd`／`soul`／`skills`／`exec`／`fs`／`memory`／`session`／`show`）見 `agent/README.md` 的「內建 Plugins」。

`exec` 在 gateway 中啟用背景模式：背景工作在 agent 換設定重建後仍保留，gateway 停止或移除該 agent 時結束；工作結束時通知啟動它的對話，該 session 有 turn 進行中就插入該 turn，否則開新 turn。

各 plugin 的實作細節見該資料夾的 `README.md`。

## 3. `gateway.json` 格式

放在 `<config_dir>/gateway.json`（同一個 `-config_dir`，見 `cmd/loam/README.md`）。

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
    "0b6f3c1e-8f0a-4c55-9d2e-6a1f1f0c7b42": {
      "name": "assistant",
      "channels": ["telegram-main"],
      "model": "anthropic-main/sonnet",
      "workspace": "/home/user/loam-workspace",
      "loam_path": "",
      "max_steps": 0
    }
  }
}
```

| 欄位 | 說明 |
|---|---|
| `providers` | 跟 `config.json` 的 `providers` 同一種格式（見 `oneshot/README.md`），所有 agent 共用 |
| `channels.<name>.type` | 對應一個 `ChannelProvider`（見第 1 節） |
| `channels.<name>` 其餘欄位 | 各 channel 自己的設定（例如 telegram 的 `token`、`allowed_chat_ids`），見該 channel 的 README |
| `agents.<key>` | agent 的 ID，不可為空、不可含 `/`；由 `Gateway.AddAgent` 新增的是 UUID，手寫的可以是任何字串。session、API 都以它識別 agent，所以不該再改 |
| `agents.<key>.name` | 顯示用的名稱，可隨時修改；不填則顯示 key |
| `agents.<key>.channels` | 這個 agent 綁定哪些 channel 實例名稱（1 對多） |
| `agents.<key>.model` | `<provider key>/<model key>`，語法跟 `config.json` 的 `model` 一致 |
| `agents.<key>.workspace` | agent 的工作目錄 |
| `agents.<key>.loam_path` | 留空則預設 `<workspace>/.loam` |
| `agents.<key>.max_steps` | 0／不填則用預設值（100） |

`Agent.InsertInput(sessionID, text)` 把訊息插入該 session 正在執行的回合：在目前這一步的 tool 做完後，接在 tool result 後面跟下一次 model 呼叫一起送出；回合在那之前就結束（最後一步沒有呼叫 tool）時，剩下的訊息在同一把對話鎖內合併成下一則訊息送出；回合被中斷時則捨棄。回傳是否有回合在執行。

`Agent.CancelTurn(sessionID)` 中斷該 session 正在執行的回合（取消傳給 `Process` 的 ctx），回合以已完成的部分加上「（使用者中斷了這個回合）」結束並照常存檔；回傳是否有回合在執行。

`Gateway.UpdateAgentConfig` 可在執行中修改某個 agent 的設定並寫回 `gateway.json`（保留檔案中的其他欄位，但會重新排版）：以新設定建一個新的 `Agent`，停掉舊的（移除它的 Listen callback、結束 `HookAgentStart` 的 ctx、等所有 `HookAgentStop` 跑完）再啟動新的。舊 agent 上正在進行的回合會跑完；新舊 agent 共用每個對話的鎖與執行中回合的登記（所以替換後仍能中斷舊 agent 上的回合），`loam_path` 沒變時也共用 Store 與 SessionRouter。plugin 可以在 `HookAgentStart` 與 `HookAgentStop` 之間保存該 `*Agent`；gateway 結束時每個 agent 也會收到 `HookAgentStop`。

其他在執行中修改設定並寫回 `gateway.json` 的操作：

| 方法 | 說明 |
|---|---|
| `Gateway.AddAgent` | 新增並啟動一個 agent，key 是新產生的 UUID 並回傳；`model` 留空則用設定中的第一個 model（依 `<provider>/<model>` 排序），`workspace` 留空則建立並使用 `<HOME>/.loam/workspace/<key>` |
| `Gateway.RemoveAgent` | 停止 agent 並從設定移除；workspace 與 session 檔案留在磁碟上，進行中的回合會跑完 |
| `Gateway.SetProvider` | 新增或覆寫一個 provider（含它的 models），並以同樣的方式替換使用它的 agent；拿掉仍被 agent 使用的 model 時失敗 |
| `Gateway.RemoveProvider` | 移除 provider；仍有 agent 使用時失敗 |

## 4. 安全性與已知取捨

- `allowed_chat_ids` 留空＝拒絕所有人（fail-closed）；必須明確設定至少一個 chat ID，這個 channel 才會處理任何訊息。
- 一個 channel 實例被多個 agent 同時綁定時，同一則訊息會被每個 agent 各自回覆——不做限制、不做去重。
