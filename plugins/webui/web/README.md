# Web UI 前端

`plugins/webui` 的前端：Lit 元件，以 TypeScript 撰寫（`src/`），建置到 `dist/` 後由 `plugins/webui` 內嵌到執行檔。`dist/` 不進版控。

## 1. 建置

不需要 Node.js 或 npm，全部透過 `go tool`：

```bash
go generate ./plugins/webui/web   # 或在專案根目錄 go tool make（會先跑 go generate ./...）
```

步驟寫在 `embed.go` 的 `go:generate`：

1. 以 `tsgo` 做型別檢查（`go tool -modfile=tools.mod tsgo -p .`）。
2. 以 `esbuild` 把 `src/main.ts` 打包成 `dist/main.js`，並把 `src/index.html`、`src/icon.svg` 複製到 `dist/`。

兩個工具都宣告在這個目錄的 `tools.mod`（`tools.sum`），讓它們不進專案的 `go.mod`。`-modfile` 只替換 go.mod 的內容，模組根目錄仍由專案的 `go.mod` 決定，所以 `tools.mod` 的 module 名稱與專案相同。

`tsconfig.json` 的 `paths` 把 import 對應到 `vendor/`，`tsgo` 與 `esbuild` 都讀它。DOMPurify 的程式（`.mjs`）與型別（`.d.mts`）無法放在同一個 `paths` 項目：esbuild 會把 `.d.mts` 當成程式載入，所以型別另外以 `dompurify-types` 這個名稱對應，由 `src/vendor.d.ts` 宣告給 `dompurify`。

| 工具 | 版本 | 宣告於 |
|---|---|---|
| esbuild（`github.com/evanw/esbuild`） | v0.28.2 | `tools.mod` |
| tsgo（`github.com/microsoft/typescript-go`） | v0.0.0-20260820064610-89d5d5b2849a（7.1.0-dev） | `tools.mod` |

更新工具（在這個目錄執行；`go tool make update` 不會更新它們）：

```bash
go get -modfile=tools.mod -tool github.com/evanw/esbuild/cmd/esbuild@<version>
go get -modfile=tools.mod -tool github.com/microsoft/typescript-go/cmd/tsgo@<version>
```

## 2. 原始碼

```
src/
  index.html   // 頁面：色彩變數與 <loam-app>
  main.ts      // 定義元件、連上 SSE
  api.ts       // REST API 的型別與呼叫
  sse.ts       // SseClient：單一多工 SSE 連線，斷線自動重連；整個頁面共用一個實例
  store.ts     // 區塊間共用的狀態（nav、agentNames、drawer、browse、openFile、sessionFiles、attach、conn、panel、tools）與請求事件
  markdown.ts  // Markdown 轉 HTML（marked + DOMPurify）
  styles.ts    // 多個元件共用的樣式
  vendor.d.ts  // DOMPurify 的型別宣告
  components/
    loam-app.ts           // 版面：側邊欄、主區域、右側面板
    loam-sidebar.ts       // 左側的 agent / session 列表與底部的設定頁按鈕；窄螢幕時是蓋住整頁的抽屜
    loam-file-browser.ts  // 左側的 workspace 檔案列表
    loam-agent-info.ts    // agent 設定
    loam-agents-page.ts   // 設定頁：agent 列表，新增與刪除 agent
    loam-providers-page.ts // 設定頁：provider 列表，新增與刪除 provider
    loam-provider-info.ts // provider 設定與它的 models
    loam-chat.ts          // 對話區：history、進行中的 turn、輸入框、捲動
    loam-editor.ts        // 右側的文字編輯器
    loam-file-bubbles.ts  // 主區域右上角的泡泡：目前 session 縮小的檔案
    loam-tool-panel.ts    // 右側的 tool 詳細面板
    loam-panel-resizer.ts // 拖曳右側面板左緣調整寬度
```

元件使用 shadow DOM，各自帶樣式；色彩是 `index.html` 在 `:root` 定義的 CSS 變數，會穿透到每個 shadow root。

## 3. 第三方套件

放在 `vendor/`，取自 npm registry 的 tarball（2026-11-14）。

| 套件 | 版本 | 位置 | Tarball sha256 |
|---|---|---|---|
| `lit` | 3.3.3 | `vendor/lit` | `92f8d5bcd63e2d5efc41afd0a3d58a0a0f554ef826af9c8e368887c71949fd4d` |
| `lit-html` | 3.3.3 | `vendor/lit-html` | `ae004138a6327c362fee8e48db2a8ee9619a6ca3014c802857395e6ac447a0eb` |
| `lit-element` | 4.2.2 | `vendor/lit-element` | `436004379d2f0ce912435c9cbcf9cabb28a3cfd9fb6823c7a7c6d686124b162e` |
| `@lit/reactive-element` | 2.1.2 | `vendor/@lit/reactive-element` | `1fdaf29e5284fc7ffeab352c51edb3c017d73c4e98f0cd3dc53fb8dd555775e5` |
| `marked` | 18.1.2 | `vendor/marked` | `9e3e0f5beb9c15a671025eb588c64dc8078a529121d1de809f8752bc422ad09d` |
| `dompurify` | 3.4.17 | `vendor/dompurify` | `056cbdae276897208b88c21d1d779adfa09ad7be488a2f510a28e900d3bbffe7` |

檔案內容未修改，只刪除瀏覽器打包用不到的檔案：

- Lit 各套件：刪除 `development/`、`node/`、`*.map`、`README.md`、`logo.svg`、`polyfill-support.*`。
- `marked`：只保留 `package.json`、`LICENSE`、`lib/marked.esm.js`、`lib/marked.d.ts`。
- `dompurify`：只保留 `package.json`、`LICENSE`、`LICENSE-MPL`、`dist/purify.es.mjs`、`dist/purify.es.d.mts`。

### 更新

```bash
cd plugins/webui/web/vendor
npm pack lit@<version>          # lit-html、lit-element、@lit/reactive-element、marked、dompurify 同樣
rm -rf lit && mkdir lit && tar xzf lit-<version>.tgz -C lit --strip-components=1
find . \( -name development -o -name node \) -type d -prune -exec rm -rf {} +
find . \( -name '*.map' -o -name README.md -o -name logo.svg -o -name 'polyfill-support*' -o -name '*.tgz' \) -delete
```

`marked`、`dompurify` 依上面的清單只保留需要的檔案。之後更新上面的表格，並執行 `go generate ./plugins/webui/web`。
