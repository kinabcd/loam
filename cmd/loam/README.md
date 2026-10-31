# cmd/loam

`loam` 的 CLI 入口。兩種模式：

- **預設（oneshot）**：送一則訊息給 LLM，取得回應後結束。
- **`--gateway`**：啟動 gateway daemon（見下方）。

## `--gateway` 模式

```
loam --gateway [-config_dir <dir>] [-debug]
```

`--gateway` 必須是第一個參數。啟動後以 daemon 方式運行，直到收到 Ctrl+C（SIGINT）才優雅結束。

| Flag | 說明 |
|---|---|
| `-config_dir` | `gateway.json` 的所在目錄，預設 `os.UserConfigDir()/loam` |
| `-debug` | 開 debug log |

gateway 的設定格式、channel plugin、session 對應等詳見 `gateway/README.md`。

## Flags

| Flag | 說明 |
|---|---|
| `-model <provider>/<model>` | 覆寫 config 頂層 `model` 選擇字串；未提供則用 config 裡的 `model` |
| `-workspace` | 覆寫 workspace（預設 cwd） |
| `-loam-path` | 覆寫 `<loam_path>`（預設 `<workspace>/.loam`），sessions／MEMORY.md／memory/／SOUL.md／`<loam_path>/skills` 都會改用這個路徑 |
| `-mode` | `text`（預設）／`json`／`stream-jsonl` |
| `-session <id>` | 指定/建立 session |
| `-c` | 沿用最後使用的 session（與 `-session` 互斥） |
| `-r` | 列出目前所有 session，列完即結束，不呼叫 LLM；可與 `-mode json` 併用 |

## 輸出模式

### `-mode text`（預設）

只印最終回應文字到 stdout（換行結尾）。工具呼叫在背景自動執行，不額外印出任何過程訊息。

### `-mode json`

輸出單一 JSON 物件到 stdout（無多餘文字，方便 pipe/`jq`），逐步列出每一步的 tool_call／tool_result／usage，最後列出加總 usage：

```json
{
  "type": "result",
  "session_id": "0195f...",
  "text": "最終回應文字（所有 step 累加，不含 thinking）",
  "thinking": "所有 step 的 reasoning/extended thinking 累加文字，沒有則為空字串",
  "finish_reason": "stop",
  "steps": [
    {
      "number": 1,
      "text": "",
      "thinking": "",
      "finish_reason": "tool-calls",
      "tool_calls": [
        { "id": "toolu_01", "name": "exec", "input": { "command": "ls" } }
      ],
      "tool_results": [
        { "tool_call_id": "toolu_01", "name": "exec", "output": "exit: 0 (0.42s)\n─── stdout (512 B) ───\n...", "is_error": false }
      ],
      "usage": {
        "input_tokens": 120, "output_tokens": 30, "total_tokens": 150,
        "reasoning_tokens": 0, "cache_read_tokens": 0, "cache_write_tokens": 0
      }
    },
    {
      "number": 2,
      "text": "檔案列表如上。",
      "thinking": "",
      "finish_reason": "stop",
      "tool_calls": [],
      "tool_results": [],
      "usage": {
        "input_tokens": 160, "output_tokens": 18, "total_tokens": 178,
        "reasoning_tokens": 0, "cache_read_tokens": 0, "cache_write_tokens": 0
      }
    }
  ],
  "usage": {
    "input_tokens": 280, "output_tokens": 48, "total_tokens": 328,
    "reasoning_tokens": 0, "cache_read_tokens": 0, "cache_write_tokens": 0
  }
}
```

### `-mode stream-jsonl`

以 JSONL（每行一個 JSON 物件）即時輸出過程中的 delta，**最後一行**是與 `-mode json` 完全相同結構的聚合結果物件。中間過程每行 `type` 可能為：

| `type` | 說明 | 主要欄位 |
|---|---|---|
| `text_delta` | 文字增量 | `step`、`delta` |
| `thinking_delta` | reasoning 增量 | `step`、`delta` |
| `tool_call` | 工具開始執行 | `step`、`tool_call_id`、`name`、`input` |
| `tool_result` | 工具執行完成 | `step`、`tool_call_id`、`name`、`output`、`is_error` |
| `step_finish` | 一個 step 結束 | `step`、`finish_reason`、`usage` |
| `result` | 全部結束（最後一行） | 與 `-mode json` 全部欄位相同 |

範例（節錄兩行）：

```jsonl
{"type":"tool_call","step":1,"tool_call_id":"toolu_01","name":"exec","input":{"command":"ls"}}
{"type":"tool_result","step":1,"tool_call_id":"toolu_01","name":"exec","output":"...","is_error":false}
```

## `-r`：列出 session

純文字模式（預設）：每行 `<id>\t<updated_at>\t<summary 或第一則 user 訊息前 N 字>`，依 `updated_at` 新到舊排序。

`-r -mode json`：輸出 JSON 陣列：

```json
[
  {
    "id": "0195f...",
    "updated_at": "2026-08-15T10:03:12Z",
    "summary": "討論 Go 工具鏈設定",
    "message_count": 6
  }
]
```

列出時不呼叫 LLM、不建立/修改 session。

## Session 選擇規則

- 未帶 `-session`／`-c`／`-r`：建立新 session。
- 帶 `-session <id>`：用該 ID；若不存在則以該 ID 建立新 session。
- 帶 `-c`：沿用最後使用的 session；若尚無任何 session 則報錯。
- 帶 `-r`：列完即結束。
- `-session`/`-c`/`-r` 互斥；同時給多個視為輸入錯誤，以非 0 狀態碼結束。

## 附件（`@檔案`）語法

`loam` 接受多個 positional 參數，以 `@` 開頭的視為附件，其餘視為文字（依出現順序以空白串接）。附件與文字可任意交錯。

```
loam "@file1.jpg" "what is this"
```

- 路徑可含空白（shell 已把 `"@file 1.jpg"` 當成一個參數）。
- 支援的副檔名：圖片 `.jpg` `.jpeg` `.png` `.gif` `.webp`；音檔 `.mp3` `.wav` `.ogg` `.m4a` `.flac` `.aac` `.wma`。
- 副檔名不在清單內、或檔案不存在／無權限 → 報錯、非 0 狀態碼結束，不呼叫 LLM。
- 若所有參數都是附件（沒有文字），一樣正常送出（模型只看附件）。

## Ctrl+C 取消

執行中按 Ctrl+C 可中斷進行中的 LLM 呼叫／工具執行，不必等整個流程跑完。
