# channel-console

`gateway.Channel` 的 stdin/stdout 實作（`"type": "console"`），讓使用者可以在 CLI 環境與 gateway 進行多次交互。

- 同時實作 `Channel`／`DraftSender` 兩個介面：draft 直接把文字覆寫在同一行、`SendDraft` 的 ctx done 時把那一行清空。
- draft 與最終訊息都用 `renderOutboundMessage`（只列 tool 名稱、不帶輸出）。
- `Listen` 非阻塞：立刻回傳、內部另開一個 goroutine 逐行讀 stdin——符合 `gateway.Channel` 的「立即回傳、內部自行起 goroutine」約定。
- `Listen` 可多次呼叫：stdin scanner 只在第一次呼叫時建立；某個 `ctx` done 時只移除該次呼叫的 callback，其餘 callback 繼續收訊息；全部 callback 都移除後 scanner 才停止。
- stdin scanner 是全 process 共用的 singleton：所有 `ConsoleChannel`（即使 name 不同）都讀同一個 stdin、共用同一個 scanner goroutine，不會互相搶 terminal 輸入。每則 `InboundMessage` 的 `ChannelName`／`Sender`／`Target` 會蓋上「註冊該 callback 的 channel 的 name」，所以 gateway 的回覆路由（`channelsByName[ChannelName]`）對每個 name 都正確。
- 額外提供 `Inject(msg InboundMessage)` 方法，繞過 stdin 直接把一則訊息送進去，方便測試與手動驅動。
