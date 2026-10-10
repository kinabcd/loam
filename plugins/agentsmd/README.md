# agentsmd

`agent.Plugin`：把 `<workspace>/AGENTS.md` 的內容併入 system prompt。檔案不存在時不貢獻任何內容、不報錯。

```go
agentsmd.NewPlugin(workspace)
```
