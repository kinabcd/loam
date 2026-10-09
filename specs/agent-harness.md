# Loam Agent Harness 計劃書

狀態：**已實作**，並持續依 gateway（`specs/gateway.md`）真實使用中發現的問題修正。`agent/` 與 `cmd/loam/` 已依本文件寫完，通過 `go build`／`go vet`／`gofmt`／`go test ./...`，並對 `openai-compat`（`https://loquat.lospot.tw/v1`）跑過真實端到端驗證（text／json／stream-jsonl 三種模式、多輪 `-c` 延續、`-r`、工具呼叫、記憶寫入皆手動驗證過）。
範圍：`cmd/loam` CLI 入口 + `agent/` 套件（對話歷史／工具使用／記憶／技能／AGENTS.md 載入）

`channels/`（Telegram 等）**完全不使用、不參考**——本實作不 import、不修改、不依賴 `channels/` 內任何內容。

## 1. 已確認的決策

| 議題 | 決策 |
|---|---|
| LLM 供應商 | 可設定供應商／模型，透過 config 檔或 flag 選擇（非單一硬編碼供應商）；且**必須**支援 OpenAI v1 相容 API（自訂 `base_url`／`api_key`） |
| workspace 位置（AGENTS.md／memory／skills） | 兩者都要：預設用執行時的 cwd，也可透過 flag 覆寫 |
| 對話歷史持久化 | 需要持久化 session，存於 `<loam_path>/sessions/` 下；支援多 session；`--session <id>`／`-c`（沿用最後使用的 session）／`-r`（列出所有 session）；預設建立新 session；ID 用 UUIDv7 |
| 內建工具 | exec／read／write／edit；所有工具皆**不經確認、自動執行** |
| Provider／Model 設定 | config 需支援多組 providers，每組 provider 下可設定多組 models；用 `<provider>/<model>` 字串選擇要執行的組合；`-model` flag 可臨時覆寫 |
| JSON 輸出內容 | `-mode json` 需列出每一步的 tool_call／tool_result／usage，最後再列出加總 usage；新增 `-mode stream-jsonl`，以 JSONL 逐步輸出 delta，最後一行為完整聚合結果（同 `-mode json` 的物件） |
| `-r`（列出 session） | 需列出 ID、上次使用時間、簡短 summary（無 summary 則顯示第一則 user 訊息）；支援 `-r -mode json` |
| 生成參數預設值 | 預設不在 request 中帶入任何值（交由 LLM server 自己的預設值決定）；只有 config／flag 明確指定時才在 request 中帶入 |
| MaxSteps | 由 config 指定（頂層欄位），未指定則預設 100；`MemoryPlugin` 的 flush 子 Agent 使用**自己獨立**的 MaxSteps（固定 20），不受此 config 影響 |
| Session Summary | 每輪對話結束後自動產生一句話摘要存入 `Session.Summary`；該次生成呼叫強制停用 thinking |
| Memory／SOUL.md 位置 | 記憶檔放在 `<loam_path>/MEMORY.md`、`<loam_path>/memory/YYYY-MM/YYYY-MM-DD.md`；另讀取 `<loam_path>/SOUL.md` 作為 system prompt 的一部分 |
| Skills 位置 | 技能改為掃描兩個目錄取聯集：`<loam_path>/skills` 與 `<workspace>/.agents/skills`；同名技能以後者（`.agents/skills`）為主 |
| `.loam` 位置可覆寫 | 新增 `-loam-path` flag，覆寫 `<loam_path>`（預設 `<workspace>/.loam`）；`<workspace>/.agents/skills` 不受此 flag 影響 |
| 附件（`@檔案`） | `loam "@file1.jpg" "what is this"` 這種語法可夾帶檔案（圖片或音檔），`@` 後面即為檔案路徑（可含空白，因為 shell 已把它當一個 argv）；見 7.6 |
| Session 壓縮 | 每輪 `Process()` 結束後檢查歷史 token 數是否超過 model context window 的一半，超過就自動壓縮成摘要；model 未設定 context window 時跳過檢查；見 4.2 |

## 2. 套件與檔案配置

核心邏輯統一放在 `package agent`（`agent/` 目錄）；provider/model 設定與 oneshot 執行邏輯放在 `package oneshot`（`oneshot/` 目錄，import path `github.com/kinabcd/loam/oneshot`）。`cmd/loam/` 只負責 flag 解析、slog 設定，並呼叫 `oneshot.Run`。**不 import `channels/`。**

文中的 `<loam_path>` 代表 loam 的狀態目錄（sessions／MEMORY.md／memory/／SOUL.md／skills 都在此之下），**預設為 `<workspace>/.loam`**，可用 `-loam-path` flag 覆寫成任意路徑（見 6.3）；`<workspace>/.agents/skills` 則固定相對於 workspace，不受 `-loam-path` 影響。

```
agent/
  agent.go             // Agent、New()、Process()、DefaultContextWindow／DefaultMaxSteps
  messages.go          // Messages 型別（[]provider.Message）＋AppendUser／AppendResult 訊息組裝邏輯
  plugin.go            // Plugin 型別定義（Prompt/Tools/HookBuildMessages/HookBeforeChat/HookStreamEvent/HookToolCall/HookStepFinish/HookAnswer/HookAfterChat）＋Plugins 型別與各 hook 的迴圈 method
  plugin_exec.go        // ExecTool
  plugin_fs.go          // ReadTool／WriteTool／EditTool
  plugin_memory.go      // MemoryPlugin（長期記憶/每日筆記，路徑在 <loam_path>/ 下）
  plugin_skills.go      // SkillsPlugin（掃描 <loam_path>/skills 與 <workspace>/.agents/skills 兩個目錄並合併）
  plugin_agentsmd.go    // AGENTS.md 載入 plugin
  plugin_soul.go        // SOUL.md 載入 plugin（<loam_path>/SOUL.md，作為 system prompt 一部分）
  attachment.go         // Attachment 型別本身＋@檔案 附件解析：讀檔、副檔名判斷圖片/音檔、base64 data URI 組裝（見 7.6，獨立實作，不 import channels/）
  *_test.go

plugins/session/       // 獨立套件（import path github.com/kinabcd/loam/plugins/session），import agent 但不被 agent import
  session.go           // Session、NewSessionID（UUIDv7）、SessionMeta、oneLine
  store.go             // Store（sessions 目錄管理：Load/LastID/Save/List）、NewPlugin（建立 SessionPlugin）、ErrNoLastSession
  plugin.go            // SessionPlugin：session 持久化＋Session Summary＋壓縮（context 大小檢查、觸發壓縮呼叫、改寫 Messages，見 4.2）
  *_test.go

oneshot/
  config.go            // Config 檔讀取、多 provider/多 model 解析、goai model 建構
  run.go               // Run(ctx, Options)：store/config/model/agent 組裝、三種輸出模式、JSON 輸出形狀
  *_test.go

cmd/loam/
  main.go              // --gateway 分流、fatal／printVersion
  oneshot.go           // flag 解析、slog 設定、參數驗證，呼叫 oneshot.Run
  gateway.go           // --gateway 入口（見 specs/gateway.md）
```

`agent/` 是獨立模組、不 import 其他 repo 套件；`plugins/session` 反向 import `agent`（使用 `agent.Plugin`／`agent.Messages`）。呼叫端（`oneshot`／`gateway`）同時 import 兩者。

`agent.Agent.Process()` 的輸入介面設計上不會與任何 channel 概念耦合（單純 `context.Context` + 使用者輸入字串），未來若要接其他管道（含 `channels/`）可在該套件自行轉呼叫，但**不是本計劃的實作範圍**。

## 3. 核心型別設計

### 3.1 `goai` 對應關係（已讀取 `goai@v0.10.1` 原始碼確認）

- LLM 呼叫的核心回傳型別是 `*goai.TextResult{Text, Reasoning, ToolCalls, Steps, TotalUsage, FinishReason, ResponseMessages}`，**`-mode text`／`-mode json` 用 `goai.GenerateText(ctx, model, opts...)` 同步取得；`-mode stream-jsonl` 用 `goai.StreamText(ctx, model, opts...)` 取得 `*goai.TextStream`，逐步消費完再呼叫 `stream.Result()`（配合 `stream.Err()` 判斷是否出錯）拿到的也是同一種 `*goai.TextResult`**（多步驟工具迴圈時內部走 `streamWithToolLoop`，`TextResult.Steps` 的結構與 `GenerateText` 完全一致）。`Text`／`Reasoning` 是**所有 step 串接後**的結果（`buildTextResult` 逐 step 累加字串），`Steps[i]` 則保留每一步各自的 `Text`／`Reasoning`／`ToolCalls`／`ToolResults`／`Usage`／`FinishReason`。這代表 `-mode json` 與 `-mode stream-jsonl` 最後一行的 `{"type":"result",...}` 物件（見 7.2、7.3）可以共用同一套「從 `*TextResult` 組 JSON」程式碼，串流模式不需要另外刻一套聚合邏輯。
- 工具用 `goai.Tool{Name, Description, InputSchema json.RawMessage, Execute func(ctx, json.RawMessage) (string, error)}`，或用 `goai.NewTool[In](...)` 泛型建構子（自動產生 schema + unmarshal）。**Plugin 不需要自訂 Tool 型別，直接用 `goai.Tool`**。
- 多輪工具呼叫由 `goai.WithMaxSteps(n)` 驅動自動迴圈（model 要求呼叫工具 → 內部執行 → 再送回模型），不需要我們手刻迴圈；此設定同時適用 `GenerateText` 與 `StreamText`。
- Thinking／Extended Reasoning 透過 `goai.WithProviderOptions(map[string]any{"thinking": map[string]any{"type": "enabled", "budgetTokens": N}})`（Anthropic 系）取得，結果會出現在 `TextResult.Reasoning`／每個 `Steps[i].Reasoning`（`GenerateText`／`StreamText` 皆同）。
- `-mode stream-jsonl` 逐行輸出的 delta 由兩種來源驅動：(a) 消費 `stream.Stream()` 拿到的 `provider.StreamChunk`——`ChunkText`→`text_delta`、`ChunkReasoning`→`thinking_delta`；(b) 註冊 `goai.WithOnToolCallStart`／`goai.WithOnToolCall`／`goai.WithOnStepFinish` 等 hook（詳見 `hooks.go`），在對應時機分別輸出 `tool_call`／`tool_result`／`step_finish` 行——這些 hook 在 `StreamText` 內部的工具迴圈裡同步觸發，不必自己從 chunk 反推工具細節。串流結束後呼叫 `stream.Result()` 取得完整 `*TextResult`（見上一點），組出最後一行的聚合結果。`-mode text`／`-mode json` 則不需要真的走串流，同步 `goai.GenerateText` 拿到的 `TextResult.Steps` 已經有完整每步資訊，直接組 JSON 即可。
- Provider 建構統一透過各 provider 子套件的 `Chat(modelID string, opts ...) provider.LanguageModel`。標準供應商（`anthropic`／`openai`／`google`）各自有專屬子套件；**OpenAI v1 相容 API** 則用 goai 內建的通用相容供應商 `github.com/zendev-sh/goai/provider/compat`：`compat.Chat(modelID, compat.WithBaseURL(url), compat.WithAPIKey(key))`。已確認可用下列設定驗證：`base_url="https://loquat.lospot.tw:443/v1"`、`api_key="<your-api-key>"`。
- 多模態附件（圖片／音檔，見 7.6）用 `provider.Part{Type: PartImage, URL: "data:...;base64,..."}` 或 `provider.Part{Type: PartFile, MediaType: ..., URL: "data:...;base64,..."}` 表示；`compat`／`openai` 底層的 `internal/openaicompat` 轉換邏輯會把 `data:` URL 的 `PartImage` 轉成 `image_url`、`PartFile`（音檔 MediaType）轉成 `input_audio`，這是 goai 既有邏輯，我們只需要組出正確的 `Part`，不用自己刻協議轉換。

### 3.2 `agent.Plugin`

```go
type Plugin struct {
    Prompt          func() string
    Tools           func() []goai.Tool
    HookBuildMessages func(ctx context.Context, messages Messages) Messages
    HookBeforeChat  func(ctx context.Context, messages Messages) (response string, skip bool)
    HookStreamEvent func(ctx context.Context, ev StreamEvent)
    HookToolCall    func(ctx context.Context, info goai.ToolCallStartInfo)
    HookStepFinish  func(ctx context.Context, step goai.StepResult)
    HookAnswer      func(ctx context.Context, result *goai.TextResult)
    HookAfterChat   func(ctx context.Context, messages Messages, result *goai.TextResult, skipPersist bool)
}
```

各欄位皆為可選（nil 即跳過），`Plugins`（`[]*Plugin`）提供對應的迴圈 method（`Prompt()`／`Tools()`／`StreamHooks()`／`ToolCall()`／`StepFinish()`／`BuildMessages()`／`BeforeChat()`／`Answer()`／`AfterChat()`），`Process` 只呼叫這些 method。重點欄位：

- `HookBuildMessages`：送出請求前可修改要送出的歷史（`SessionPlugin` 用它從 store 重新載入 session）。
- `HookBeforeChat`：回傳 `skip=true` 時以回傳字串當回應、跳過 LLM 呼叫。
- `HookStreamEvent`：任一 plugin 設定後，`Process` 改走串流路徑（`goai.StreamText`），每個事件（見 7.3）都會餵給所有設定的 hook。
- `HookToolCall`：每個工具執行前觸發（串流／非串流皆然），供 channel plugin（如 gateway 的 Telegram reply plugin）顯示「正在執行某工具」給使用者。
- `HookStepFinish`：每個 generation step 完成後觸發（串流／非串流皆然），`step` 含 step 編號、該 step 的文字／reasoning、要求的 tool calls、finish reason 與 usage（注意 goai 的 `OnStepFinish` 在該 step 的工具執行前觸發，所以 `step.ToolResults` 恆為空）。
- `HookAnswer`：模型答案併入歷史後、壓縮／摘要／存檔／`HookAfterChat` 之前觸發，讓需要盡快拿到答案的 plugin（如 gateway 送回覆）不必等 `AfterChat` 的慢速 housekeeping。
- `HookAfterChat`：接收本輪完整 `Messages` 與 `*goai.TextResult`，讓 `SessionPlugin` 持久化、`MemoryPlugin` 視 token 用量決定是否 flush；`skipPersist` 為 true 時（只有 `MemoryPlugin` 的 flush sub-agent 會遇到）代表這輪完全在記憶體執行，持久化類 plugin 應直接回傳。

### 3.3 `agent.Messages` / `session.Session`

`Messages` 留在 `agent`（`agent/messages.go`）；`Session` 在 `plugins/session`（`plugins/session/session.go`，`Messages` 欄位型別為 `agent.Messages`）。

```go
// agent/messages.go
type Messages []provider.Message // 對話歷史（含 tool_use/tool_result）

func (m *Messages) AppendUser(text string, attachments ...Attachment) error // 組 PartText+PartImage/PartFile 併入歷史（見 4、7.6）；讀附件失敗時回傳 error
func (m *Messages) AppendResult(result *goai.TextResult)                    // 併入 result.ResponseMessages

// plugins/session/session.go
type Session struct {
    ID        string         // UUIDv7
    CreatedAt time.Time
    UpdatedAt time.Time
    Summary   string         // 一句話簡短摘要，每輪 Process() 結束後自動生成（見 4.1）
    Messages  agent.Messages // 完整對話歷史
}
```

**持久化格式**：每個 session 存成一個 JSON 檔 `<loam_path>/sessions/<uuid>.json`：

```json
{
  "id": "0195f...",
  "created_at": "2026-08-15T10:00:00Z",
  "updated_at": "2026-08-15T10:03:12Z",
  "summary": "",
  "messages": [ /* []provider.Message，原生可 json.Marshal */ ]
}
```

`provider.Message` / `provider.Part` 本身欄位皆為 exported、可直接序列化（`ToolInput` 為 `json.RawMessage`），不需額外轉換層。

**「最後使用的 session」追蹤**：在 `<loam_path>/sessions/LAST` 存一行純文字（session UUID），每次成功建立/選擇 session 後更新。`-c` 讀取此檔案。

### 3.4 Session Store（`plugins/session/store.go`）

```go
func NewStore(storePath string) (*Store, error)       // 建立 storePath 目錄（呼叫端先算好 <loam_path>/sessions）

type Store struct{ dir string } // storePath（即 <loam_path>/sessions）

func (s *Store) Load(id string) (*Session, error)     // 讀取既有檔；若不存在 → 依照決策以該 ID 建立新 session
func (s *Store) LastID() (string, error)              // 讀 LAST 檔回傳 ID；尚無 session 時回傳 ErrNoLastSession
func (s *Store) Save(sess *Session) error             // 寫入 session 檔並更新 LAST 指標
func (s *Store) List() ([]SessionMeta, error)         // 給 -r 用：ID、更新時間、訊息數、summary/第一句使用者輸入摘要
func (s *Store) NewPlugin(sessionID string, triggerSize int, model provider.LanguageModel) *agent.Plugin
                                                     // 建立綁定該 Store 的 SessionPlugin（session 持久化＋壓縮）
```

## 4. `agent.Agent` 與 `Process`

```go
type Agent struct {
    Name          string
    Workspace     string
    LoamPath      string
    Model         provider.LanguageModel
    ExtraOptions  []goai.Option // 由 model 設定（thinking/temperature/...）預先組好的 goai.Option，只包含明確指定的項目（見 6.5），Process 呼叫 GenerateText/StreamText 時原樣附加
    ContextWindow int           // 來自 ModelConfig.ContextWindow（見 6.4），組裝時若未設定已預設成 64000，這裡一定 > 0；只用於 MemoryPlugin 的 flush 判斷（見第 5 節），Session 壓縮的 triggerSize 是呼叫端另外傳的（見 4.2）
    Plugins       Plugins // 具名型別（[]*Plugin），Process 裡的各 hook 迴圈是它的 method（見 plugin.go）
    MaxSteps      int // 對應 goai.WithMaxSteps，來自 config 頂層 max_steps，未設定則 100

    // skipPersist（內部欄位，由 AgentConfig.SkipPersist 帶入）：為 true 時 Process
    // 完全不落盤（不存檔、不產生 Session Summary、不做壓縮檢查），只在記憶體裡跑完一輪。
    // 唯一用途是 MemoryPlugin 的 flush sub-agent（見第 5 節）：它用本輪訊息的 snapshot
    // 當 context，但如果照正常流程存檔，就會把 flush 這輪的內容（讀寫記憶檔的工具呼叫）
    // 覆寫回真正的 session 檔案，連 Session.Summary 都會被換成在講「寫了什麼記憶」而不是
    // 使用者實際聊的內容。
    skipPersist bool
}
```

`Agent` 本身**不持有任何 session／持久化狀態**——`Process` 只在呼叫期間用一個本地的 `Messages` slice 承載訊息，歷史的載入與存檔完全交給 `SessionPlugin`（見 3.4、4.1、4.2）。

```go
// AgentConfig 是組出一個 Agent 所需的所有輸入，由 oneshot.Run（見 6.5）解析 flag／config.json
// 後組裝；Workspace／LoamPath 已經是解析完 -workspace／-loam-path 後的絕對路徑，Model／
// ExtraOptions／ContextWindow 已經是 BuildModel（見 6.4）與生成參數轉換（見 6.5）後的結果，
// New 不再重新讀取 config 檔或環境變數。
type AgentConfig struct {
    Name          string
    Workspace     string
    LoamPath      string
    Model         provider.LanguageModel
    ExtraOptions  []goai.Option
    ContextWindow int
    Plugins       Plugins
    MaxSteps      int
    SkipPersist   bool // true 時 state-persisting plugin（如 SessionPlugin）不落盤；MemoryPlugin 的 flush sub-agent 用（見第 5 節）
}

func New(cfg AgentConfig) (*Agent, error)

// Attachment 是一個 @檔案 附件，由 cmd/loam 解析 CLI 參數後傳入 Process。
// 型別定義在 agent/attachment.go（與其解析/轉換函式放在一起）。
type Attachment struct {
    Path      string
    MediaType string // 例如 "image/jpeg"、"audio/mpeg"，由副檔名判斷（見 7.6）
    Kind      string // "image" 或 "file"，對應 provider.PartImage / provider.PartFile
}

// Process 執行一輪對話：組系統提示、蒐集工具、把使用者輸入併入歷史、跑 BeforeChat、呼叫
// goai.GenerateText（或 StreamText，視是否有 plugin 設了 HookStreamEvent）、把回應併入歷史、
// 跑 Answer／AfterChat，回傳完整結果供 CLI 格式化輸出。
func (a *Agent) Process(ctx context.Context, userInput string, attachments ...Attachment) (*goai.TextResult, error)
```

```go
type StreamEvent struct {
    Type         string // "text_delta" | "thinking_delta" | "tool_call" | "tool_result" | "step_finish"
    Step         int
    Delta        string          // text_delta / thinking_delta
    ToolCallID   string          // tool_call / tool_result
    ToolName     string
    Input        json.RawMessage // tool_call
    Output       string          // tool_result
    IsError      bool            // tool_result
    FinishReason string          // step_finish
    Usage        provider.Usage  // step_finish
}
```

**串流怎麼接進 `Process`**：不改 `Process` 的簽名，而是由 plugin 決定——任一 plugin 設了 `HookStreamEvent`，`Process` 就走 `goai.StreamText`（`processStream`），把每個事件轉成 `StreamEvent` 餵給所有設定的 hook；沒有的話走原本的 `goai.GenerateText`。`cmd/loam` 在 `-mode stream-jsonl` 時組一個只設 `HookStreamEvent` 的 plugin（收到事件就序列化印一行 JSONL）；gateway 的 Telegram reply plugin 也用它（見 `specs/gateway.md` 6.1）。

**`processStream` 的 `Text` 重建**：`goai` 的 `TextResult.Text` 文件明確寫著「for StreamText, this includes reasoning tokens (ChunkReasoning) for backward compatibility. Use Steps[n].Text for text-only content excluding reasoning.」——也就是說走 `StreamText` 時，`stream.Result()` 回傳的 `result.Text` 會夾帶模型的 reasoning 文字；只有 `GenerateText` 的 `.Text` 才是純文字。`processStream`（`agent/agent.go`）因此在拿到 `stream.Result()` 之後，把 `Text` 欄位用 `Steps[i].Text`（文件保證不含 reasoning）重新串接覆寫過去，讓 `Process` 回傳的 `TextResult.Text` 不管走哪條路徑都是乾淨文字——回歸測試見 `agent/agent_test.go` 的 `TestProcessStreamStripsReasoningFromResultText`。

**`HookAnswer`（讓呼叫者能在 housekeeping 之前先拿到答案）**：`Process` 在把模型答案併入歷史（`AppendResult`）之後、`AfterChat`（含 `SessionPlugin` 的壓縮／摘要／存檔、`MemoryPlugin` 的 flush sub-agent，後者實測跑一次要 10~20 秒）之前，先跑一次 `Plugins.Answer(ctx, result)`。gateway 的 Telegram reply plugin 用 `HookAnswer` 在這個時間點把回覆送到使用者手上（詳見 `specs/gateway.md` 6.1）；CLI 不需要就不設。回歸測試見 `agent/agent_test.go` 的 `TestProcessAnswerHookFiresBeforeAfterChat`。

`Process` 內部流程（依實作實際順序）：

1. 依序跑 `Plugins.BuildMessages`（可修改要送出的歷史；`SessionPlugin` 用它從 store 重新載入 session，見 3.4）。
2. 呼叫 `messages.AppendUser(userInput, attachments...)`（見 3.3）：組出一則 `provider.Message{Role: provider.RoleUser, Content: [...]}`——先放一個 `PartText{Text: userInput}`（`userInput` 為空字串則不放，例如只夾附件、沒有文字時），再依序為每個 attachment 附加 `PartImage{URL: dataURI}`（`Kind=="image"`）或 `PartFile{MediaType: ..., Filename: ..., URL: dataURI}`（`Kind=="file"`，音檔走這條；轉換細節見 7.6）。這一步排在 `BeforeChat` 之前，讓 `BeforeChat` 能看到完整、含本輪輸入的 `Messages`。
3. 依序跑 `Plugins.BeforeChat(ctx, messages)`（此時已含本輪使用者訊息）；若任一 plugin 回傳 `skip=true`，組一個合成的 `*goai.TextResult{Text: resp, FinishReason: provider.FinishStop, ResponseMessages: [AssistantMessage(resp)]}`，跳過呼叫 LLM，直接進入第 5 步（後續 Answer／AfterChat 仍照常跑，讓這輪的合成回應一樣被寫進歷史）。
4. 若沒有被跳過：呼叫 `goai.GenerateText(ctx, a.Model, opts...)`，`opts` 依序為 `goai.WithSystem(Plugins.Prompt())`（串接所有 `Plugin.Prompt()` 的輸出：`AGENTS.md`、`SOUL.md`、Skills 清單、Memory 內容等）、`goai.WithMessages(messages...)`、`goai.WithTools(Plugins.Tools()...)`、`goai.WithSequentialToolExecution()`、`goai.WithMaxSteps(a.MaxSteps)`、`goai.WithOnToolCallStart`（debug log＋轉發 `Plugins.ToolCall`）、`goai.WithOnStepFinish`（轉發 `Plugins.StepFinish`）、`goai.WithOnAfterToolExecute`（`stashImageToolResult`，見下方）、`goai.WithOnBeforeStep`（`promoteImageToolResults`，見下方），最後附加 `a.ExtraOptions`（`New()` 時就依 config 明確指定的生成參數預先組好，未指定的參數完全不會出現在其中，見 6.5）。若 `Plugins.StreamHooks()` 非空，改走 `processStream`（`goai.StreamText`）即時轉發事件，串流結束後仍用 `stream.Result()` 組出同一種 `*goai.TextResult`。`HookToolCall`／`HookStepFinish` 串流／非串流兩條路徑都會觸發（`processStream` 另註冊自己的 hook 供 stream sink 用，goai 對同一 hook 是 append 語義，兩者並存）。
5. 呼叫 `messages.AppendResult(result)`（見 3.3），把 `result.ResponseMessages`（assistant／tool 訊息）併入本輪的 `Messages`。
6. 依序跑 `Plugins.Answer(ctx, result)`（見上方 `HookAnswer` 說明）。
7. 依序跑 `Plugins.AfterChat(ctx, messages, result, a.skipPersist)`：`SessionPlugin` 在此更新 `Session.Messages`、做壓縮檢查（4.2）、產生 Summary（4.1）、存回磁碟（`Store.Save`，更新 `LAST`）；`MemoryPlugin` 視需要另開 flush sub-agent（該 sub-agent 使用自己獨立的 MaxSteps＝20 且 `SkipPersist=true`，與 `a.MaxSteps`／存檔行為皆無關）。`a.skipPersist` 為 true 時（只有 `MemoryPlugin` 的 flush sub-agent 會設），這些持久化動作全部跳過。
8. 回傳 `result` 給 `cmd/loam` 做輸出格式化（`result` 本身是壓縮**前**這輪呼叫的真實結果，不受第 7 步影響——壓縮只改寫已存的歷史，不影響已經回傳給使用者的這輪內容）。

**工具回傳圖片的處理**（`stashImageToolResult`／`promoteImageToolResults`，`agent/agent.go`）：工具（例如 `read` 讀圖片）回傳的 base64 data URI 若直接留在 tool result 裡，會佔掉大量 context token。`WithOnAfterToolExecute` 在每個工具執行後把圖片 data URI 替換成佔位文字、把真正的 data URI 暫存進 `pendingImages`（`ToolCallID -> dataURI`，mutex 保護，因為 goai 可能並行執行同一 step 的多個工具）；`WithOnBeforeStep` 在下一個 step 開始前把暫存的圖片組成一則合成的 user 訊息（`PartImage`）注入，讓模型真正「看到」圖片，而歷史裡只留佔位文字。

### 4.1 Session Summary 生成

`SessionPlugin.AfterChat`（`plugins/session/plugin.go`）在每輪 `Process()` 把本輪訊息併入 `Session.Messages` 之後、存檔之前，額外呼叫**一次**輕量的 `goai.GenerateText`，產生一句簡單的說明文字存入 `Session.Summary`：

- 使用 `SessionPlugin` 自己的 `model`（組裝時由呼叫端傳入，與主 Agent 同一個 model），但**強制停用 thinking**（明確帶 `{"type":"disabled"}` provider option；這是刻意的例外，不受 6.5「預設不帶生成參數」規則限制，因為這裡是主動要停用，不是「未指定」）。
- 不帶任何 `goai.Tool`（`WithTools` 留空），`WithMaxSteps(1)`，避免這次呼叫又觸發工具迴圈。
- System prompt 用固定指令要求「一句話、最多 20 個字、不換行、不條列、不加引號或前綴、不要逐字重複或繼續對話內容」；訊息帶入目前 `Session.Messages`（含本輪剛併入的內容）的**純文字精簡版**（`stripToText`，`plugins/session/plugin.go`）——只保留 `PartText`（`RoleUser`／`RoleAssistant`）的文字內容，捨棄 `PartImage`／`PartFile`（含 base64 附件本體）與 `PartToolResult`，`PartToolCall` 收斂成 `[使用了工具: <name>]` 這種極簡標記。這是為了讓這次呼叫真正維持「輕量」：若直接把含 base64 附件或大量工具輸出的完整歷史整個送一次，不僅語意上不需要（摘要只需要抓對話主題文字），也會讓這次呼叫的 token 成本跟主呼叫一樣重，違背「輕量」的目的。`stripToText` 在組出結果時，若新訊息的 role 跟上一則相同就直接合併內容，而不是各自成一則訊息——直接丟掉 `tool` role 的訊息會形成兩則連續的 assistant 訊息，多數 chat API（包含實測用的 openai-compat 端點）會直接拒絕這種「結尾兩個以上同 role」的訊息序列而報錯（`Cannot have 2 or more assistant messages at the end of the list.`）。精簡後的訊息序列通常仍以 assistant 結尾（模型上一輪自己的回答），若直接送出、不額外加一則新的 user 輪次，模型沒有「當前這一輪該回應什麼」的明確對象，會直接接著把上一輪的長回答繼續講下去（或忽略 system prompt）；因此在精簡歷史後面額外 append 一則 `goai.UserMessage(...)`，明確要求「請依照系統指示的規則，直接輸出這句摘要」。回傳文字再用 `oneLine(result.Text, 40)`（`plugins/session/session.go` 的 `oneLine`）做保底處理——`oneLine` 會把換行/tab 全部收斂成空白、超過 40 個 rune 直接截斷，這樣不管模型有沒有乖乖照 20 字限制，`-r` 純文字模式（7.4）的「每個 session 一行」都不會被破壞。
- 呼叫失敗（例如網路錯誤）時不中斷主流程：記錄錯誤（debug log），`Session.Summary` 維持舊值（新 session 則維持空字串，此時 `-r` 會 fallback 顯示第一則 user 訊息，見 7.4；這個 fallback 也一樣過 `oneLine`）。
- 這次呼叫產生的 token 用量**不**併入主回應的 `TotalUsage`／`-mode json` 輸出（避免使用者看到的 usage 與實際請求語意不符）；若需要觀測成本，可另外記錄 debug log，不在本次輸出結構內。

### 4.2 Session 壓縮（Compaction）

`SessionPlugin.AfterChat`（`plugins/session/plugin.go`）在每輪 `Process()` 把本輪訊息併入 `Session.Messages` 之後，檢查這輪對話目前佔用的 context 是否過大，太大就整個改寫 `Session.Messages` 成一份精簡摘要，避免歷史無限累積、之後每輪呼叫都要重送越來越多 token。

**觸發條件**：

- 閾值是 `SessionPlugin` 的 `triggerSize`，由呼叫端在 `Store.NewPlugin(sessionID, triggerSize, model)` 時傳入（`oneshot.Run`／`gateway` 傳 `ModelConfig.ContextWindow/2`）。`ModelConfig.ContextWindow` 未設定（或設為 0）時 `triggerSize` 為 0，壓縮檢查直接跳過——要在壓縮生效，需在 `providers.<key>.models.<key>.context_window` 明確填（見 6.2、6.4）。注意 `Agent.ContextWindow` 另有預設值 **64000**（`agent.New` 套用，見第 4 節），但那只影響 `MemoryPlugin` 的 flush 判斷（第 5 節），不影響這裡的 `triggerSize`。
- 取本輪 `result.Steps` 最後一個 step 的 `Usage`，算 `contextTokens := Usage.InputTokens + Usage.CacheReadTokens + Usage.CacheWriteTokens + Usage.OutputTokens`（`InputTokens` 是這一次呼叫實際送出的完整歷史大小，`CacheRead`／`CacheWrite` 一併算進去是因為有些 provider 把命中快取的 token 算在別的欄位、不算進 `InputTokens`，這裡用「四項全加」當保守估計，避免低估）。用最後一個 step 而非 `TotalUsage`，是因為多步工具呼叫時 `TotalUsage` 會把每個 step 的 input 都加總、重複計算同一段歷史，數字會失真；最後一個 step 的用量才反映「這輪結束時歷史實際有多大」。
- 若 `contextTokens > triggerSize` → 觸發壓縮。閾值訂在 context window 的一半，是為了在歷史真正塞滿 context window、開始截斷或報錯之前，預留足夠緩衝讓壓縮從容進行（壓縮呼叫本身也需要把當前的完整歷史送出去一次）。

**壓縮方式**：

- 呼叫**一次**額外的 `goai.GenerateText`，用 `SessionPlugin` 自己的 `model`，`WithMaxSteps(1)`、不帶任何 `goai.Tool`、**強制停用 thinking**（原因與 4.1 相同：這次呼叫只需要輸出結果，不需要展示推理過程，維持成本／延遲可控）。
- 與 4.1 的一句話摘要不同，這裡**不**精簡歷史內容——訊息帶入 `Session.Messages` 的完整內容（含 `PartImage`／`PartFile` 附件本體、完整 `PartToolCall`／`PartToolResult`），因為壓縮之後這些原始內容就會從歷史裡永久移除，這是模型最後一次能看到完整細節的機會；System prompt 用固定指令：「你的唯一任務是把使用者提供的對話記錄整理成一份摘要，保留所有可能影響後續回答的事實、決策、程式碼片段、檔案路徑、待辦事項與目前進度；不要省略細節，但不需要逐字重複或繼續對話內容，也不要加多餘的前後綴。」跟 4.1 一樣，`Session.Messages` 通常以 assistant 結尾，若不額外加一則 user 輪次明確要求輸出摘要，模型容易直接續寫上一輪的回答——因此額外 append 一則 `goai.UserMessage("以上是完整對話記錄。請依照系統指示的規則，直接輸出這份摘要，不要做其他任何事。")` 再送出（用全新配置的 slice，不與 `Session.Messages` 共用底層陣列，避免任何 aliasing 風險）。
- 呼叫成功後，把 `Session.Messages` **整個取代**成一組固定的合成訊息：
  ```go
  session.Messages = Messages{
      goai.UserMessage("[之前的對話已自動壓縮，以下是摘要]\n" + summaryText),
      goai.AssistantMessage("好的，我會依據這份摘要的內容繼續協助。"),
  }
  ```
  （沿用 `goai.UserMessage`／`goai.AssistantMessage`，見 3.1／`messages.go`。）
- 呼叫失敗（例如網路錯誤）時不中斷主流程：記錄錯誤（debug log），`Session.Messages` 維持壓縮前的內容（本輪不壓縮，下一輪 `Process()` 結束時會再檢查一次、再試一次）。
- 這次呼叫產生的 token 用量**不**併入主回應的 `TotalUsage`／`-mode json` 輸出，理由與 4.1 相同。
- **這是破壞性、不可逆的操作**：壓縮後原始逐輪對話內容（含完整工具呼叫細節、原始附件位元組）就從 `Session.Messages` 消失，只留摘要文字；存回磁碟後舊內容也不會保留備份。這是已知取捨——先接受，不在本次範圍內做壓縮前備份或可還原設計。

## 5. 內建 Plugins

| Plugin | 對應需求 | 說明 |
|---|---|---|
| `NewAgentsMdPlugin(workspace)` | AGENTS.md 的載入 | 讀 `<workspace>/AGENTS.md`，作為 `Prompt()` 內容 |
| `NewSoulPlugin(loamPath)` | system prompt 補充 | 讀 `<loam_path>/SOUL.md`（`loamPath` 參數即該路徑），內容作為 `Prompt()` 的一部分（不存在則回傳空字串，不報錯） |
| `NewSkillsPlugin(workspace, loamPath)` | 技能 | 掃描**兩個**目錄：`<loam_path>/skills` 與 `<workspace>/.agents/skills`；可用的技能是兩者的聯集，若兩邊有同名技能（以資料夾名稱判斷），**以後者（`.agents/skills`）為主**覆蓋前者。對兩個目錄各跑一次 `SKILL.md` frontmatter 掃描再合併結果 |
| `NewMemoryPlugin(agent, workspace, loamPath)` | 記憶 | 長期記憶＋每日筆記：`<loam_path>/MEMORY.md`（長期記憶）與 `<loam_path>/memory/YYYY-MM/YYYY-MM-DD.md`（每日筆記）；`Prompt()` 把長期記憶與今天／昨天的筆記內容併入 system prompt。`AfterChat` 視需要另開一個一次性子 Agent 把本輪內容整理寫入記憶檔（子 Agent MaxSteps 固定 20，且該子 Agent 仍需 `workspace` 才能組出自己的 `AgentsMdPlugin`／`ExecPlugin`／`FsPlugin` 等）。這個 sub-agent 組裝時帶入 `SkipPersist=true`（見第 4 節），確保它跑完 flush 這輪之後**不會**把自己的內容存回真正的 session 檔——否則 flush 的工具呼叫／回應會整批寫回原始 session 檔，連 `Session.Summary` 都會被換成描述「寫了什麼記憶」而不是使用者實際聊了什麼。 |
| `NewExecPlugin(workingDir)` | 工具使用 | `exec`（shell 執行，預設 5 分鐘 timeout，輸出 XML 包裝並截斷） |
| `NewFsPlugin(workingDir)` | 工具使用 | `read`（offset/limit＋二進位偵測）、`write`（整檔覆寫／建立，含必要目錄建立）、`edit`（`old_string`→`new_string` 局部取代，預設要求唯一匹配，`replace_all` 參數可取代全部匹配） |

**執行安全性**：由於 `loam "..."` 是一次性、非互動式 CLI，**所有工具**（`exec`／`read`／`write`／`edit`）皆**不經確認、自動執行**。若之後需要權限閘門（allowlist／confirmation），可透過 `goai.WithOnBeforeToolExecute` hook 擴充，屬於未來項目，不在本次範圍。

## 6. Provider／Model 設定（`oneshot/config.go`）

### 6.1 設定來源與優先順序

1. CLI flag（最高優先，目前僅 `-model`，格式 `<provider>/<model>`，覆寫 config 頂層 `model` 選擇字串）
2. `<config_dir>/config.json`（`-config_dir` 預設 `os.UserConfigDir()/loam`，`cmd/loam/oneshot.go` 已有此邏輯）
3. 各 provider 自己的環境變數 fallback（例如 `ANTHROPIC_API_KEY`／`OPENAI_API_KEY`，由 goai provider 套件自行讀取；僅在 config 未填 `api_key` 時才會用到，因為 `compat` 供應商沒有內建環境變數 fallback）

### 6.2 `config.json` 格式（多 provider／多 model，巢狀結構）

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

- `model`：頂層選擇字串，格式 `<provider key>/<model key>`，對應 `providers.<provider key>.models.<model key>`。
- `providers.<key>.type`：決定用哪個 goai provider 子套件建構模型，目前規劃支援 `anthropic`／`openai`／`google`／`openai-compat`（對應 `provider/compat`，`base_url` 為必填）。
- `providers.<key>.base_url`／`api_key`：對應 provider 建構子的 `WithBaseURL`／`WithAPIKey`；`openai-compat` 必須填 `base_url`，其餘 provider 可留空走各自預設 endpoint。
- `providers.<key>.models.<key>`：`id` 是實際送給 provider 的 model ID 字串；`thinking`／`temperature`／`top_p`／`max_output_tokens` 是**該模型專屬**的生成參數覆寫，只有填了才會用（見 6.5）；`context_window` 是該模型支援的 context window（token 數），只影響 Session 壓縮檢查（見 4.2），未填則壓縮檢查跳過（`Agent.ContextWindow` 另有 64000 預設值，但只用於 `MemoryPlugin` 的 flush 判斷，見第 4、5 節）。
- `max_steps`：頂層欄位，套用到 `Agent.MaxSteps`；未指定預設 `100`。

### 6.3 對應 CLI flag（`cmd/loam/oneshot.go`）

| Flag | 說明 |
|---|---|
| `-model <provider>/<model>` | 覆寫 config 頂層 `model` 選擇字串；未提供則用 config 裡的 `model` |
| `-workspace` | 覆寫 workspace（預設 cwd） |
| `-loam-path` | 覆寫 `<loam_path>`（預設 `<workspace>/.loam`），sessions／MEMORY.md／memory/／SOUL.md／`<loam_path>/skills` 都會改用這個路徑 |
| `-mode` | `text`（預設）／`json`／`stream-jsonl` |
| `-session <id>` | 指定/建立 session |
| `-c` | 沿用最後使用的 session（與 `-session` 互斥） |
| `-r` | 列出目前所有 session，列完即結束，不呼叫 LLM；可與 `-mode json` 併用 |

### 6.4 Provider Dispatch

`ProviderConfig`／`ModelConfig` 對應 6.2 `config.json` 裡 `providers.<key>` 與 `providers.<key>.models.<key>` 的欄位：

```go
type ProviderConfig struct {
    Type    string // "anthropic" / "openai" / "google" / "openai-compat"
    BaseURL string // 空字串＝不附加 WithBaseURL，走該 provider 自己的環境變數 fallback
    APIKey  string // 空字串＝不附加 WithAPIKey；openai-compat 必須提供 BaseURL（可以沒有 APIKey）
    Models  map[string]ModelConfig
}

type ModelConfig struct {
    ID          string   // 實際送給 provider 的 model ID 字串
    Temperature *float64 // nil＝未設定，不附加 goai.WithTemperature
    TopP        *float64
    MaxOutputTokens *int
    Thinking    *ThinkingConfig // nil＝未設定；僅 Anthropic 系 provider 會讀取，其他 provider 收到也不影響（見下方說明）
    ContextWindow int // 這個 model 支援的 context window（token 數）；0／未設定＝Session 壓縮檢查跳過（見 4.2）；Agent.ContextWindow 另有 64000 預設值，但只用於 MemoryPlugin 的 flush 判斷（見第 4、5 節）
}

type ThinkingConfig struct {
    Enabled     bool
    BudgetTokens int
}

func BuildModel(p ProviderConfig, modelID string) (provider.LanguageModel, error) {
    switch p.Type {
    case "anthropic":
        return anthropic.Chat(modelID, anthropicOpts(p)...), nil
    case "openai":
        return openai.Chat(modelID, openaiOpts(p)...), nil
    case "google":
        return google.Chat(modelID, googleOpts(p)...), nil
    case "openai-compat":
        if p.BaseURL == "" {
            return nil, fmt.Errorf("provider %q: base_url is required for type openai-compat", p.Type)
        }
        return compat.Chat(modelID, compatOpts(p)...), nil
    default:
        return nil, fmt.Errorf("unknown provider type %q", p.Type)
    }
}
```

`anthropicOpts`/`openaiOpts`/`googleOpts`/`compatOpts` 各自依 `p.BaseURL`/`p.APIKey` 是否為空，決定要不要附加 `WithBaseURL`/`WithAPIKey`（空字串則不附加，讓 goai 走該 provider 自己的環境變數 fallback；`openai-compat` 沒有環境變數 fallback，`base_url` 為必填、`api_key` 可留空）。呼叫時的 `modelID` 就是選定的 `ModelConfig.ID`。`BuildModel` 只處理連線層級的設定（base URL／API key／model ID），`ModelConfig` 其餘欄位（`Temperature`／`TopP`／`Thinking`／...）不在這裡使用，而是在 6.5 轉換成 `Agent.ExtraOptions`，於每輪 `Process` 呼叫時才附加。

### 6.5 生成參數預設值原則

**預設不在 request 中帶入任何生成參數**（temperature／top_p／max_output_tokens／thinking／...），完全交給 LLM server 端自己的預設值。只有當 `ModelConfig`（6.4）對應欄位非 nil／非空時，才會加入對應的 `goai.Option`：`Temperature`→`goai.WithTemperature`、`TopP`→`goai.WithTopP`、`MaxOutputTokens`→`goai.WithMaxOutputTokens`、`Thinking`→`goai.WithProviderOptions(map[string]any{"thinking": {...}})`。這份轉換在 `oneshot.Run` 組裝 `AgentConfig` 時就做完一次，結果存進 `Agent.ExtraOptions`（見第 4 節），`Process` 每輪呼叫時直接附加，不必每次重算。

`thinking` 是 Anthropic 系（含走 Anthropic 協議的 Bedrock/Azure）專屬的 provider option；若選用的 provider 是 `openai`／`google`／`openai-compat` 卻仍設定了 `thinking`，`goai.WithProviderOptions` 只是把這個 key 放進請求的 provider-specific 選項裡，該 provider 的請求組裝邏輯不會讀取這個未知 key，等同無效果地被忽略，**不會**造成請求失敗；但這代表設錯 provider 時 `thinking` 會靜默失效，不會有任何錯誤或警告——這是已知的行為，不在本次範圍內加驗證。

## 7. CLI 行為規格（`cmd/loam/oneshot.go`）

### 7.1 `loam "Hello!"`（`-mode text`，預設）

1. 解析 flags，決定 workspace／config／session。
2. 解析剩下的 positional 參數：拆成文字與 `@檔案` 附件（見 7.6），組出 `userInput`／`attachments`。
3. 建立/載入 session（依 7.5 規則）。
4. 組 `Agent`，呼叫 `Process(ctx, userInput, attachments...)`（內部走 `goai.GenerateText`）。
5. 只印最終 `result.Text`（所有 step 文字的累加，`Reasoning`／thinking 不印）到 stdout，換行結尾。工具呼叫在背景自動執行，不額外印出任何過程訊息。

### 7.2 `loam -mode json "Hello!"`

輸出單一 JSON 物件到 stdout（無多餘文字，方便 pipe/`jq`），逐步列出每一步的 tool_call／tool_result／usage，最後列出加總 usage。物件同樣帶 `"type": "result"`，與 7.3 `-mode stream-jsonl` 最後一行的聚合結果物件維持完全相同的格式（方便共用同一份序列化程式碼／解析邏輯）：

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
        { "tool_call_id": "toolu_01", "name": "exec", "output": "<result exit_code=\"0\">...</result>", "is_error": false }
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

對應關係：`type` 固定為 `"result"`；`text`←`TextResult.Text`、`thinking`←`TextResult.Reasoning`、`finish_reason`←`TextResult.FinishReason`、`usage`（頂層，加總）←`TextResult.TotalUsage`；`steps[i]`←`TextResult.Steps[i]`（`tool_calls`←`ToolCalls`，`tool_results`←`ToolResults`，逐一欄位對應 `provider.ToolCall{ID,Name,Input}`／`provider.ToolResult{ToolCallID,ToolName,Output,IsError}`，`usage`←該 step 的 `Usage`）。

### 7.3 `loam -mode stream-jsonl "Hello!"`

以 JSONL（每行一個 JSON 物件）即時輸出過程中的 delta，**最後一行**是與 `-mode json`（7.2）完全相同結構的聚合結果物件，同樣帶 `"type": "result"`。中間過程每行 `type` 可能為：

| `type` | 觸發時機 | 主要欄位 |
|---|---|---|
| `text_delta` | `goai.StreamText` 的 `ChunkText` | `step`、`delta` |
| `thinking_delta` | `ChunkReasoning` | `step`、`delta` |
| `tool_call` | `goai.WithOnToolCallStart` | `step`、`tool_call_id`、`name`、`input` |
| `tool_result` | `goai.WithOnToolCall`（拿到執行結果後） | `step`、`tool_call_id`、`name`、`output`、`is_error` |
| `step_finish` | `goai.WithOnStepFinish` | `step`、`finish_reason`、`usage` |
| `result` | 串流結束（`stream.Result()`） | 與 7.2 全部欄位相同 |

範例（節錄兩行）：

```jsonl
{"type":"tool_call","step":1,"tool_call_id":"toolu_01","name":"exec","input":{"command":"ls"}}
{"type":"tool_result","step":1,"tool_call_id":"toolu_01","name":"exec","output":"...","is_error":false}
```

### 7.4 `-r`：列出 session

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

`summary` 欄位由每輪 `Process()` 結束後自動生成並存回 session 檔（見 4.1）。仍保留 fallback：若 `Session.Summary` 為空字串（例如摘要呼叫失敗，或 session 剛建立但尚未跑過任何一輪），`-r` 顯示／輸出時改用「第一則 role=user 訊息文字」（截斷到合理長度，例如 80 字）。`summary` 與這個 fallback 都會經過 `oneLine`（見 4.1）收斂成單行，所以純文字模式底下每個 session 保證剛好一行，不會因為內容帶換行而斷成多行。

列出時不呼叫 LLM、不建立/修改 session、不更新 `LAST`。

### 7.5 Session 選擇規則

- 未帶 `-session`／`-c`／`-r`：用 `NewSessionID()` 產生新 ID（UUIDv7）；session 檔在該輪 `Process` 結束、`SessionPlugin` 存檔時才真正建立。
- 帶 `-session <id>`：直接用該 ID；若該 ID 不存在，`Store.Load` 會以該 ID 建立新 session。
- 帶 `-c`：`Store.LastID()` 讀 `LAST`；若 `LAST` 不存在則視為錯誤（尚無任何 session 可沿用）並提示改用預設或 `-session`。
- 帶 `-r`：見 7.4，列完即結束，不進行任何 LLM 呼叫，也不觸碰 `LAST`。
- `-session`/`-c`/`-r` 互斥；同時給多個視為使用者輸入錯誤，印錯誤訊息並以非 0 狀態碼結束。

### 7.6 附件（`@檔案`）語法

`loam` 接受多個 positional 參數，不限一個，例如：`loam "@file1.jpg" "what is this"`。

- 解析規則：逐一檢查每個 positional 參數，以 `@` 開頭 → 視為附件，`@` 後面的其餘字元原樣當作檔案路徑（路徑本身可以含空白，因為 shell 已經把整個 `"@file 1.jpg"` 當成一個 argv，不需要額外轉譯或跳脫）；不是以 `@` 開頭的參數 → 視為文字，所有文字參數依原始出現順序以空白串接成 `userInput`。附件與文字參數可任意交錯，不影響各自的收集結果。
- 若所有 positional 參數都是附件（沒有任何文字參數），`userInput` 為空字串，一樣正常送出（模型只會看到附件，沒有文字提示）。
- 檔案類型偵測：只認副檔名，比對固定清單——圖片：`.jpg`／`.jpeg`／`.png`／`.gif`／`.webp`；音檔：`.mp3`／`.wav`／`.ogg`／`.m4a`／`.flac`／`.aac`／`.wma`。副檔名不在這兩個清單內 → 直接報錯（例如 `unsupported attachment type: <path>`），CLI 以非 0 狀態碼結束，不呼叫 LLM。
- 讀檔失敗（檔案不存在／無權限／是目錄）→ 直接報錯、非 0 狀態碼結束，同樣不呼叫 LLM。
- 轉換方式：讀取檔案原始 bytes，base64 編碼，組成 `data:<mediatype>;base64,<...>` 字串：
  - 圖片 → `provider.Part{Type: provider.PartImage, URL: dataURI}`。
  - 音檔 → `provider.Part{Type: provider.PartFile, MediaType: <mediatype>, Filename: filepath.Base(path), URL: dataURI}`（`data:` URL 讓 goai 內部轉換邏輯把它辨識成 `input_audio`，見 3.1 對 `provider/compat` 底層 `internal/openaicompat` 轉換規則的說明）。
- 這段邏輯獨立寫在 `agent/attachment.go`，**不 import `channels/`**——即使 `channels/media.go` 已有非常相似的圖片 base64 轉換函式，也刻意不重用，維持第 1／2 節「完全不碰 `channels/`」的決策。
- 附件目前**不**做尺寸壓縮／resize（不像 `channels/media.go` 會限制最大 1024px 並重新編碼成 JPEG，這裡先直接傳原始 bytes）；若之後遇到過大檔案或 token 成本問題，可以再加 resize，屬於未來優化，不在本次範圍內。
- 附件會與 `userInput` 一起組成本輪的 `userMsg`（見第 4 節），整個訊息（含 base64 內容）會依 3.3 節的格式持久化進 session 檔——代表帶附件的 session 檔案可能明顯變大，這是已知取捨，目前不處理（例如改成只存路徑、另開檔案存放二進位內容），先接受這個成本。

### 7.7 Ctrl+C 取消

`cmd/loam/main.go` 用 `signal.NotifyContext(context.Background(), os.Interrupt)` 包一層 `ctx` 再傳進 `Process`，讓使用者按 Ctrl+C 時能中斷還在進行中的 LLM 呼叫／工具執行，而不是要等整個流程跑完才有反應。

## 8. 測試

- `agent/agent_test.go`：用假的 `provider.LanguageModel`（實作 `DoGenerate`/`DoStream` 回傳固定內容，含工具呼叫）驗證 `Process` 的串流 Text 重建（reasoning 不混入）、`HookAnswer`／`HookToolCall`／`HookStepFinish` 的觸發時機。
- `agent/attachment_test.go`：`ParseArgs` 的文字／附件切分（含路徑含空白、純附件）、副檔名判斷圖片/音檔、data URI 組裝、不支援副檔名／檔案不存在／是目錄的錯誤路徑。
- `agent/plugin_fs_test.go`：`edit` 工具的唯一匹配／`replace_all`／找不到匹配、`write` 建立父目錄、`read` 拒絕二進位檔。
- `agent/plugin_memory_test.go`：`AfterChat` 超過閾值時組裝 flush sub-agent（帶入 snapshot `HookBuildMessages`）、`SkipPersist` 時直接跳過。
- `oneshot/config_test.go`：多 provider／多 model 巢狀設定解析、`<provider>/<model>` 選擇字串解析與錯誤路徑、`BuildModel` 的 provider type 分派（含 `openai-compat` 缺 `base_url`）、`BuildExtraOptions` 只帶入已設定的欄位。
- `plugins/session/plugin_test.go`：`SessionPlugin` 的持久化與重新載入、`SkipPersist` 跳過存檔、`stripToText` 的過濾與同 role 合併、`maybeCompact` 未達閾值／無 step 時不做任何事。
- `plugins/session/session_test.go`：`NewSessionID` 非空、`oneLine` 的換行收斂與截斷。
- `plugins/session/store_test.go`：Store 建立/載入/存檔 round-trip、缺檔時以該 ID 建立空 session、`LastID` 無 `LAST` 時報錯、`List` 依 `UpdatedAt` 降序、summary fallback 到第一則 user 訊息。
- `cmd/loam` 的 CLI 行為維持手動驗證（對真實 `openai-compat` 端點跑過 text／json／stream-jsonl 三種模式、多輪 `-c` 延續、`-r`、工具呼叫、記憶寫入）。
