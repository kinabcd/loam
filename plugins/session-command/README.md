# Session-Command Plugin

`plugins/session-command` 是一個 `gateway.Plugin`，透過 `agent.Plugin.HookBeforeChat` 攔截 `/session` 指令，直接回覆使用者、跳過模型呼叫。

| 指令 | 行為 |
|---|---|
| `/session` | 顯示目前 session ID 與 summary，並列出完整 session list |
| `/session new` | 建立新 session 並切換過去 |
| `/session <id>` | 切換到指定 session（id 不存在時回報錯誤） |

session 的對應與存取由 gateway 的 `SessionRouter` 與 `session.Store` 提供，本 plugin 只負責解析指令並回覆。

`HookBeforeChat` 在 session 解析之後執行，因此切換指令本身（含回覆）仍記在舊 session；下一則訊息才會進入新 session。
