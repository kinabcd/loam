# memory

`agent.Plugin`：長期記憶＋每日筆記。

- 記憶檔：`<loam_path>/MEMORY.md`（長期）與 `<loam_path>/memory/YYYY-MM/YYYY-MM-DD.md`（每日）。
- `Prompt`：把長期記憶與今天／昨天的筆記併入 system prompt。
- `AfterStep`：agent 回報 `HighContextUsage` 時，另開一次性子 agent 把本輪內容整理寫入記憶檔（子 agent `MaxSteps=20`，沒有自己的 session，不會存回 session）。

```go
// 需要 *agent.Agent，所以要在 agent.New 回傳後 append
a.Plugins = append(a.Plugins, memory.NewPlugin(a, workspace, loamPath))
```
