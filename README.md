# Loam

輕量、單檔執行、plugin 架構的 LLM agent。

**Loam**，意為「壤土」，是最適合萬物生長的土壤。埋下一顆種子（LLM），施以合適的肥料（plugins），長出專屬於你的 agent。

> [!WARNING]
> 本專案處於重度開發中，API 會經常變動。

- **單檔執行**：一個執行檔，不需要額外的 runtime 或相依套件，Web UI 也內嵌在其中
- **輕量**：用 Go 撰寫；可以在 CLI 單次執行，也可以用 gateway 模式常駐
- **Plugin 架構**：工具、system prompt、指令與 channel（Telegram、Web UI 等）都以 plugin 掛上，可依需求增減或自行實作
- 支援 Anthropic／OpenAI／Google 與 OpenAI 相容的 API
- 內建工具：shell 指令、檔案讀寫與搜尋、長期記憶、技能（`SKILL.md`）、定時任務
- 對話以 session 保存，歷史過大時自動壓縮

## 編譯

```bash
go tool make
```

執行檔會產生在 `out/`（linux-amd64、linux-arm64、windows-amd64）。只編譯目前平台：`go tool make buildcurrent`。

## 使用

### 單次執行

在 `<config_dir>/config.json` 設定 provider 與 model（格式見 `oneshot/README.md`），然後：

```bash
loam "列出目前資料夾的檔案"
loam "這張圖裡有什麼？" @photo.png
```

以 `@` 開頭的參數會當作附件（圖片或音訊）。
`-config_dir` 預設為 `os.UserConfigDir()/loam`。其他 flag（`-model`、`-session`、`-c`、`-mode` 等）見 `cmd/loam/README.md`。

### Gateway 模式

在 `<config_dir>/gateway.json` 設定 provider、channel 與 agent（格式見 `gateway/README.md`），然後：

```bash
loam --gateway
```

Web UI 預設在 `http://localhost:7381`。

## 專案結構

| 位置 | 說明 |
|---|---|
| `cmd/loam/` | CLI 進入點 |
| `agent/` | 核心：model＋plugin 組成的 agent |
| `oneshot/` | CLI 單次執行模式 |
| `gateway/` | gateway daemon 模式 |
| `plugins/` | agent／gateway plugin 與 channel 實作 |

各套件細節見該資料夾的 `README.md`。

## 授權

[MIT](LICENSE)
