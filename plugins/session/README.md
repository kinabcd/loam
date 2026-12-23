# package session

`plugins/session` 負責對話歷史的持久化：每個 session 存成一個 JSON 檔，以使用者的第一則訊息作為摘要，歷史過大時自動壓縮。

## `Session`

```go
type Session struct {
    ID        string         // UUIDv7
    CreatedAt time.Time
    UpdatedAt time.Time
    Messages  agent.Messages // 完整對話歷史
}
```

### 持久化格式

每個 session 存成 `<loam_path>/sessions/<uuid>.json`。

摘要獨立存成 `<loam_path>/sessions/<uuid>/summary.txt`（純文字一行），不放在 session 的 JSON 裡。

「最後使用的 session」記錄在 `<loam_path>/sessions/LAST`（一行 UUID），`-c` 讀取此檔案。

## `Store`

```go
func NewStore(storePath string) (*Store, error)
func (s *Store) Load(id string) (*Session, error)
func (s *Store) LastID() (string, error)
func (s *Store) Save(sess *Session) error
func (s *Store) List() ([]SessionMeta, error)
func (s *Store) Summary(sessionID string) string
func (s *Store) SetSummary(sessionID, summary string) error
func (s *Store) Delete(sessionID string) error
func (s *Store) NewPlugin(sessionID string) *agent.Plugin
```

- `Load` 對不存在的 ID 回傳空的新 session（非錯誤），讓 `-session <id>` 兼作「缺檔即建立」。
- `NewPlugin` 回傳綁定該 Store 的 `SessionPlugin`。

## `SessionPlugin`

掛進 `agent.Process` 的 plugin，負責：

- **建立**：`HookBeforeChat` 時若 session 尚未存檔，先存一個空的 session，讓列表在第一輪對話進行中就能看到它。
- **持久化**：每輪對話結束後把 loop 的最終歷史（若觸發過壓縮，即壓縮後的歷史）存回磁碟。
- **Summary**：`HookBeforeChat` 時若 session 還沒有摘要，把這一輪使用者的訊息壓成一行、超過 `MaxSummaryLen`（40 字）就截斷，存入 `summary.txt`，供 `-r` 列出 session 時顯示。已有摘要（包含使用者手動修改過的）不會被覆寫；用 `SetSummary` 設成空字串，則下一輪的訊息會成為新摘要。沒有 `summary.txt` 的舊 session 列出時改用歷史中第一則使用者訊息。
- **壓縮**：在 `HookAfterStep` 中，當 agent 回報 `HighContextUsage` 時，自動把完整歷史改寫成一份摘要，避免 context 無限累積。若歷史結尾是 tool result（模型正在 tool round 中），最後一則 assistant 訊息及其後的訊息會原樣保留。摘要由 `ctx.Fork` 接著這一回合產生，與該回合共用 prompt cache；fork 保留原本的工具定義但拒絕所有工具呼叫。壓縮是破壞性操作，原始對話內容不會保留。
- **壓縮失敗的降級**：摘要請求因 context 不足失敗（`*goai.ContextOverflowError`）時，依序改用下一種方式，其他錯誤則直接視為壓縮失敗、保留原歷史：
  1. 照原樣摘要（共用 prompt cache）。
  2. 超過 1000 字元的 tool output 只保留頭尾各 250 字元，圖片與檔案換成佔位文字，再摘要。
  3. 分段滾動摘要：從最舊的訊息開始一段一段摘要，每段連同前面的摘要一起送出；某段溢出就砍半，切點不會落在 tool round 中間。單一訊息就放不下時，這一步失敗。
  4. 捨棄舊訊息，只留一句說明（以及進行中的 tool round）。完整紀錄仍在 page 中。
- **`/compact` 指令**：透過 `agent.Plugin.Commands` 註冊，無條件壓縮（不看 `HighContextUsage`）並立即存檔，跳過 LLM 呼叫；下一輪從壓縮後的歷史開始。
