# package session

`plugins/session` 負責對話歷史的持久化：每個 session 存成一個 JSON 檔，每輪對話結束後自動產生一句話摘要，歷史過大時自動壓縮。

## `Session`

```go
type Session struct {
    ID        string         // UUIDv7
    CreatedAt time.Time
    UpdatedAt time.Time
    Summary   string         // 一句話摘要，每輪對話結束後自動生成
    Messages  agent.Messages // 完整對話歷史
}
```

### 持久化格式

每個 session 存成 `<loam_path>/sessions/<uuid>.json`。

「最後使用的 session」記錄在 `<loam_path>/sessions/LAST`（一行 UUID），`-c` 讀取此檔案。

## `Store`

```go
func NewStore(storePath string) (*Store, error)
func (s *Store) Load(id string) (*Session, error)
func (s *Store) LastID() (string, error)
func (s *Store) Save(sess *Session) error
func (s *Store) List() ([]SessionMeta, error)
func (s *Store) NewPlugin(sessionID string, model provider.LanguageModel) *agent.Plugin
```

- `Load` 對不存在的 ID 回傳空的新 session（非錯誤），讓 `-session <id>` 兼作「缺檔即建立」。
- `NewPlugin` 回傳綁定該 Store 的 `SessionPlugin`；`model` 供摘要與壓縮使用。

## `SessionPlugin`

掛進 `agent.Process` 的 plugin，負責：

- **持久化**：每輪對話結束後把 loop 的最終歷史（若觸發過壓縮，即壓縮後的歷史）存回磁碟。
- **Summary**：每輪結束後自動產生一句話摘要（≤20 字），存入 `Session.Summary`，供 `-r` 列出 session 時顯示。
- **壓縮**：在 `HookAfterStep` 中，當 agent 回報 `HighContextUsage` 時，自動把完整歷史改寫成一份摘要，避免 context 無限累積。若歷史結尾是 tool result（模型正在 tool round 中），最後一則 assistant 訊息及其後的訊息會原樣保留。壓縮是破壞性操作，原始對話內容不會保留。
- **`/compact` 指令**：透過 `agent.Plugin.Commands` 註冊，無條件壓縮（不看 `HighContextUsage`）並立即存檔，跳過 LLM 呼叫；下一輪從壓縮後的歷史開始。
