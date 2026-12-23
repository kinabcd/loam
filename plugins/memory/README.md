# memory

`agent.Plugin`：長期記憶＋每日筆記。

- 記憶檔：`<loam_path>/MEMORY.md`（長期）與 `<loam_path>/memory/YYYY-MM/YYYY-MM-DD.md`（每日）。
- `Prompt`：把長期記憶併入 system prompt；每日筆記只給路徑格式，需要時由 agent 自己讀。
- 長期記憶快照：每個 session 第一次組 prompt 時把 `MEMORY.md` 複製到 `<loam_path>/memory-cache/<session-id>.md`，之後都讀這份，session 中途改 `MEMORY.md` 不會改變 system prompt，避免 prompt cache 失效。壓縮前會刪掉快照，下一輪重新複製；建立新快照時會順便清掉超過七天的快照。
- 變更提醒：每回合開始時（`HookBeforeChat`）若 `MEMORY.md` 跟這個 session 最後知道的版本不同（通常是被其他 session 改了），就在本回合的 user 訊息後面附一段 `<system-reminder>`，附上 `MEMORY.md` 的修改時間，請 agent 需要時自己去讀。提醒只附一次，會留在送給 model 的歷史裡（不影響 prompt cache），但不會出現在 page／UI 上。session 自己用 `write`／`edit` 改 `MEMORY.md` 不會觸發提醒。「最後知道的版本」存在 `<loam_path>/memory-cache/<session-id>.seen.md`，壓縮時跟快照一起刪掉。
- `BeforeCompacting`：session 即將壓縮歷史前，用 `ctx.Fork` 接著這一回合把值得保留的內容寫入記憶檔，與該回合共用 prompt cache（最多 5 步）。fork 保留原本的工具定義，但只允許 `read`／`write`／`edit` 作用在 `MEMORY.md` 與 `memory/` 底下，其他呼叫一律回傳錯誤。

```go
memory.NewPlugin(workspace, loamPath, sessionID)
```
