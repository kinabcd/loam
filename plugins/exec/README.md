# exec

`agent.Plugin`：提供 `exec` 工具，在 `workingDir` 執行 shell 指令。

`NewPlugin(workingDir, jobs)` 的 `jobs`（`*exec.Jobs`）傳 `nil` 時不提供背景模式：沒有 `background` 參數、`exec_status`／`exec_kill` 工具及 `/jobs`／`/kill` 指令。

| 參數 | 說明 |
|---|---|
| `command` | 要執行的 shell 指令 |
| `working_dir` | 可選；覆蓋預設的 `workingDir` |
| `timeout` | 可選；秒數，預設 300（背景模式預設不限時）。逾時或取消時會連同子行程一起結束 |
| `background` | 可選；在背景執行並立即回傳 job id（僅背景模式） |
| `detach` | 可選；完全脫離 Loam 執行並立即回傳 pid，不能與 `timeout` 併用（僅背景模式） |

## 背景工作

- 工作存在 `exec.Jobs` 中，由建立它的一方決定生命週期，結束時呼叫 `KillAll` 結束所有工作。
- `NewJobs` 的 `notify` 在工作結束時被呼叫，帶著啟動該工作的 tool call 的 context；若當時有 `exec_status` 正在等待該工作，或工作是被 `exec_kill`／`/kill` 結束的，則不通知。
- shell 結束後，只要它的子程序（例如 `cmd &`、`Start-Process` 開出的）還在跑，工作就算執行中；`exec_kill`／`/kill`／`KillAll` 會連同這些子程序一起結束。
- 輸出只保留 stdout／stderr 各自最後 10000 bytes。
- 已結束的工作最多保留 20 個，較舊的會被移除。

`detach` 的程序在自己的 session 中啟動（Windows：新 process group、隱藏的獨立 console，並在允許時脫離 Loam 所在的 Job Object），輸入輸出接到 null device。Loam 不追蹤它：不會出現在工作清單、不會通知、不會被 `exec_kill`／`KillAll` 結束。

| 工具 | 參數 |
|---|---|
| `exec_status` | `id`：可選，省略時列出所有工作；`wait`：可選，等待工作結束的秒數 |
| `exec_kill` | `id`：結束該工作及其子行程 |

## 行程樹

指令的 shell 與它開出的所有行程視為一棵行程樹，逾時、取消或 kill 時整棵一起結束，包括父程序已結束的孤兒行程：Unix 用 process group，Windows 用 Job Object。

- Linux 判斷行程樹是否還在時不計 zombie；Loam 是 PID 1 或 subreaper 時，交給 Loam 的孤兒 zombie 由 Loam 回收。
- 其他 Unix 會把 zombie 當成還在執行；`exec_kill`／`KillAll` 最多等 5 秒就回傳。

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

## 指令

透過 `agent.Plugin.Commands` 註冊，行為與對應的工具相同：

```
/exec [-wd <path>] [-t <sec>] [-bg | -detach] cmd
/jobs [id]
/kill <id>
```

`-bg`、`-detach`、`/jobs`、`/kill` 僅在背景模式提供。
