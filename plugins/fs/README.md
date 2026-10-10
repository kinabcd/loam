# fs

`agent.Plugin`：提供三個檔案工具。

| 工具 | 說明 |
|---|---|
| `read` | 讀檔案內容；支援 offset/limit 按行讀取；圖片回傳 base64 data URI；二進位檔拒絕 |
| `write` | 整檔寫入；不存在則建立（含必要目錄） |
| `edit` | 以 `old_string`→`new_string` 局部取代；預設要求唯一匹配，`replace_all=true` 可取代全部 |
