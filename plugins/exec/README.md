# exec

`agent.Plugin`：提供 `exec` 工具，在 `workingDir` 執行 shell 指令。

| 參數 | 說明 |
|---|---|
| `command` | 要執行的 shell 指令 |
| `working_dir` | 可選；覆蓋預設的 `workingDir` |
| `timeout` | 可選；秒數，預設 300。逾時或取消時會連同子行程一起結束 |

## 輸出格式

`exec` 工具與 `/exec` 指令共用同一格式：

```
exit: 0 (0.42s)
error: Command timed out after 15s
─── stdout (512 B) ───
A & B <C> "D" 5>3
https://a.b/c?x=1&y=2
─── stderr (0 B) ───
(no output)
```

- `exit:` 列顯示 exit code 與耗時；`error:` 列僅在有錯誤時顯示。
- stdout／stderr 各截斷至 10000 bytes，截斷時標頭顯示完整 byte 數，並在該段結尾附 `[... truncated: showing 1~10000 of 128431 bytes]`。
- 該段無輸出時顯示 `(no output)`。

## /exec 指令

透過 `agent.Plugin.Commands` 註冊 `/exec` 指令，執行方式與 `exec` 工具相同：

```
/exec [-wd <path>] [-t <sec>] cmd
```
