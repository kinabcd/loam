# Loam Gateway 模式

`loam --gateway` 啟動的 daemon 模式：把多個 channel 的訊息路由給多個 agent，每個 agent 長期運行、被動接收訊息。CLI 進入點見 `cmd/loam/README.md`。

## 1. 實作一個新的 channel plugin

`Channel` 介面與訊息型別放在 `gateway/` 本身（`gateway/channels.go`）；每個 channel 實作做成獨立 plugin 套件（`plugins/channel-<name>/`），透過 `gateway.ChannelProvider` 掛進 gateway。

### 1.1 要實作的介面

**`Channel`**（必選）：

| 方法 | 說明 |
|---|---|
| `Name` | channel 實例名稱 |
| `Listen` | 接收訊息；必須非阻塞（立刻回傳、內部自行起 goroutine） |
| `Send` | 送出訊息給指定 target |

**`TypingIndicator`**（可選）：

| 方法 | 說明 |
|---|---|
| `SendTyping` | 顯示「處理中」提示，回傳 cancel 取消 |

**`DraftSender`**（可選）：

| 方法 | 說明 |
|---|---|
| `SendDraft` | 串流／逐步更新一則還沒送出的訊息 |
| `ClearDraft` | 清除 draft |

不實作 `DraftSender` 就退化成等 Process 完全結束才 `Send` 一次。

### 1.2 把 channel 包成 plugin

實作 `gateway.ChannelProvider`（`Type()` 回傳 gateway.json 的 `type` 字串、`New(name, cc)` 用 config 建立 `Channel` 實例），提供 `NewPlugin() *gateway.Plugin`，在 `cmd/loam/gateway.go` 把 `NewPlugin()` 傳進 `gateway.New`，並在 `gateway.json` 的 `channels` 加一個對應的 entry（見第 3 節）。

## 2. 現有的 plugin

| Plugin | 位置 | 說明 |
|---|---|---|
| `console`（channel） | `plugins/channel-console/` | stdin/stdout 的 CLI 交互 channel |
| `telegram`（channel） | `plugins/channel-telegram/` | Telegram Bot API（多 chat、白名單） |
| `cron` | `plugins/cron/` | 定時任務（`/cron` 指令、`cron_add` 等工具） |

gateway 本身不實作 agent plugin；每個 gateway agent 預設掛上的 agent plugin（`agentsmd`／`soul`／`skills`／`exec`／`fs`／`memory`／`session`）見 `agent/README.md` 的「內建 Plugins」。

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

| 欄位 | 說明 |
|---|---|
| `providers` | 跟 `config.json` 的 `providers` 同一種格式（見 `oneshot/README.md`），所有 agent 共用 |
| `channels.<name>.type` | 對應一個 `ChannelProvider`（見第 1 節） |
| `channels.<name>` 其餘欄位 | 各 channel 自己的設定（例如 telegram 的 `token`、`allowed_chat_ids`），見該 channel 的 README |
| `agents.<name>.channels` | 這個 agent 綁定哪些 channel 實例名稱（1 對多） |
| `agents.<name>.model` | `<provider key>/<model key>`，語法跟 `config.json` 的 `model` 一致 |
| `agents.<name>.workspace` | agent 的工作目錄 |
| `agents.<name>.loam_path` | 留空則預設 `<workspace>/.loam` |
| `agents.<name>.max_steps` | 0／不填則用預設值（100） |

## 4. Session 對應與 `/session`

每個 (channel, chat) 組合各自對應一個獨立 session。

| 指令 | 行為 |
|---|---|
| `/session` | 顯示目前 session ID 與 summary，並列出完整 session 列表 |
| `/session new` | 建立新 session |
| `/session <id>` | 切換到指定 session |

## 5. 安全性與已知取捨

- `allowed_chat_ids` 留空＝拒絕所有人（fail-closed）；必須明確設定至少一個 chat ID，這個 channel 才會處理任何訊息。
- 一個 channel 實例被多個 agent 同時綁定時，同一則訊息會被每個 agent 各自回覆——不做限制、不做去重。
