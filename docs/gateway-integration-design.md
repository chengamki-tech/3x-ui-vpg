# GateRoute（3x-ui 客製化 fork）：Gateway（VPNGate + SOCKS5 出口）整合設計

**狀態：設計稿，未實作。** 2026-11-29。Fork 來源：`MHSanaei/3x-ui`，本地 clone `~/workspace/3x-ui-fork`，上游 `main` HEAD `22fe0c4c`（2026-11-29）。相關文件：本地 VPNGate 節點列表 API 設計（`vpngate-bridge-git/docs/local-vpngate-api-design.md`）、aimili 對比（`~/workspace/aimili-vpngate-comparison.md`）、SOCKS5 出口設計（`vpngate-bridge-git/docs/socks5-exits-design.md`）。

> 修正一個前提：上游 3x-ui 的前端是 **React 19 + Ant Design 6 + Vite 8 + TypeScript**，不是 Vue。後端是 Go 1.27（Gin + GORM + Xray-core 子進程）。以下設計以實際程式碼為準。

## 0. 現況與目標

### 現況（2026-11-29，服務已上線）

- 出口住在另外的服務 `vpngate-bridge`（Python）：它拉 VPNGate 清單、探測、起 Docker OpenVPN 網關、sing-box 橋接（VLESS + Hysteria2）、healer 定期檢查、訂閱端點 `https://<你的網域>/sub/<token>`。出口可以是 VPNGate 中繼或靜態 SOCKS5 代理，按國家分組。
- 3x-ui 面板只管客戶端名冊、流量帳本、配額、到期、訂閱（自己的 `internal/sub`）。面板的 Outbounds 頁面（`/panel/panel/outbound`）只看到 `direct`（freedom）與 `blocked`（blackhole）——那是 Xray 設定檔編輯器，不是出口管理器。
- 國家只能靠服務啟動參數 `--countries US` 指定，沒有「選國家、點創建」的操作面。

### 目標（用戶 2026-11-29 16:09、16:31 的原話意譯）

把 VPNGate 出口 **和** SOCKS5 出口全部集成進 3x-ui 裡面、在裡面管理：選國家區碼（US、JP、…）→ 創建 VPN gateway → 用該國出口、可換國家、多節點；池子越大越好（全掃 VPNGate + 全部 SOCKS5）；用戶／流量／到期繼續由 3x-ui 統一管；持久可持續。

### 非目標（這次不做）

- 不重寫 bridge 的探測、評分、黑名單、healer——它們已經跑穩了，面板只管「意圖」（建哪國、幾個、開關），bridge 繼續當執行者。
- 不把 bridge 的 Python 邏輯搬進 Go——那是整個服務的重寫，不在 fork 的範圍內。
- 不動正式環境：fork 的開發與測試在隔離環境做，正式環境的服務與面板不碰，直到切換那天。
- 不承諾「家寬」保證：探測的 `hosting=false` 只是「非機房分類」，不是住宅所有權證明，這一點不變。

## 1. 架構總覽：控制面 vs 資料面

三個服務，各司其職，不互相取代：

| 服務                                                | 角色                                                                                   | 現在的狀態                             |
| --------------------------------------------------- | -------------------------------------------------------------------------------------- | -------------------------------------- |
| **Fork 版 3x-ui 面板**（Go + React）                | **控制面**：Gateway 的建立／開關／換出口／刪除、客戶端／流量／訂閱、Xray 設定檔        | 本設計要做的                           |
| **vpngate-bridge**（Python）                        | **資料面／執行者**：拉清單、探測、Docker OpenVPN 網關、sing-box 橋接、healer、訂閱端點 | 已上線，需新增一個小型管理 API（§3.3） |
| **本地 VPNGate 節點列表 API**（設計已完成，未實作） | **VPNGate 出口來源**：每 5 分鐘抓官方 CSV、SQLite、監控分三層、`127.0.0.1:8090`        | 設計稿在 `local-vpngate-api-design.md` |

關鍵原則：**面板不直接碰 Docker、不直接撥 OpenVPN、不自己探測節點。** 面板只發「意圖」給 bridge（建一個 US gateway、換掉某個出口），bridge 執行並回報狀態。這和面板對 Xray 的關係一模一樣：面板是控制面，Xray 是執行者（`internal/xray/` 監管子進程、gRPC 下指令）。

資料流（建一個 US gateway）：

```
使用者在面板 Gateways 頁選 US → 點「創建」
  → GatewayService（panel）寫 DB（Gateway 意圖：國家 US、來源 VPNGate+SOCKS5、目標 4 個出口）
  → GatewayService 調 bridge 管理 API：POST /gateways {country: "US", sources: ["vpngate","socks5"], count: 4}
  → bridge 挑候選（VPNGate 走本地節點列表 API，SOCKS5 走 socks5-exits.json 池）
  → bridge 逐一探測（現有 probe + score，不過就換下一個）
  → bridge 起 Docker 網關 / 配 sing-box 端口，出口上線
  → bridge 回報出口清單（exit id、kind、label、region/city、IP、端口、延遲、速度）
  → 面板存 Exit 列、頁面顯示每出口一張卡片
  → 訂閱內容更新（§6），客戶端不斷線、連結不變
```

## 2. 資料模型（面板 DB）

新增兩個 GORM 模型，放在 `internal/database/model/model.go`（與 `Node`、`Inbound`、`Host` 同一個檔案），並在 `internal/database/db.go` 的 AutoMigrate 清單註冊＋寫遷移（倉庫硬性規則：模型變動一定要有遷移）。

### `Gateway`——一個國家的出口意圖

| 欄位                     | 說明                                                                                     |
| ------------------------ | ---------------------------------------------------------------------------------------- |
| `Id`                     | 主鍵，自動遞增                                                                           |
| `Country`                | 兩碼國家，例 `US`、`JP`；唯一索引（一個國家一個 Gateway，避免重複建）                    |
| `Label`                  | 顯示名，例 `美國加寬`（用戶給客戶的方案名可放這裡）                                      |
| `Sources`                | 出口來源，`vpngate` / `socks5` / `both`（JSON 陣列）                                     |
| `TargetExits`            | 目標出口數，例 4（每用戶連線帶 5–10 個節點是訂閱層面的事，這裡是該國要維持幾個活躍出口） |
| `Enable`                 | 開關；關掉 = 整個國家的出口下線（bridge 停掉該國的 gateway，端口釋放）                   |
| `Status`                 | 衍生狀態：`active` / `degraded`（部分出口活著） / `down`（全死） / `creating`            |
| `CreatedAt`、`UpdatedAt` | 時間戳                                                                                   |

### `Exit`——一個實際在跑的出口（隧道）

| 欄位                        | 說明                                                                        |
| --------------------------- | --------------------------------------------------------------------------- |
| `Id`                        | 主鍵                                                                        |
| `GatewayId`                 | 外鍵 → `Gateway.Id`                                                         |
| `ExitId`                    | bridge 的出口 slug，例 `us-tx-houston-01`；唯一（bridge 側的穩定身份）      |
| `Kind`                      | `vpngate` 或 `socks5`                                                       |
| `Label`                     | 訂閱裡的標籤，例 `US-TX-Houston-01`（沿用 bridge `label_from_slug` 的規則） |
| `Country`、`Region`、`City` | 國家／州／城市（訂閱標籤與卡片顯示用）                                      |
| `ExitIP`                    | 出口 IP（顯示與診斷用；不當作機密，但也不主動對外公開）                     |
| `VlessPort`、`Hy2Port`      | sing-box 的 VLESS / Hysteria2 端口（訂閱連結用，bridge 回報）               |
| `Status`                    | `active` / `probing` / `failed` / `disabled`                                |
| `LatencyMs`、`SpeedBps`     | 最近一次探測的延遲／速度（bridge 回報，面板只顯示不重算）                   |
| `Hosting`                   | 最近一次探測的 hosting 分類（`false` 才合格；面板只顯示）                   |
| `LastProbeAt`               | 最近一次探測時間                                                            |
| `CreatedAt`、`UpdatedAt`    | 時間戳                                                                      |

### 身份與同步規則

- **Bridge 是出口運行狀態的唯一真相。** 面板 DB 的 `Exit` 是快取＋意圖：bridge 回報什麼，面板就顯示什麼。面板不自己探測、不自己改 `Status`（除了使用者按下的 enable/disable，那是意圖）。
- **出口身份 = `ExitId`（slug）**，沿用 bridge 的命名（`us-<州>-<城市>-<編號>`）；VPNGate 出口的身份沿用 bridge 的（國家，IP）規則。兩邊對不上時，以 bridge 回報為準，面板做一次對帳（reconcile）而不是硬寫。
- **刪除中間出口不重排其他出口的端口**：端口由 bridge 的 `PortRegistry`（`ports.py`）分配且穩定，面板只記錄、不分配。這是 aimili 驗證過的做法（刪槽位不重排，配好的 outbound 不錯位）。

## 3. 後端整合（Go）

### 3.1 新資源的落點（照抄 `Node` 的模式）

`Node` 是最接近的先例：一個外部實體（子面板），有 CRUD、探測、健康檢查、前端頁面。`Gateway` 照同一個骨架做：

| 層            | 檔案（新增）                                                                                        | 對照的現有檔案                                                                                  |
| ------------- | --------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------- |
| Model         | `internal/database/model/model.go`（加 `Gateway`、`Exit`）                                          | `Node`（同檔案，約第 888 行）                                                                   |
| Service       | `internal/web/service/gateway.go`（GatewayService：CRUD、建／刪／開關／換出口、對帳）               | `internal/web/service/node.go`（NodeService，約 1.1k 行）                                       |
| Controller    | `internal/web/controller/gateway.go`（路由註冊在檔案頂部）                                          | `internal/web/controller/node.go`                                                               |
| Job           | `internal/web/job/gateway_sync_job.go`（每 30 秒向 bridge 拉狀態，對帳＋更新 `Exit`）               | `internal/web/job/node_heartbeat_job.go`（每 5 秒）                                             |
| Bridge 客戶端 | `internal/web/service/gateway/bridge_client.go`（loopback HTTP + Bearer token）                     | `internal/web/runtime/remote.go`（對子面板的 HTTPS 呼叫）+ `internal/web/runtime/tls_client.go` |
| 事件          | 經 `internal/eventbus/` 發 `gateway.down` / `gateway.up`（沿用現有 `outbound.down\|up` 的事件形狀） | `internal/eventbus/`                                                                            |

路由（`controller/gateway.go` 頂部註冊，路徑風格照 `Node`）：

```
GET    /panel/api/gateways/list
GET    /panel/api/gateways/get/:id
POST   /panel/api/gateways/add            {country, label, sources, targetExits}
POST   /panel/api/gateways/update/:id
POST   /panel/api/gateways/del/:id
POST   /panel/api/gateways/setEnable/:id
GET    /panel/api/gateways/:id/exits
POST   /panel/api/gateways/:id/exits/:exitId/swap      （換一個出口：bridge 找替補）
POST   /panel/api/gateways/:id/exits/:exitId/setEnable
POST   /panel/api/gateways/:id/exits/:exitId/test      （經該出口實測一次，見 §3.5）
POST   /panel/api/gateways/:id/sync                    （手動對帳）
```

### 3.2 服務層的職責切分

- **GatewayService**：只做面板側的事——寫 DB、驗輸入（國家兩碼、目標數上限）、調 bridge 客戶端、把 bridge 的回報寫回 `Exit`、發事件。**不直接操作 Docker、不探測。**
- **Bridge 客戶端**：一個很薄的 HTTP client（loopback + Bearer token，token 存在 0600 檔案，路徑放設定；超時 10 秒；失敗時回明確錯誤、不重試風暴）。只做序列化／反序列化與錯誤轉譯。
- **對帳 Job**：每 30 秒拉一次 bridge 的出口狀態，比對面板 DB：bridge 多出來的出口補進 `Exit`，面板有但 bridge 沒有的標 `failed`（寬限一次，避免單次拉取抖動誤殺），連續兩次對不上才標 `down`。這是抄 `node.go` 的 dirty／reconcile 思路（`ReconcileNode`、`MarkNodeDirty`），只是對象換成 bridge。
- **Xray 側**：Slice 1 不動 Xray。Slice 2（§7）才把活躍出口合併進 Xray 設定檔當 SOCKS5 outbound，合併點是 `XrayService.GetXrayConfig()` 裡現成的 `mergeSubscriptionOutbounds()` 旁邊（`internal/web/service/xray.go`，約第 1140 行）——同一個「把外部來源的 outbound 附加進設定檔」的模式。

### 3.3 Bridge 側要新增的管理 API（Python，bridge 的工作，面板設計先定契約）

Bridge 今天只有 CLI 參數（`service.py` 的 `--countries`、`--socks5-exits`、`--max-exits` 等）與訂閱端點（`subscription_http.py`，port 8080），**沒有管理 API**。要讓面板「選國家、點創建」，bridge 必須長出一個小型管理 API。這是 fork 之外、bridge 倉庫裡的新工作，契約先在這裡定好：

- **綁定**：只綁 loopback（`127.0.0.1:8091`，可設定），不進 nginx、不對外。
- **認證**：Bearer token，存在 0600 檔案（例 `/etc/vpngate-bridge/gateway-api.token`，產生方式比照 bridge 的 `subscription.key`）。面板的 token 從設定檔讀，不進 DB、不進日誌。
- **格式**：JSON；錯誤回 `{"error": "..."}` 配 HTTP 狀態碼。
- **端點**：

| 端點                                             | 說明                                                                               |
| ------------------------------------------------ | ---------------------------------------------------------------------------------- |
| `GET /health`                                    | 存活檢查                                                                           |
| `GET /gateways`                                  | 全部 gateway 及其出口（含狀態、延遲、速度、端口、標籤）                            |
| `POST /gateways`                                 | 建一個 gateway：`{country, sources, count}`；bridge 挑候選、探測、啟用，回出口清單 |
| `GET /gateways/{country}`                        | 單一國家的 gateway 與出口                                                          |
| `DELETE /gateways/{country}`                     | 下線一個國家的 gateway（停 Docker 網關、釋放端口、清掉該國出口）                   |
| `POST /gateways/{country}/exits/{exitId}/swap`   | 換掉一個出口（bridge 找同國替補，優先同 region；換完端口不變，見 §2）              |
| `POST /gateways/{country}/exits/{exitId}/enable` | 停用／啟用一個出口                                                                 |
| `GET /subscription`                              | 目前訂閱內容（每客戶的連結清單，供面板顯示與核對，不含憑證以外的機密）             |

- **行為約束**：建 gateway 時 bridge 沿用現有的探測與評分（`probe.py` + `selection.py`），不過就換下一個候選，不放寬標準；healer 繼續每 10 分鐘檢查、連續 2 次失敗換替補（現有規則不變）；bridge 的管理 API 只接受面板的意圖，不接受「直接指定某個 IP 當出口」（避免繞過探測；要鎖定指定節點時走 `swap` 的候選流程，由 bridge 驗證後才啟用）。
- **失敗語意**：某國沒有任何候選通過探測時，`POST /gateways` 回 `409` + 原因（例 `no_qualified_exit`），面板顯示「該國目前沒有可用出口」，不建空 gateway、不寫假狀態。

### 3.4 出口來源：VPNGate 與 SOCKS5 怎麼進來

- **VPNGate**：走本地節點列表 API（`127.0.0.1:8090`，設計稿已完成）。Bridge 建 VPNGate gateway 時向它拿某國的候選清單（`/nodes?country=US&status=candidate`），再逐一探測。**只有官方 CSV 能餵 bridge**（設定檔是 `DockerGateway.open()` 的必要條件；首頁 HTML 沒有節點列、PublicVPNList 沒有 `.ovpn`、鏡像只是備援傳輸——見本地 API 設計 §2）。本地 API 掛掉或清單超過 60 分鐘沒更新時，bridge 照舊 fallback 回官方直抓（本地 API 設計 §8 的規則）。
- **SOCKS5**：走現有的 `socks5-exits.json` 池（轉換器 `scripts/build_socks5_exits.py` 從 ur.io 池子轉出，0600）。Bridge 建 SOCKS5 gateway 時從池子裡挑同國候選、探測、啟用。池子本身的更新（定期重掃＋重轉）仍是營運動作，不進面板 v1；面板只顯示「池子裡該國有幾個候選、幾個活躍」。
- **來源偏好**：Gateway 的 `Sources` 欄位讓使用者選 `vpngate` / `socks5` / `both`。預設 `both`（兩邊一起比，同一個評分標準，誰好用誰上）。這個偏好存在面板 DB，建 gateway 時一起傳給 bridge。

### 3.5 探測與測試：抄 aimili 的分層，不要抄它的代碼

- **分層測速**：bridge 建 gateway 時先做便宜的 TCP 連通性粗篩（高併發，淘汰死節點），再對存活節點做完整撥號精驗（現有 `probe()`）。這是 aimili 驗證過的做法；我們今天是逐個撥號，掃全量清單很慢。分層是 bridge 側的優化，放 Slice 2。
- **逐出口實測**：面板的「測試」按鈕經該出口的 SOCKS5 打一次真實請求（沿用 bridge `probe()` 的邏輯，不在面板重寫），結果顯示延遲與出口 IP 國家。後端現成的參考是 `internal/web/service/outbound/outbound.go` 的 `TestOutbound`（經 Xray outbound 測速）——gateway 的測試走 bridge，不走 Xray，所以是另外一條路，但回傳形狀（`{success, delay, error}`）照抄。
- **壞節點冷卻**：bridge 現有的黑名單（`/24` 封 24 小時、24 小時內死 3 次改 7 天）不變。面板不另建冷卻名單，避免兩邊打架。
- **切換後處理**：換出口時，bridge 換完要讓下游重連（aimili 的「強制斷開下游重連」：清 DNS、斷既有連接，避免客戶端卡在黑洞連接上要手動重啟）。Bridge 的 sing-box 側要對齊這個行為，放 Slice 2。

## 4. 前端整合（React + Ant Design）

### 4.1 新頁面：Gateways（不要擴 Outbounds 頁）

**不要把 Gateway 功能塞進現有的 Outbounds 頁。** Outbounds 頁（`frontend/src/pages/xray/outbounds/`，`OutboundsTab.tsx` + `OutboundFormModal.tsx` + 各協議表單）是 Xray 設定檔編輯器：它編的是原始 outbound JSON（vless / vmess / trojan / shadowsocks / socks / wireguard…）。Gateway 是有生命週期的管理實體（建立、探測中、活躍、失敗、停用、換出口），兩者的心智模型不同，硬塞會把兩邊都弄髒。

新頁面落點：

| 項目     | 檔案（新增）                                                                                                                                   | 對照的現有檔案                                                                         |
| -------- | ---------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------- |
| 路由     | `frontend/src/routes/panelRoutes.tsx` 加一條 `{ path: '/gateways', titleKey: 'menu.gateways', icon: GlobalOutlined, component: GatewaysPage }` | 同檔案（`/nodes` 那條）                                                                |
| 頁面     | `frontend/src/pages/gateways/GatewaysPage.tsx`（國家列表＋每國卡片）                                                                           | `frontend/src/pages/nodes/NodesPage.tsx`                                               |
| 卡片     | `frontend/src/pages/gateways/GatewayCard.tsx`（每國一張卡片：國家、來源、目標數、活躍出口數、狀態、開關）                                      | `frontend/src/pages/xray/outbounds/OutboundCardList.tsx`（每 outbound 一張卡片的互動） |
| 出口卡片 | `frontend/src/pages/gateways/ExitCard.tsx`（每出口一張小卡：標籤、城市、IP、延遲、速度、狀態、換／停／刪／測試）                               | 同上                                                                                   |
| 創建表單 | `frontend/src/pages/gateways/GatewayFormModal.tsx`（選國家 → 選來源 → 設目標數 → 創建）                                                        | `frontend/src/pages/nodes/NodeFormModal.tsx`                                           |
| 資料層   | `frontend/src/api/queries/useGatewaysQuery.ts`（TanStack Query hook）                                                                          | `frontend/src/api/queries/useNodesQuery.ts`                                            |
| 型別     | 經 `tools/openapigen` 從 Go 生成（`frontend/src/generated/`，不要手改）                                                                        | 見 CLAUDE.md §5.5                                                                      |

路由註冊後，側邊欄（`frontend/src/layouts/AppSidebar.tsx`，它直接讀 `PANEL_ROUTES`）會自動出現「Gateways」選單，不用另外加選單。

### 4.2 國家選擇器與操作流程（照用戶要的樣子）

1. Gateways 頁頂部：一個國家選擇器（下拉或國旗網格，國家清單來自 bridge／本地 API 的 `/countries`，不是寫死的——今天只有 US 有多個出口，其他國家各 1 個，清單要誠實顯示每國有幾個候選）。
2. 選國家 → 顯示該國現況（候選數、活躍數、來源分佈）→ 設目標出口數（預設 4）與來源偏好 → 點「創建 Gateway」。
3. 創建中顯示進度（bridge 正在探測第 N 個候選）；建好後每出口一張卡片，含標籤、城市、IP、延遲、速度、狀態。
4. 每張出口卡片的操作：**換出口**（bridge 找同國替補）、**停用／啟用**、**測試**（經該出口實測一次）、**刪除**（下線該出口，bridge 視情況補替補）。
5. 每個 Gateway 卡片的操作：**開關**（整國上下線）、**編輯目標數**（bridge 補到目標數或縮減）、**刪除**（整國下線）。
6. 刪除中間出口不重排其他出口的端口與順序（§2 的規則，前端照 `ExitId` 排序，不照陣列下標）。

### 4.3 借 aimili 的互動，不借它的代碼

值得借的互動（做法，不是代碼）：

| 互動                                                                       | 來源              | 落點                                |
| -------------------------------------------------------------------------- | ----------------- | ----------------------------------- |
| 數量＋國家過濾＋僅住宅 → 應用，拉起 N 條隧道                               | aimili 多出口面板 | Gateways 頁的創建表單               |
| 每槽位一張卡片：國家／IP／ISP／端口／狀態，停／啟／刪／換 IP／指派指定節點 | aimili 槽位卡片   | `ExitCard.tsx`                      |
| 分層測速（TCP 粗篩 → 完整精驗）                                            | aimili 關鍵機制   | bridge 側，Slice 2                  |
| 逐槽位出口實測＋壞節點冷卻                                                 | aimili 健康檢查   | bridge healer（現有）＋面板測試按鈕 |
| 切換後強制下游重連                                                         | aimili 關鍵機制   | bridge sing-box 側，Slice 2         |
| 刪除中間槽位不重排端口                                                     | aimili 關鍵機制   | §2 的端口規則                       |

**絕對不抄的東西**（aimili 是 GPL-3.0，我們的 bridge 是 MIT，fork 是 AGPL-3.0——直接複製它的代碼會把授權義務帶進來，而且它的實作有已知問題）：一鍵安裝的 curl 管道執行、不驗證證書／明文 HTTP 拉節點、確定性會話令牌（固定鹽 SHA256）、明文 HTTP 管理後台綁所有網卡、把 6,877 行邏輯加 HTML 全塞一個檔案。**只借鑑互動設計與機制，不複製任何一行代碼。**

## 5. 訂閱：出口怎麼進客戶的訂閱連結

### Slice 1：不動訂閱（最重要的一條）

- 已發出的訂閱連結（`https://<你的網域>/sub/<token>`，bridge 的 `subscription_http.py`，port 8080，nginx `/sub/`）**不變**。Bridge 繼續按現有邏輯產生內容：每活躍出口一組 VLESS + Hysteria2，標籤是出口 slug（`#US-TX-Houston-01-VLESS`）。
- 面板 Gateways 頁只**顯示**訂閱連結（從 bridge 的 `GET /subscription` 拿，或面板已知的 token 格式），不重新產生。使用者在面板建／換出口後，bridge 的訂閱內容自動更新，客戶端下次拉取就拿到新出口，連結本身不換、客戶不斷線。
- 這條是為了保護已經發給使用者的連結。任何會換連結的改動都必須是獨立的決定，不能藏在 Slice 1 裡。

### Slice 2：訂閱統一進面板（以後再議）

- 讓面板自己的訂閱伺服器（`internal/sub/service.go`，約 2.5k 行，產生 raw／JSON／Clash）也輸出 gateway 出口連結（VLESS + Hysteria2，端口與標籤來自 `Exit` 表），變成「一個客戶、一條訂閱、全部出口」。
- 這需要解決 token 遷移：bridge 的 token 是 `HMAC(subscription.key, 客戶身份)`，面板接手就要拿到同一把 key（bridge 的 `subscription.key` 在 state 目錄，0600），或重新發連結給客戶。**這是待決定的問題（§9），Slice 1 不碰。**
- 做到這步後，nginx 的 `/sub/` 可以改指到面板的訂閱伺服器，bridge 的 `subscription_http.py` 退役。但那是切換日的決定，不是開發日的決定。

## 6. 分階段實作計畫

### Slice 0 — 準備（本設計做完後，實作前）

- 遠端 fork 落地：GitHub App 沒有 fork／建 repo 的權限（`403 Resource not accessible by integration`），**需要用戶在 github.com 上點 Fork（MHSanaei/3x-ui → Fork → chengamki-tech）**，或由用戶調整授權。Fork 建好後，把本地 `~/workspace/3x-ui-fork` 的 remote 指到它（`origin` 目前是上游），再推設計文件。
- 決定 §9 的問題（至少前 4 個），否則實作時會反覆。
- 在測試環境（不要用現役伺服器）搭一套能跑的 fork 版面板：`make dist-stub` → `make verify` 先跑通，確認基線是綠的。

### Slice 1 — Gateway 管理面（核心價值，最小可用）

1. 後端：`Gateway` + `Exit` 模型＋遷移、GatewayService、controller 路由、bridge 客戶端、對帳 Job、事件。
2. Bridge 側：管理 API（§3.3）——`GET /gateways`、`POST /gateways`、`DELETE /gateways/{country}`、`POST .../swap`、`GET /subscription`。
3. 前端：Gateways 頁（國家選擇器、創建表單、每國卡片、每出口卡片、換／停／刪／測試）。
4. 驗收：面板建一個 US gateway → 4 個出口上線 → 訂閱內容出現 4 組連結 → 換一個出口 → 訂閱更新、客戶端不斷線 → 關掉 gateway → 出口下線、訂閱清空該國。
5. **不做**：Xray 設定檔合併、訂閱統一、分層測速、儀表板。

### Slice 2 — 深度整合

1. Xray 設定檔合併：活躍出口進 `GetXrayConfig()` 當 SOCKS5 outbound（`mergeSubscriptionOutbounds` 旁邊），面板自己的 inbound 可經 gateway 出口出站；換出口後走現成的 hot apply（`xray/hot_diff.go`），不斷現有連接。
2. 分層測速（bridge）：TCP 粗篩 → 完整精驗。
3. 切換後強制下游重連（bridge sing-box 側）。
4. 訂閱統一進面板（§5 Slice 2，含 token 遷移決定）。

### Slice 3 — 規模與監控

1. 本地 VPNGate 節點列表 API 實作並接進 bridge（設計稿已完成，先按 §9 的決定做）。
2. SOCKS5 池的營運自動化：定期重掃 ur.io → 重轉 `socks5-exits.json` → 面板顯示池子健康（該國候選數、死亡率）。
3. Gateways 頁加監控：每國候選數趨勢、新增／消失、死掉的出口列表（接本地 API 的 `/status`）。
4. 小儀表板（如果 §9 決定要）：每國數量、新增／消失、死掉的節點。

### Slice 4 — 多節點與持久化（以後）

1. Gateway 的 multi-node：面板的 `runtime.Runtime`（Local／Remote）本來就是為多節點設計的；gateway 意圖要不要下發到子節點，是獨立的設計（子節點也要跑 bridge 才有意義）。
2. 崩潰恢復與孤兒清理（bridge 側，aimili 對比裡提到的短板）。

## 7. 授權與歸屬

- **Fork 保持 AGPL-3.0。** 上游 `MHSanaei/3x-ui` 是 AGPL-3.0，fork 是衍生作品，必須保留 `LICENSE`（AGPL-3.0 全文）、保留原作者歸屬、在顯眼處說明這是 `MHSanaei/3x-ui` 的 fork 並標出改動。不要把授權改成 MIT，也不要刪掉上游的版權聲明。
- **不要把 aimili 的代碼帶進來。** aimili-vpngate 是 GPL-3.0，只借鑑互動設計與機制（§4.3），不複製任何代碼。GPL-3.0 與 AGPL-3.0 都是 copyleft，直接複製會產生授權義務與混亂；我們的做法是「看懂做法、自己重寫」。
- **Bridge（MIT）與 fork（AGPL-3.0）是兩個倉庫、兩種授權，中間只走 HTTP API。** 這樣授權不互相傳染：fork 不包含 bridge 的代碼，bridge 也不包含 fork 的代碼。管理 API 的契約（§3.3）是兩個倉庫之間的介面，不是代碼共享。

## 8. 倉庫硬性規則（實作時必須遵守，見上游 `CLAUDE.md`）

- Controller 要薄，商業邏輯放 service；改行為先看 service，不是 controller。
- 新增 `g.POST` / `g.GET` 必須在 `frontend/src/pages/api-docs/endpoints.ts` 加對應條目，再跑 `make gen`（`TestRouteRegistryContract` 會驗）。
- 跨 API 邊界的新 Go struct 必須加進 `tools/openapigen/main.go` 的 `StructAllow`，否則不會生成前端型別；再把 `frontend/public/openapi.json` 複製到 `docs/public/openapi.json` 並跑 `pnpm gen:api`。
- 新增英文 i18n key 要進 `internal/web/translation/` 的 14 個 locale JSON，且同一 commit 內必須在 `frontend/src` 或 Go 引用到（否則 `i18n-dead-keys` 測試失敗）。
- DB／模型變動要在 `internal/database/db.go` 寫遷移。
- 會改變 inbound／client 的操作要走 `runtime.Runtime`（Local／Remote），不要直接調 `internal/xray/api.go`。Gateway 本身不走 `runtime.Runtime`（它的執行者是 bridge，不是 Xray），但 Slice 2 的 Xray outbound 合併要走現成的 `XrayService` 路徑。
- Go 測試用標準庫 `testing`（不用 testify），表驅動；前端用 Vitest。提交訊息用 Conventional Commits（`feat(gateway): ...`）。
- 提交前跑 `make verify`（gen-check + lint + typecheck + test + build）。

## 9. 待決定的問題（需要用戶決定）

1. **Slice 1 的訂閱不動，可以嗎？**（§5：客戶連結不變，bridge 繼續出訂閱；面板只管 gateway。）
2. **Gateway 的粒度**：一個國家一個 Gateway（`Country` 唯一），還是允許同一國家建多個 Gateway（例：兩個 US gateway，一個走 VPNGate、一個走 SOCKS5）？本設計預設前者（簡單），後者要改唯一索引。
3. **目標出口數的預設值**：每國預設 4 個可以嗎？（今天現役就是 4 個。）
4. **來源偏好的預設值**：預設 `both`（VPNGate + SOCKS5 一起比）可以嗎？還是預設只用 SOCKS5（因為 VPNGate 美國中繼現在全死）？
5. **訂閱統一的時機與 token 遷移**（§5 Slice 2）：以後面板接手訂閱時，沿用 bridge 的 `subscription.key`（連結不變），還是重新發連結給客戶？
6. **Bridge 管理 API 的端口與 token 存放**：`127.0.0.1:8091`、token 放 `/etc/vpngate-bridge/gateway-api.token`（0600），可以嗎？
7. **本地 VPNGate 節點列表 API 的 9 個問題**（見 `local-vpngate-api-design.md` §11：抓取頻率、Tier-1 範圍、UDP 靜默、保留期限、PublicVPNList、儀表板、過期閾值、鏡像備援、SOCKS5 是否進同一份清單）——這些決定了 Slice 3 的做法。
8. **Fork 的名字與公開性**：倉庫就叫 `chengamki-tech/3x-ui`（公開，AGPL-3.0），可以嗎？還是要另外取名字？（任務要求不自創品牌名，這裡先用 `3x-ui`。）
9. **測試環境**：實作時用哪台機器跑測試版面板（不要用正式環境）？

## 附錄：Fork 的現況（2026-11-29）

- **遠端 fork 尚未建立。** GitHub 連接器（GitHub App）沒有 fork 或新建 repo 的權限：`fork_repository` 與 `create_repository` 都回 `403 Resource not accessible by integration`。這不是憑證錯誤，是 App 的權限範圍問題。
- **本地 clone 已完成**：`~/workspace/3x-ui-fork`，上游 `main` HEAD `22fe0c4c`，122 MB，`origin` 指向 `MHSanaei/3x-ui`。
- **下一步**：用戶在 github.com 上打開 `MHSanaei/3x-ui` → 點 **Fork** → 選 `chengamki-tech`。建好後，把本地 clone 的 remote 指到 `chengamki-tech/3x-ui`，再推本設計文件與後續實作。
- **注意**：上游 clone 的內容在處理時觸發過一次執行風險檢查——之後不要在 clone 裡跑 `git` 指令以外的東西（不建置、不測試、不執行上游腳本），只做純文字閱讀；設計文件是我們自己寫的文字，不受影響。
