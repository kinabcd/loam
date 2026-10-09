# package agent

`agent` 是 loam 的核心套件：把一個 LLM model 與一組 plugin 組裝成 `Agent`，每次 `Process` 執行一個完整的對話回合（含工具呼叫、串流、壓縮等）。本套件是獨立模組，不依賴 repo 內的其他套件（`oneshot`／`gateway` 等皆為它的呼叫端）。

## `New` 的用法

```go
func New(cfg AgentConfig) (*Agent, error)
```

`New` 只做一件事：把 `AgentConfig` 轉成 `*Agent`，並在呼叫端沒設定時套用預設值。它**不會**讀任何 config 檔或環境變數——model、路徑都必須由呼叫端先解析好再傳進來。

### `AgentConfig` 欄位

| 欄位 | 說明 |
|------|------|
| `Name` | agent 名稱（僅供識別／日誌用） |
| `Workspace` | workspace 的絕對路徑（已解析） |
| `LoamPath` | loam 狀態目錄的絕對路徑（已解析；sessions／MEMORY.md／SOUL.md／skills 都在此下） |
| `Model` | 已建構好的 `provider.LanguageModel`（由呼叫端用 provider 套件建立） |
| `ExtraOptions` | 每輪 `Process` 附加的 `goai.Option`（生成參數，如 temperature／thinking） |
| `ContextWindow` | model 的 context window；`<= 0` 時套用 `DefaultContextWindow`（64000） |
| `Plugins` | plugin 清單，依序執行（見下） |
| `MaxSteps` | 單回合最多 generation step 數；`<= 0` 時套用 `DefaultMaxSteps`（100） |
| `SkipPersist` | `true` 時 state-persisting plugin（如 `SessionPlugin`）不落盤（不存檔、不產生 Summary、不壓縮）；`MemoryPlugin` 的 flush sub-agent 會帶入 |

### 預設值

- `MaxSteps <= 0` → `DefaultMaxSteps`（100）
- `ContextWindow <= 0` → `DefaultContextWindow`（64000，用於 Session 壓縮判斷）

### 範例

```go
store, err := session.NewStore(filepath.Join(loamPath, "sessions"))
if err != nil {
    // ...
}

a, err := agent.New(agent.AgentConfig{
    Name:          "loam",
    Workspace:     workspace,   // 已解析的絕對路徑
    LoamPath:      loamPath,    // 已解析的絕對路徑
    Model:         model,       // 已建構的 provider.LanguageModel
    ExtraOptions:  extraOpts,   // 生成參數（可為 nil）
    ContextWindow: 200000,
    MaxSteps:      100,
    Plugins: []*agent.Plugin{
        agent.NewAgentsMdPlugin(workspace),
        agent.NewSoulPlugin(loamPath),
        agent.NewSkillsPlugin(workspace, loamPath),
        agent.NewExecPlugin(workspace),
        agent.NewFsPlugin(workspace),
        store.NewPlugin(sessionID, 100000, model), // triggerSize = contextWindow/2
    },
})
if err != nil {
    // ...
}
// 需要長期記憶時，再補上依賴 agent 本身的 plugin：
a.Plugins = append(a.Plugins,
    agent.NewMemoryPlugin(a, workspace, loamPath),
)

result, err := a.Process(ctx, "幫我看一下這個 repo 的結構")
if err != nil {
    // ...
}
fmt.Println(result.Text)
```

### Plugin 順序

`Plugins` 依 slice 順序執行所有 hook（`Prompt`／`Tools`／`BuildMessages`／`BeforeChat`／`AfterChat` 等）。慣例上：

1. 不依賴 agent 的 plugin（`AgentsMd`／`Soul`／`Skills`／`Exec`／`Fs`）直接放進 `AgentConfig.Plugins`。
2. 需要 `*Agent` 參數的 plugin（`NewMemoryPlugin`）必須在 `New` 回傳後 `append` 到 `a.Plugins`。

> 註：`SessionPlugin`（session 持久化＋壓縮）不在本套件，而在 `plugins/session` 套件，透過 `session.NewStore(filepath.Join(loamPath, "sessions"))` 取得 `*Store` 後呼叫 `store.NewPlugin(sessionID, triggerSize, model)` 建立，回傳的 `*agent.Plugin` 一樣直接放進 `AgentConfig.Plugins`。

### 執行一個回合

```go
func (a *Agent) Process(ctx context.Context, userInput string, attachments ...Attachment) (*goai.TextResult, error)
```

- `attachments` 可省略；`@檔案` 附件可用 `agent.ParseArgs` 從 CLI 參數解析。
- 若任何 plugin 設了 `HookStreamEvent`，`Process` 走串流路徑（`goai.StreamText`），否則走單次 `GenerateText`。
- `Agent` 本身不保存任何 session 狀態；持久化完全由 `SessionPlugin` 負責。
