# package oneshot

`oneshot` 負責 CLI 單次執行模式（非 `--gateway`）的 config 讀取與對話執行。

## `config.json` 格式

放在 `<config_dir>/config.json`（`-config_dir` 預設 `os.UserConfigDir()/loam`，見 `cmd/loam/README.md`）。

```json
{
  "model": "anthropic-main/sonnet",
  "max_steps": 100,
  "providers": {
    "anthropic-main": {
      "type": "anthropic",
      "base_url": "",
      "api_key": "",
      "models": {
        "sonnet": {
          "id": "claude-sonnet-4-20260101",
          "thinking": { "enabled": true, "budget_tokens": 8192 },
          "context_window": 200000
        },
        "haiku": {
          "id": "claude-haiku-3-5-20241022"
        }
      }
    },
    "loquat-compat": {
      "type": "openai-compat",
      "base_url": "https://loquat.lospot.tw:443/v1",
      "api_key": "<your-api-key>",
      "models": {
        "default": { "id": "gpt-4o" }
      }
    }
  }
}
```

| 欄位 | 說明 |
|---|---|
| `model` | 選擇字串，格式 `<provider key>/<model key>`；`-model` flag 可臨時覆寫 |
| `max_steps` | 最大工具呼叫步數；預設 100 |
| `providers.<key>.type` | `anthropic`／`openai`／`google`／`openai-compat` |
| `providers.<key>.base_url` | 自訂 API endpoint；`openai-compat` 必填，其餘可留空 |
| `providers.<key>.api_key` | API 金鑰；可留空（自動讀取環境變數） |
| `providers.<key>.response_timeout` | 送出請求後等回應開始的秒數，超過就讓該回合以錯誤結束；預設 600。llama.cpp 要處理完整個 prompt（含圖片）才會開始回應 |
| `providers.<key>.idle_timeout` | 回應開始後，最多可以多少秒沒有輸出；預設 300 |
| `providers.<key>.models.<key>.id` | 實際送給 provider 的 model ID |
| `providers.<key>.models.<key>.temperature` | 生成參數；未填則使用 provider 預設值 |
| `providers.<key>.models.<key>.top_p` | 同上 |
| `providers.<key>.models.<key>.max_output_tokens` | 同上 |
| `providers.<key>.models.<key>.thinking` | Anthropic 專屬；`enabled`＋`budget_tokens` |
| `providers.<key>.models.<key>.context_window` | context window（token 數）；影響 Session 壓縮檢查，未填則跳過 |
| `providers.<key>.models.<key>.max_images` | 對話中最多送出幾張圖給模型，較舊的圖改成一行說明；未填則不限（細節見 `agent/README.md` 的 `MaxImages`） |
