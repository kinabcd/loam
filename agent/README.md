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
| `Params` | 每輪 `Process` 使用的 `provider.GenerateParams`（生成參數，如 temperature／thinking） |
| `ContextWindow` | model 的 context window；`<= 0` 時套用 `DefaultContextWindow`（64000） |
| `Plugins` | plugin 清單，依序執行（見下） |
| `MaxSteps` | 單回合最多 generation step 數；`<= 0` 時套用 `DefaultMaxSteps`（100） |
| `MaxImages` | 歷史中最多送出幾張圖給 model；`<= 0` 表示不限（見 `Process`） |
| `InsertedInput` | 可選；回傳回合進行中使用者插入的訊息。每一步的 tool result 接上後呼叫，回傳的訊息以 user 訊息接在 tool result 後面，跟下一步一起送出（沒有下一步就不會被取用） |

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
    Params:        params,      // 生成參數（可為零值）
    ContextWindow: 200000,
    MaxSteps:      100,
    Plugins: []*agent.Plugin{
        agentsmd.NewPlugin(workspace),
        soul.NewPlugin(loamPath),
        skills.NewPlugin(workspace, loamPath),
        exec.NewPlugin(workspace, nil),
        fs.NewPlugin(workspace),
        store.NewPlugin(sessionID),
        memory.NewPlugin(workspace, loamPath, sessionID),
    },
})
if err != nil {
    // ...
}

result, err := a.Process(ctx, "幫我看一下這個 repo 的結構")
if err != nil {
    // ...
}
fmt.Println(result.Text)
```

### Plugin 順序

`Plugins` 依 slice 順序執行所有 hook（`Prompt`／`Tools`／`BuildMessages`／`BeforeChat`／`AfterChat` 等），system prompt 也依這個順序串接。

## `Plugin`

一個 `Plugin` 是一組可選的 hook，`Agent` 在每個回合的固定節點上依序呼叫它們。所有欄位皆為可選（nil 即跳過）：

```go
type Plugin struct {
    Prompt            func() string
    Tools             func() []Tool
    Commands          func() []Command
    HookBuildMessages func(ctx context.Context, messages Messages) Messages
    HookBeforeChat    func(ctx context.Context, req *TurnRequest)
    HookBeforeStep    func(ctx context.Context, step int, messages Messages) Messages
    HookStepDelta     func(ctx context.Context, step int, thinking string, text string)
    HookStepFinish    func(ctx context.Context, step StepResult)
    HookBeforeToolCall func(ctx context.Context, step int, tool Tool, toolCall ToolCall)
    HookAfterToolCall func(ctx context.Context, step int, result ToolResult)
    HookInsertInput   func(ctx context.Context, step int, text string)
    HookAfterStep     func(ctx context.Context, info AfterStepInfo) Messages
    HookAnswer        func(ctx context.Context, result *TurnResult)
    HookAfterChat     func(ctx context.Context, req *TurnRequest, result *TurnResult)
}
```

hook 收到的 `ctx` 實際上是 `agent.Context`，除了 `context.Context` 之外還提供：

- `EmitBeforeCompacting(messages)`：通知各 plugin 的 `HookBeforeCompacting`。
- `Turn()`：進行中的 `TurnRequest`，在 `Process` 之外為 nil。
- `Fork(req, history, prompt, maxSteps)`：用進行中回合的 agent 執行 `Agent.Fork`，在 `Process` 之外回傳錯誤。

`HookAfterStep` 收到的 `AfterStepInfo`：

```go
type AfterStepInfo struct {
    Step             int
    Messages         Messages
    ContextTokens    int
    HighContextUsage bool
}
```

- `Step`：剛完成的 step 編號（1 起算）。
- `Messages`：目前的歷史（已含本 step 的 round-trip）；hook 回傳值取代它。
- `ContextTokens`：本 step 的 context token 用量（input + cache read + cache write + output），由 loop 計算後傳上層。
- `HighContextUsage`：`ContextTokens` 是否已達 `ContextWindow - 2*MaxOutputTokens`（多留一份輸出空間給壓縮前的 fork），由 `Agent` 層計算（loop 不知道 `ContextWindow`），可據此決定要不要壓縮。

各 hook 的用途：

| Hook | 說明 |
|---|---|
| `Prompt` | 串接所有 plugin 的輸出，作為 system prompt |
| `Tools` | 提供本回合可用的 `Tool` |
| `Commands` | 提供本 plugin 處理的 slash command；觸發時直接執行、跳過 LLM 呼叫（`HookBeforeChat` 仍會先執行） |
| `HookBuildMessages` | 送出請求前可修改要送出的歷史（`SessionPlugin` 用它從 store 重新載入 session） |
| `HookBeforeChat` | 收到本回合的 `*TurnRequest`（`req.Text()` 取使用者輸入文字）；要改寫歷史就直接改 `req.InitMessages`。要跳過 LLM 直接回應請改用 `Commands` |
| `HookBeforeStep` | 每個 step 的 model call 前觸發（含第一個 step）；回傳值取代歷史，可用來附加／改寫 |
| `HookStepDelta` | `Process` 一律走 `DoStream`；任一 plugin 設定後，每個 text／thinking 增量都會餵給所有設定的 hook。每次呼叫 `thinking` 與 `text` 必有一個不為空 |
| `HookStepFinish` | 每個 generation step 完成後觸發 |
| `HookBeforeToolCall` | 每個工具執行前觸發，帶上該工具的 `Tool` 定義與 `ToolCall` |
| `HookAfterToolCall` | 每個工具執行完、`ToolResult` 建好後觸發；純觀察用，無法修改結果。provider 端執行的工具（如 Anthropic web_search）不會觸發 |
| `HookInsertInput` | `InsertedInput` 取得的每則訊息接到 tool result 後面時觸發 |
| `HookAfterStep` | 每個 step 的 round-trip 併入歷史後觸發（含最後一個無 tool 的 step）；收到 `AfterStepInfo`（step、messages、`ContextTokens`、`HighContextUsage`），回傳值取代歷史，可用來壓縮／改寫 |
| `HookAnswer` | 模型答案併入歷史後、`HookAfterChat` 之前觸發 |
| `HookAfterChat` | 接收 `*TurnRequest` 與 `*TurnResult`（最終歷史在 `result.FinalMessages`，可能已被 `HookAfterStep` 壓縮／改寫），供持久化／記憶類 plugin 使用 |

## `Command`

```go
type Command struct {
    Name        string
    Description string
    Run         func(ctx Context, req *TurnRequest) string
}
```

- `Name`：觸發用的指令名（不含前導 `/`），例如 `"exec"` 對應 `/exec`。
- `Description`：說明指令用法。
- `Run`：實際執行的函式；`req` 帶本回合的使用者訊息與歷史（`req.Text()` 取輸入文字），指令可直接改寫 `req.InitMessages`（例如 `/compact`），回傳字串直接顯示給使用者。

`Process` 先執行 `HookBeforeChat`，再檢查使用者輸入：第一個空白分隔的字若以 `/` 開頭且與某個 `Name` 相符，就跳過 LLM 呼叫，改由該 `Command.Run` 處理。多個 plugin 提供同名指令時，slice 順序靠前者生效。指令結果仍會走 `HookBeforeStep`／`HookStepDelta`／`HookStepFinish`／`HookAfterStep`／`HookAnswer`／`HookAfterChat`，所以 session 持久化等 hook 照常運作。

## `Messages`

```go
type Messages []Message // 對話歷史（含 tool_use/tool_result）

type Message struct {
    Role    Role   // system／user／assistant／tool
    Content []Part
    Time    time.Time // 訊息建立的時間
}

type Part struct {
    Type            PartType // text／reasoning／image／tool-call／tool-result／file
    Text            string
    URL             string
    MediaType       string
    Filename        string
    Path            string // image／file 讀自的檔案
    ToolCallID      string
    ToolName        string
    ToolEmoji       string // tool 的顯示圖示，只在 tool-call 上
    ToolInput       json.RawMessage
    ToolOutput      string
    ProviderOptions map[string]any
}
```

`Part` 除了 `Type` 以外的欄位都是可選的，存成 JSON 時沒有值的欄位不會寫出，例如文字訊息只有 `{"type":"text","text":"..."}`。

從檔案讀進來的附件（`Attachment.Path` 有值，例如 `@檔案` 或以路徑傳入的 media）會記下 `Path`，存成 JSON 時不寫 `URL`（data URI）。`Process` 在 `HookBuildMessages` 之後依 `Path` 重新讀檔補回 `URL`，所以這些檔案要留著；讀不到的附件會換成 `[attachment unavailable: <路徑>]` 文字。


- `AppendUser(text, attachments...)`：把使用者輸入與附件組成一則訊息併入歷史。
- `AppendUser`、`AppendAssistant`、`AppendTool` 與 tool loop 產生的訊息都會記下建立時間（系統時區）。

送給模型時，只有 user 訊息的時間會出現，以 `[2026-11-21 14:03 Sat +08:00]` 的形式放在內容前面，讓模型知道現在時間與訊息間隔；時間以記錄時的時區呈現，重送歷史時內容不變。助手和工具訊息的時間只存在歷史中，不會送給模型。
- `LastUserText()`：回傳最近一則使用者訊息的文字；沒有時回傳空字串。
- `LastText()`：回傳最後一則訊息的文字；歷史為空或該訊息沒有文字時回傳空字串。

## `TurnRequest`

```go
type TurnRequest struct {
    ID             string
    RequestMessage Message
    InitMessages   Messages
    SystemPrompt   string
    Tools          []Tool
}
```

`HookBeforeChat`／`HookAfterChat` 的輸入。

- `ID`：UUIDv7，標識本回合；`TurnResult` 帶上相同的值。
- `RequestMessage`：啟動本回合的使用者訊息。
- `InitMessages`：初始歷史（含 `RequestMessage`）。`BeforeChat` hooks 直接改寫它；tool loop 開始後不可變，最終歷史在 `TurnResult.FinalMessages`。
- `SystemPrompt`：由所有 plugin 串接而成的 system prompt。
- `Tools`：本回合可用的工具。
- `Text()`：`RequestMessage` 的文字部分串接。

## `TurnResult`

```go
type TurnResult struct {
    ID               string
    Steps            []StepResult
    TotalUsage       provider.Usage
    FinishReason     provider.FinishReason
    Response         provider.ResponseMetadata
    ProviderMetadata map[string]map[string]any
    Sources          []provider.Source
    StepsExhausted   bool
    ResponseMessages Messages
    FinalMessages    Messages
}
```

`Process` 的回傳值。

- `ID`：與 `TurnRequest.ID` 相同的 UUIDv7。
- `Text()`：所有 step 的 `Text` 串接。
- `Reasoning()`：所有 step 的 `Reasoning` 串接；未啟用 reasoning 時為空。
- `FinalMessages`：本輪最終歷史（初始歷史＋本輪 round-trips，可能已被 hook 壓縮／改寫）；`HookAfterChat` 讀它取得最終歷史。

## `StepResult`

```go
type StepResult struct {
    Content          []Part
    Number           int
    Text             string
    Reasoning        string
    ToolCalls        []ToolCall
    ToolResults      []ToolResult
    FinishReason     provider.FinishReason
    Usage            provider.Usage
    Response         provider.ResponseMetadata
    ProviderMetadata map[string]map[string]any
    Sources          []provider.Source
}
```

tool loop 中單一 generation step 的結果。

## `ToolCall` / `ToolResult`

```go
type ToolCall struct {
    ID       string
    Name     string
    Emoji    string // tool 的顯示圖示
    Input    json.RawMessage
    Metadata map[string]any
}

type ToolResult struct {
    ToolCallID string
    ToolName   string
    Output     string
    Error      error
    IsError    bool
}
```

`ToolCall` 是模型請求的一次工具呼叫；`ToolResult` 是該次呼叫的執行結果（`Output` 是送回模型的字串，失敗時為 `"error: <message>"`）。

## `Process`

```go
func (a *Agent) Process(ctx context.Context, userInput string, attachments ...Attachment) (*TurnResult, error)
```

- `attachments` 可省略；`@檔案` 附件可用 `agent.ParseArgs` 從 CLI 參數解析。
- `Process` 一律透過 `provider.LanguageModel.DoStream` 驅動 tool loop（見 `agent/loop.go`）；若任何 plugin 設了 `HookStepDelta`，串流增量會轉發給 hook，否則只消費不轉發。
- `Agent` 本身不保存任何 session 狀態；持久化完全由 `SessionPlugin` 負責。
- 設了 `MaxImages` 時，歷史中的圖超過上限，最舊的圖在送出時改成一行說明（有檔案路徑時附上，讓 model 需要時再讀一次）；存下的歷史不變。每次省略半個上限的張數，所以送出的歷史在兩批之間只會往後增加，provider 的 prompt cache 不會每步都失效。`Fork` 也套用同樣的限制。
- tool 執行後的下一次 model 呼叫因 context 不足失敗（`*goai.ContextOverflowError`）時，把這一輪超過 1000 字元的 tool output 各寫成一個檔案（`<loam_path>/tool-output/`，保留七天），歷史中只留頭尾各 250 字元與檔案路徑，然後重試一次。沒有可替換的 output 或重試仍失敗，就照一般的 model 錯誤處理。`ResponseMessages` 仍保留完整 output；`Fork` 不套用。
- model 呼叫失敗時，錯誤訊息（`發生錯誤：...`）成為該回合的回覆，已完成的步驟保留，`Process` 仍回傳該錯誤。
- `ctx` 被取消時回合中斷：不再發起新的 model 呼叫，以 `InterruptedReply`（`（使用者中斷了這個回合）`，留在歷史中讓 model 知道工作停下的原因）結束，已完成的步驟保留；`HookAnswer`／`HookAfterChat` 改用不會被取消的 context 照常執行（回覆、存檔），`Process` 回傳 `context.Canceled`。
- 每個回合結束時印一行 `Info` 等級的 `turn finished` log，帶 `reason` 與整個回合的 token 用量（`input_tokens`／`cache_read_tokens`／`cache_write_tokens`／`output_tokens`）。`reason` 是最後一步的 finish reason（例如 `stop`、`length`），或 `max_steps`（步數用完）、`interrupted`、`error`（附 `error` 欄位）、`command`（觸發指令，沒有呼叫模型）。

## `Fork`

```go
func (a *Agent) Fork(ctx context.Context, req *TurnRequest, history Messages, prompt string, maxSteps int) (*TurnResult, error)
```

沿用某個回合的 system prompt、tools 與歷史，在後面接上 `prompt` 另跑一段，讓請求與該回合共用 prompt cache（例如壓縮前的記憶整理）。

- 不執行任何 plugin hook，也不會存回 session。
- 要限制 fork 能做的事時，傳入 `req` 的副本並包裝 `Tools` 的 `Execute`；工具定義（名稱、描述、schema、順序）要維持不變，否則 cache 對不上。
- Model 與 `Params` 用 `a` 自己的。

## 製作一個新的 Plugin

在 `plugins/` 下建一個獨立套件，提供 `NewPlugin(...) *agent.Plugin`，只填需要的 hook（其餘留 nil 即跳過），再放進 `AgentConfig.Plugins`。最簡單的例子——只貢獻 system prompt：

```go
func NewPlugin(path string) *agent.Plugin {
    return &agent.Plugin{
        Prompt: func() string {
            data, err := os.ReadFile(path)
            if err != nil {
                return ""
            }
            return "# " + path + "\n" + string(data)
        },
    }
}
```

提供工具時，用 `agent.NewTool[In](...)` 泛型建構子（自動產生 schema 與 unmarshal）填進 `Tools`：

```go
func NewPlugin(workingDir string) *agent.Plugin {
    return &agent.Plugin{
        Tools: func() []agent.Tool {
            return []agent.Tool{
                agent.NewTool[MyInput](
                    "my_tool",
                    "這個工具做什麼",
                    func(ctx context.Context, in MyInput) (string, error) {
                        // ...
                    },
                ),
            }
        },
    }
}
```

## 內建 Plugins

agent plugin 各自是 `plugins/` 下的獨立套件，皆提供 `NewPlugin(...) *agent.Plugin`（`session` 例外，見下）：

| Plugin | 位置 | 說明 |
|---|---|---|
| `agentsmd` | `plugins/agentsmd/` | 讀 `<workspace>/AGENTS.md`，作為 `Prompt()` 內容 |
| `soul` | `plugins/soul/` | 讀 `<loam_path>/SOUL.md`，作為 `Prompt()` 內容 |
| `skills` | `plugins/skills/` | 掃描 `<loam_path>/skills` 與 `<workspace>/.agents/skills` 的技能清單，作為 `Prompt()` 內容；同名技能以 `.agents/skills` 為準 |
| `memory` | `plugins/memory/` | 長期記憶＋每日筆記；詳見該套件 README.md |
| `exec` | `plugins/exec/` | `exec`（shell 執行，預設 5 分鐘 timeout，輸出純文字並截斷） |
| `fs` | `plugins/fs/` | `read`／`write`／`edit` 檔案工具 |
| `session` | `plugins/session/` | session 持久化：載入／存檔、compaction、Session Summary |
| `show` | `plugins/show/` | `show_to_user`（把檔案給使用者看）；只有 gateway 掛上 |

`session` 的 plugin 由 `*Store` 建立：`store.NewPlugin(sessionID)`。壓縮由 agent 的 `HighContextUsage` 訊號驅動（context token 數達到 `ContextWindow - 2*MaxOutputTokens`），不需要 `triggerSize`。

**執行安全性**：所有工具（`exec`／`read`／`write`／`edit`）皆**不經確認、自動執行**。若之後需要權限閘門（allowlist／confirmation），可透過 `HookBeforeToolCall`／`HookAfterToolCall` hook 擴充。
