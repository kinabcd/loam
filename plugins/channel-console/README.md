# channel-console

`gateway.Channel` 的 stdin/stdout 實作（`"type": "console"`），讓使用者可以在 CLI 環境與 gateway 進行多次交互。

- 同時實作 `Channel`／`TypingIndicator`／`DraftSender` 三個介面：typing 只寫 debug log，draft 直接把文字覆寫在同一行、`ClearDraft` 時把那一行清空。
- `Listen` 非阻塞：立刻回傳、內部另開一個 goroutine 逐行讀 stdin——符合 `gateway.Channel` 的「立即回傳、內部自行起 goroutine」約定。
- 額外提供 `Inject(msg InboundMessage)` 方法，繞過 stdin 直接把一則訊息送進去，方便測試與手動驅動。
