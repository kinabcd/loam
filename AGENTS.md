## 編譯執行檔

```bash
go tool make
```

會在 `out` 中產生執行檔

## 執行測試

```bash
cd out
./loam-linux-amd64 -config_dir . <some_command>
```

## Commit 規範

- 只有在使用者明確要求 commit 時才 commit；完成改動後先讓使用者 review，不要主動 commit。
- commit 訊息不要列合作作者（不要加 `Co-Authored-By`）。

## 註解規範

- 註解只需要說明用途和注意事項，不需要寫實作細節（例如「用 loop 實作」、「首次使用時建立」、「最後寫入者勝出」等）。
- 如果是看名字就能知道用途的，就不需要寫註解。
- 註解中不要依賴外部文件（例如 "see README.md"、"see spec 4.2"、"see 4.2"）。
- 主描述不要超過 3 行；參數說明用條列寫，不要混在描述中。
- 常用的參數寫法（例如 `ctx context.Context`）不需要寫參數說明。

## 文件規範

- 文件只寫已實作的部分，不需要在任何地方標註「已實作」。
- 每個套件／plugin 的 README.md 放在該套件自己的目錄下；套件專屬的說明（例如某個 channel 的實作上的坑）寫在該套件的 README.md，不要留在上層文件。
- 上層文件（例如 `gateway/README.md`）提到子套件時，只寫 type／資料夾位置，細節提示讀者去查該套件的 README.md，不要重複。
- 文件中的表格保持簡潔，只放必要的欄位（例如 type 和位置），不要塞太多細節。