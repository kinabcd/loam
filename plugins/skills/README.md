# skills

`agent.Plugin`：掃描 `<loam_path>/skills` 與 `<workspace>/.agents/skills` 兩個目錄下的技能（每個技能是一個含 `SKILL.md` 的資料夾），把清單併入 system prompt。同名技能以 `.agents/skills` 版本為準。

```go
skills.NewPlugin(workspace, loamPath)
```
