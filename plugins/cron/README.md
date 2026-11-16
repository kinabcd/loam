# Cron Plugin

`plugins/cron` 是一個 `gateway.Plugin`，為每個 gateway agent 提供定時任務（cron）功能。它透過 gateway 的三個 hook 掛進生命週期：

- `HookAgentStart`：agent 啟動時建立該 agent 專屬的 `Scheduler`（背景 goroutine，定時檢查到期的 job）。
- `HookAgentStop`：等該 agent 的 `Scheduler` 結束（agent 因設定修改被替換時，新舊 Scheduler 不會同時 tick）。
- `HookSessionAgentBuilt`：把 `cron_add`／`cron_delete`／`cron_list` 三個工具與 `/cron` 指令（`agent.Plugin.Commands`）注入到每次新建的 agent 裡。

每個 agent 的 cron 工作獨立存放於 `<loam_path>/cron.json`，互不干擾。`CronStore` 依 agent ID 與 loam path 快取，agent 被替換時若 loam path 沒變就沿用同一個，讓舊 agent 還在跑的回合與新 agent 不會各自寫同一個檔案。

## 1. `cron.json` 格式

```json
{
  "jobs": [
    {
      "id": "0195f...-uuid",
      "schedule": "0 9 * * *",
      "prompt": "standup report",
      "channel": "telegram-main",
      "target": "123456789",
      "created_at": "2025-01-01T09:00:00Z",
      "next_run_at": "2025-01-02T09:00:00Z",
      "last_run_at": "2025-01-01T09:00:00Z"
    }
  ]
}
```

- `schedule`：標準 5 欄 cron 表達式（minute hour day month weekday），用 `github.com/adhocore/gronx` 驗證與計算下次觸發時間。
- `channel`／`target`：這個 job 綁定的 (channel 實例名稱, chat/sender ID)。觸發時訊息會送回到這個對話。`channel` 為空代表內部 job：`target` 直接就是 session ID，觸發時走 gateway 的內部訊息路徑（空 ChannelName）。
- `prompt`：觸發時送給 agent 的訊息內容。
- `next_run_at`／`last_run_at`：由 Scheduler 維護。

## 2. Scheduler

`Scheduler` 是每個 agent 一個的背景迴圈（`scheduler.go`）：

1. **啟動時**：呼叫 `store.RecomputeAll()`，把每個 job 的 `NextRunAt` 重新計算為「從現在起下一次符合 schedule 的時間」。這樣 gateway 重啟後不會補跑停機期間漏掉的 job，而是直接從「下一次」開始。
2. **定時 tick**（預設 20 秒）：遍歷所有 job，若 `NextRunAt <= now` 就觸發。
3. **觸發（`fire`）**：
   - 先解析 job 的綁定：內部 job（空 channel）直接以 target 當 session ID；一般 job 則檢查 (channel, target) 是否還在 session 對應表裡（`agent.Sessions.Lookup`），若已不在（例如使用者刪了 session）就跳過並記 log。
   - 解析成功後，在另一個 goroutine 呼叫 `agent.Dispatch(ctx, gateway.InboundMessage{ChannelName, Target, Content: job.Prompt})`——跟使用者手動發訊息走完全相同的路徑（含 conversation lock、`replyTo` 等）。Scheduler 不等回合結束；Scheduler 停止時回合也不會被取消。
   - 更新 `LastRunAt = now`、重算 `NextRunAt`，寫回 store。

## 3. Agent 工具

`HookSessionAgentBuilt` 把三個工具注入到每次新建的 `*agent.Agent`：

| 工具 | 說明 |
|---|---|
| `cron_add(schedule, prompt)` | 建立一個綁定「當前聊天」的 job。從 `ctx` 讀出 channel context（`gateway.ChannelContextFrom`），若沒有（例如非從 channel 訊息觸發）則回傳錯誤。 |
| `cron_delete(id)` | 刪除指定 ID 的 job（agent 範圍內任何 job 都可刪，不限於當前聊天建立的）。 |
| `cron_list()` | 列出這個 agent 的所有 job（含其他聊天建立的）。 |

## 4. `/cron` 指令

`agent.Plugin.Commands` 註冊的 `/cron` 指令直接處理並回覆（不進模型呼叫）：

| 指令 | 行為 |
|---|---|
| `/cron list` | 列出所有 job（ID、schedule、next_run_at、last_run_at、target、prompt） |
| `/cron add <schedule> <prompt>` | 建立 job，綁定當前聊天。`<schedule>` 是標準 5 欄 cron（佔 5 個 whitespace 分隔的 field），其餘全部是 prompt（可為空）。 |
| `/cron del <id>` | 刪除指定 ID 的 job |

錯誤（無效 schedule、找不到 ID 等）直接以純文字回覆給使用者。

## 5. 檔案配置

```
plugins/cron/
  store.go      // CronStore：讀寫 <loam_path>/cron.json（Add/Delete/List/Update/RecomputeAll）
  scheduler.go  // Scheduler：定時 tick、fire（透過 gateway.Agent.Dispatch 送出）
  plugin.go     // gateway.Plugin：HookAgentStart / HookAgentStop / HookSessionAgentBuilt + /cron 指令解析 + agent 工具
  cron_test.go  // 測試
```
