# exec

`agent.Plugin`：提供 `exec` 工具，在 `workingDir` 執行 shell 指令。

| 參數 | 說明 |
|---|---|
| `command` | 要執行的 shell 指令 |
| `working_dir` | 可選；覆蓋預設的 `workingDir` |
| `timeout` | 可選；秒數，預設 300 |

輸出以 XML 包裝（`exit_code`／`stdout`／`stderr`），stdout 與 stderr 各截斷至 10000 字元。
