# pacer 產品需求文件（PRD）

**繁體中文** · [English](./PRD.en.md) · [回到 README](./README.md)

本文件定義「要做什麼、做到什麼程度」。公式、預設值與介面契約以 [IMPLEMENTATION.md](./IMPLEMENTATION.md) 為準。

## 1. 產品背景與核心問題

目前的本機資源監控工具不適合直接拿來做 AI 並發決策：

- **Stats、RunCat Neo**：以 macOS 為主的視覺化工具，定時輪詢並顯示給人看，沒有供 AI 做並發決策的 MCP 介面。
- **Netdata**：提供 MCP，但架構龐大、採 GPL-3.0 授權，且定位是監控，不提供帶狀態的並發租約。

把原始 CPU / RAM 數據直接交給 LLM 決定並發數，會遇到三個問題：

1. **模型判斷不一致**：不同模型對同一組數字給出的並發數差異很大。
2. **瞬時抖動誤判**：背景行程的短暫突波讓 AI 誤判系統滿載，吞吐率驟降。
3. **多 Agent 競態超賣（Oversell）**：多個子代理同時查到「尚餘 8 GB 記憶體」，各自啟動任務，最終卡死或 OOM。

## 2. 產品定位與目標

pacer 是跨平台、單一執行檔的**本機 AI 資源仲介器（Local Resource Broker）**。它持續採樣本機資源，以確定性演算法計算可安全開啟的並發額度，並以短效租約防止多個智能體重複使用同一份餘量。

**前提與限制**：pacer 是**自願遵守**的協調機制。它能保證自己核發的租約不超過上限，但無法約束不申請租約的行程，也不保證系統絕不 OOM。選用的 `pacer hook`（F13）能擋下 Agent 直接執行的編譯與測試，但仍不是完整的強制機制。

## 3. 目標使用者與支援環境

- **使用者**：在本機以多 Agent 並行開發、測試、編譯或推理的開發者與團隊。
- **作業系統**：Windows、macOS、Linux，各支援 amd64 與 arm64。
- **MCP 智能體**：Claude Code、Codex、Antigravity，以及其他支援 MCP `stdio` 的工具。
- **Shell 智能體**：GLM、Qwen、DeepSeek 封裝工具、自建 CLI Agent 與本機腳本。

## 4. 名詞定義

| 名詞 | 定義 |
|---|---|
| 名額（slot） | 一個並發單位，例如一個編譯 worker、一個測試 worker 或一個子代理 |
| Task Profile | 某類任務每個名額的估算 CPU 與記憶體成本，可另設該類型的合計名額上限 |
| 租約（Lease） | 某個 owner 在 TTL 內持有的 N 個名額 |
| `max_safe_concurrency` | 此刻還能**額外**核發給該任務類型的名額上限，已扣除現有租約 |
| `recommended_concurrency` | 建議申請量，不大於 `max_safe_concurrency`，為其他 Agent 留下空間 |
| `throttle` | `max_safe_concurrency` 為 0 時為 `true` |

查詢額度只供參考，不會保留資源。**只有成功申請的租約才算取得額度。**

## 5. 功能需求

P0 為 MVP 必要項目，P1 為 MVP 之後的項目，「暫緩」為出現實際需求才做的項目。

目前進度：F1–F8、F11、F12、F13 與 F14 已完成；F9 與 F10 暫緩。

| 編號 | 優先級 | 功能 | 需求 |
|---|---|---|---|
| F1 | P0 | 背景採樣 | 每秒採樣 CPU 使用率、可用記憶體與磁碟剩餘空間；磁碟空間不足時停止核發；CPU 使用 10 秒 EMA；記憶體取 EMA 與瞬間值的較小者；CPU 連續高負載時觸發硬煞車 |
| F2 | P0 | 確定性額度 | 內建 `cpu_heavy`、`mem_heavy`、`io_heavy`、`agent_spawn`；相同輸入必須得到相同的額度、限制因素與原因說明 |
| F3 | P0 | 短效租約 | 支援申請、續租、釋放與逾時回收；預設 TTL 60 秒，可指定單次 TTL（預設上限 3600 秒）並重複續租；支援部分核發，也可要求完整核發；處理用量尚未反映到系統指標時的重複扣除 |
| F4 | P0 | 共享 Daemon | 首次使用時自動啟動；同一使用者的所有 MCP 與 CLI 行程共用一個 Daemon；預設閒置 30 分鐘後自動結束，可設為常駐 |
| F5 | P0 | MCP 與 CLI | MCP 使用 `stdio`；查詢與租約 CLI 支援 `--json` 及固定的 Exit Code |
| F6 | P0 | 受管執行 | `pacer run -- <command>` 自動申請租約、執行命令、定期續租，並在結束時釋放 |
| F7 | P0 | 設定與診斷 | 支援設定檔，以及 `status`、`doctor`、`stop`、`lease list` |
| F8 | P0 | Agent 規則範本 | 提供 `AGENTS.md`、`SKILL.md` 與 Claude Code、Codex、Antigravity 的設定範例 |
| F9 | 暫緩 | 本機 Streamable HTTP | 由 Daemon 提供 MCP HTTP 端點。需要固定網址與長期 Token，且 Daemon 必須常駐；待有工具只支援 HTTP 時再做 |
| F10 | 暫緩 | 其他採集來源 | GPU 指標與 Netdata；待有多個 Agent 同時使用 GPU 的需求時再設計 |
| F11 | P1 | 容器資源限制 | 依 cgroup v2 的 CPU 與記憶體限制計算額度；cgroup v1 只由 `doctor` 警告 |
| F12 | P1 | 使用紀錄 | 在本機記錄每次核發、結束與放棄等待，不含命令內容；`pacer stats` 彙整使用次數、時間、限流與逾時比例 |
| F13 | P1 | 強制執行 | `pacer hook` 供 Agent 的執行前 hook 呼叫，擋下未透過 pacer 的編譯與測試並提示正確寫法；pacer 無法使用時放行；記錄結果但不含命令內容 |
| F14 | P1 | Plugin | 將 hook 與 skill 打包，供 Claude Code、Codex、Antigravity 與 Kimi Code 安裝；GLM 與 DeepSeek 透過 Claude Code 使用 |

### 為什麼需要受管執行

Agent 執行長時間的阻塞命令時，通常無法同時呼叫續租工具，租約會在任務仍執行時過期。因此：

- **執行命令**：使用 `pacer run`，由行程負責續租。
- **啟動子代理等無法包裝的工作**：直接申請租約，並指定足以涵蓋工作的 TTL，完成後主動釋放。

## 6. 非功能需求

| 項目 | 要求 |
|---|---|
| 記憶體 | Daemon 閒置 5 分鐘後，常駐記憶體（RSS / Working Set）低於 30 MB |
| CPU | 無請求時，5 分鐘平均低於單一邏輯核心的 0.5% |
| 延遲 | Daemon 已啟動時，額度查詢的本機 HTTP 往返 P50 < 20 ms、P99 < 50 ms |
| 冷啟動 | 首次呼叫自動啟動 Daemon 並取得結果，3 秒內完成 |
| 部署 | `CGO_ENABLED=0`；目標機器不需 Python、Node.js、Docker 或系統服務管理器 |
| 並發安全 | 通過 `go test -race`；租約總成本不得超過帳本上限 |
| 授權 | 專案採 MIT；不得引入 GPL 相依套件 |

### 安全與隱私

- 只監聽 `127.0.0.1`，所有 API 都需要隨機 Bearer Token。
- Token 檔案只允許目前使用者存取：Unix 使用 `0600`；Windows 依賴使用者家目錄的 ACL。
- Daemon 不執行任何使用者命令。只有 `pacer run` 會執行使用者明確傳入的命令，且不經過 shell 解譯。
- 不傳送遙測資料。

## 7. 不在 MVP 範圍內

- 圖形介面、系統狀態列圖示與長期歷史資料庫。
- GPU / VRAM、溫度與風扇監控。
- 跨主機排程，或 Windows 主機與 WSL2、容器之間的狀態共享。
- 強制終止行程或限制其資源用量。
- 申請排隊與公平性保證；額度不足時由呼叫端重試。
- 磁碟 I/O 忙碌程度偵測；`io_heavy` 在 MVP 以固定名額上限控制。

## 8. MVP 驗收標準

| 編號 | 對應 | 驗收條件 |
|---|---|---|
| A1 | F4 | 從同一份原始碼建置 Windows、macOS、Linux × amd64、arm64 共 6 個執行檔 |
| A2 | F3、F4、F5 | 以假採集器固定為 5 邏輯核心、CPU 0%、記憶體充足（`cpu_heavy` 上限為 4）；5 個 CLI 與 2 個 MCP client 同時各申請 1 個名額，總核發數必須**恰好為 4**，其餘 3 個收到 `granted_count: 0` |
| A3 | F3 | 持有 60 秒租約的 client 異常結束後，額度在到期後 2 秒內歸還 |
| A4 | F1 | CPU 單次突波至 100% 不觸發硬煞車；連續 5 次 ≥ 95% 必須觸發 |
| A5 | F2 | IMPLEMENTATION.md 第 4.6 節的七個計算範例均通過測試 |
| A6 | F6 | `pacer run` 執行 150 秒的命令期間租約持續有效；命令結束後立即釋放，並回傳相同的 Exit Code |
| A7 | F4 | 20 個行程同時冷啟動時，最後只有一個 Daemon，且所有行程都取得有效回應 |
| A8 | F7 | 設定檔無效時，CLI 指出錯誤欄位並以 Exit Code 2 結束，不得默默改用預設值 |
| A9 | F5、F8 | 完成 Claude Code（MCP `stdio`）與任一 Shell Agent（CLI）的端到端流程 |
| A10 | 非功能 | 在 Windows、macOS、Linux 各至少一台實機上量測，符合第 6 節的記憶體、CPU、延遲與冷啟動要求 |
| A11 | 安全 | 無 Token 或 Token 錯誤回傳 401；帶有 `Origin` 或錯誤 `Host` 的請求回傳 403 |
| A12 | F2、F3 | 租約超過 15 秒且任務閒置時，再次申請仍不會使租約總成本超過帳本上限 |

### 驗收進度

| 編號 | 狀態 | 依據 |
|---|---|---|
| A1 | 通過 | 發行流程建置六個執行檔 |
| A2、A3、A6、A7、A8、A11 | 通過 | `tests/` 的端到端測試，CI 在三個平台執行 |
| A4、A5、A12 | 通過 | `internal/broker` 的單元測試 |
| A9 | 通過 | 在 Windows 上實際使用 Claude Code（MCP `stdio`）與 Codex（CLI） |
| A10 | **部分完成** | 閒置 5 分鐘後，Windows 記憶體 12.3 MB、額度查詢 P99 0.57 ms；macOS（arm64、10 核心）記憶體 13.5 MB、CPU 0.054%、P99 0.16 ms，冷啟動 1.4 秒。Linux 實機尚未量測 |

尚未驗證：系統休眠後恢復、Windows 主控台的實際 Ctrl+C，以及 `mem_heavy` 與 `io_heavy` 的任務成本。plugin 的擋下與改正流程已在 Claude Code、Codex CLI 與 Antigravity CLI 實測（皆為 Windows）；Kimi Code、Antigravity 桌面版與 IDE 尚未實測。
