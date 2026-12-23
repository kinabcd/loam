# fs

`agent.Plugin`：提供檔案與搜尋工具。

| 工具 | 說明 |
|---|---|
| `read` | 讀檔案內容；支援 offset/limit 按行讀取、`line_numbers` 在每行前加上行號；一次最多約 10 KB，單行就超過時報錯；圖片與音訊回傳 base64 data URI，音訊檔超過 10 MB 則報錯；二進位檔拒絕 |
| `write` | 參數為 `mode`、`path`、`text`；`mode` 必填：`Create` 建新檔（含必要目錄，已存在則報錯）；`Override` 取代整檔（不存在則報錯）；`Append` 附加到檔尾（不存在則報錯；缺行尾換行會先補 `\n`） |
| `edit` | 以 `old_string`→`new_string` 取代；預設要求唯一匹配，`replace_all=true` 可取代全部；`mode=regex` 時 `old_string` 為正規表示式，`max_length` 過長的匹配跳過但回報；結果逐筆印出行號與舊/新長度，最多列 50 筆 |
| `grep` | 以正規表示式搜尋檔案內容，回傳 `file:line:content`；可用 `glob` 過濾檔名；略過二進位檔與 `.git` |
