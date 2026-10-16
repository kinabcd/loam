# exec

`agent.Plugin`：提供 `exec` 工具，在 `workingDir` 執行 shell 指令。

| 參數 | 說明 |
|---|---|
| `command` | 要執行的 shell 指令 |
| `working_dir` | 可選；覆蓋預設的 `workingDir` |
| `timeout` | 可選；秒數，預設 300 |

輸出以 XML 包裝（`exit_code`／`stdout`／`stderr`），stdout 與 stderr 各截斷至 10000 字元。

## /exec 指令

透過 `HookBeforeChat` 攔截使用者的 `/exec` 指令，執行方式與 `exec` 工具相同：

```
/exec [-wd <path>] [-t <sec>] cmd
```

與工具不同，`/exec` 的輸出是原樣文字（非 XML）：非零 exit code 時先列 `exit code`／`error`，接著 stdout、stderr；無輸出時回傳 `(no output)`。
