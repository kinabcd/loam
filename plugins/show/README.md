# show

`agent.Plugin`：提供 `show_to_user` 工具，讓 agent 把檔案給使用者看。只有 gateway 的 agent 會掛上，CLI（oneshot）不掛。

| 參數 | 說明 |
|---|---|
| `path` | 要給使用者看的檔案；相對路徑以 workspace 為準 |

檔案會複製到 `<LoamPath>/media/`（檔名為時間加上原檔名，重複時加編號），之後原檔被改或刪除，對話紀錄中的檔案也不受影響。工具輸出為 `shown to the user: <複製後的絕對路徑>`，以 `ParseOutput` 取出路徑。

各 channel 如何呈現由 channel 決定：webui 直接顯示圖片、其他檔案提供下載；沒有特別處理的 channel 只會顯示工具名稱與參數。
