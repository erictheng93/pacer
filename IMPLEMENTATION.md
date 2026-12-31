# pacer 實作規格

**繁體中文** · [English](./IMPLEMENTATION.en.md) · [回到 README](./README.md)

本文件是架構、演算法與介面的契約。產品範圍與驗收標準見 [PRD.md](./PRD.md)。

> **給實作 Agent**：整合第三方套件前，先用 `go doc` 確認已安裝版本的 API，不要憑記憶猜測方法名稱。改變本文件的公式、預設值或 JSON 欄位時，須同步更新範例與測試。

## 1. 技術棧

| 項目 | 選擇 |
|---|---|
| Go | 1.26.12 以上；發行版使用 `CGO_ENABLED=0` |
| 系統指標 | `github.com/shirou/gopsutil/v4` |
| MCP | 官方 `github.com/modelcontextprotocol/go-sdk`，只能由 `internal/mcpserver` 匯入 |
| 系統呼叫 | `golang.org/x/sys`，用於檔案鎖與背景行程 |
| CLI、HTTP、JSON、日誌 | 標準庫 `flag`、`net/http`、`encoding/json`、`log/slog` |

Go 版本下限來自相依套件：2026-12-24 查得 gopsutil v4.26.11 要求 Go 1.26.0，go-sdk v1.9.1 要求 Go 1.25.0。`go.mod` 另指定修補版本，因為 CI 與發行流程會安裝它所寫的版本；標準庫有安全修正時須一併調高，CI 以 `govulncheck` 檢查。版本由 `go.mod` 與 `go.sum` 鎖定。

## 2. 架構

```text
Claude Code / Codex ──stdio──> pacer mcp ──┐
Shell Agent ─────────────────> pacer CLI ──┼─ HTTP 127.0.0.1 ─> pacer daemon
長時間命令 ──────────────────> pacer run ──┘                     ├─ Sampler
                                                                ├─ Estimator
                                                                └─ LeaseManager
```

- `daemon` 是唯一持有採樣與租約狀態的行程。
- `mcp` 與 CLI 是薄轉發層，不自行計算額度。
- `pacer hook` 由 Agent 在執行命令前呼叫，只判斷命令是否經過 `pacer run`，不申請租約（見第 9.3 節）。
- `broker` 不得匯入 HTTP、CLI 或 MCP 套件。
- `Estimator` 是純函式：輸入快照、租約、設定與時間，輸出額度。

### 目錄結構

```text
pacer/
├── cmd/pacer/main.go
├── internal/
│   ├── broker/
│   │   ├── broker.go            # 互斥鎖與整體協調
│   │   ├── sampler.go           # 採樣、EMA、硬煞車
│   │   ├── estimator.go         # 額度純函式
│   │   ├── history.go           # 產生使用紀錄事件
│   │   └── lease.go             # 租約表
│   ├── cli/
│   │   ├── commands.go          # 子命令與輸出
│   │   ├── doctor.go
│   │   ├── hook.go              # Agent 的 PreToolUse hook
│   │   ├── stats.go             # 彙整使用紀錄
│   │   ├── signal_unix.go
│   │   ├── signal_windows.go
│   │   └── run.go               # pacer run
│   ├── config/config.go         # 設定、預設值、驗證與路徑
│   ├── daemon/
│   │   ├── server.go
│   │   ├── client.go            # 連線與自動啟動
│   │   ├── state.go             # daemon.json、history.jsonl 與 hook.jsonl
│   │   ├── lock_unix.go
│   │   ├── lock_windows.go
│   │   ├── spawn_unix.go
│   │   └── spawn_windows.go
│   ├── mcpserver/server.go      # MCP Tool 與 schema
│   ├── protocol/types.go        # 共用 JSON 型別
│   └── provider/
│       ├── provider.go          # MetricsProvider 與 Snapshot
│       ├── gopsutil.go
│       ├── cgroup.go            # 容器的 CPU 與記憶體限制
│       └── fake.go              # 測試用
├── docs/
│   ├── USER_MANUAL.md           # 使用手冊
│   └── agents/
│       ├── AGENTS.md
│       └── mcp-configs.md
├── .claude-plugin/marketplace.json  # Claude Code 與 Codex 共用的 plugin 目錄
├── plugins/pacer/               # 各 Agent 的 plugin（見第 9.4 節）
├── scripts/adoption.py          # 從 Claude Code 紀錄估算使用率、檢視誤擋
├── tests/                       # 端到端測試
├── go.mod
├── go.sum
└── Makefile                     # test、race、build-all
```

時間以 `now func() time.Time` 注入，不另建 Clock 介面。`MetricsProvider` 有正式與測試兩種實作，因此保留介面。

## 3. 採樣

### 3.1 快照

```go
type Snapshot struct {
    At             time.Time
    LogicalCores   float64 // 容器配額可能不是整數，例如 1.5
    CPUPercent     float64 // 佔 LogicalCores 的 0–100
    TotalRAMMB     float64
    AvailRAMMB     float64 // 使用 gopsutil 的 Available，不得使用 Free
    DiskFreeMB     float64 // disk_paths 中最小的剩餘空間
}

type MetricsProvider interface {
    Snapshot(context.Context) (Snapshot, error)
}
```

1 MB 在本文件中指 1,048,576 bytes。

**容量一律以 `float64` 計算。** gopsutil 回傳的 `uint64` 必須在 provider 內轉換；若以無號整數計算「可用量 − 保留量」，結果為負時會下溢成極大的額度。

**容器資源限制（cgroup v2）**：在 Linux 上，provider 讀取自身 cgroup 及其可見上層的限制，並取最嚴格者：
- 核心數為宿主機核心數與各層 `cpu.max` 配額的最小值。
- 可用核心數為宿主機閒置核心數與各層「配額 − `cpu.stat` 實際用量」的最小值，再換算成 `CPUPercent`；EMA 與硬煞車不需另外處理。
- 總 RAM 取各層 `memory.max` 的最小值；可用 RAM 取各層 `memory.max − (memory.current − inactive_file)` 的最小值。
- 檔案不存在或值為 `max` 代表沒有該限制；限制存在但無法讀取時視為採樣失敗，不得改用宿主機數值。

**所有平台都不使用 load average。** gopsutil 在 Windows 的前幾個取樣週期可能回傳 0，效能計數器建立失敗時甚至會回傳 0 且沒有錯誤，會被誤認為系統閒置。

### 3.2 EMA

- 採樣間隔固定為 1 秒，`α = 2 / (ema_window_seconds + 1)`；預設視窗 10 秒，`α ≈ 0.1818`。
- `ema = α × current + (1 − α) × previous`，套用於 CPU 使用率與可用記憶體。
- 額度計算使用的可用記憶體為 `min(EMA, 瞬間值)`。

**暖機**：Daemon 先以 200 ms 間隔取得 5 個有效樣本，以算術平均作為 EMA 初值，完成後才對外服務。第一次 CPU 讀值若只是建立差分基準，須捨棄。

**採樣中斷**：
- 採樣不得在 broker 的互斥鎖內執行，只有更新快照時才取得鎖。
- 單次失敗時保留上一份快照並記錄錯誤。
- 最後一次成功採樣超過 10 秒時，停止核發，`limiting_factor` 為 `metrics_unavailable`。
- 兩次成功採樣相隔超過 10 秒（例如系統休眠）時，重新暖機；完成前同樣停止核發。

### 3.3 CPU 硬煞車

- 瞬間 CPU **連續 5 次 ≥ 95%** 時啟動。
- 瞬間 CPU **連續 3 次 < 85%** 時解除。
- 上述門檻與次數可在設定檔的 `burst_guard` 調整。
- 啟動期間所有任務類型的 `max_safe_concurrency` 為 0；既有租約仍可續租與釋放。

## 4. 額度計算

### 4.1 預設 Task Profile

| 類型 | CPU／名額 | RAM／名額 | 合計名額上限 | 用途 |
|---|---:|---:|---:|---|
| `cpu_heavy` | 1.0 核 | 512 MB | 無 | 編譯、打包、密集運算 |
| `mem_heavy` | 1.0 核 | 3072 MB | 4 | 瀏覽器自動化、JVM／Node 記憶體密集測試 |
| `io_heavy` | 1.5 核 | 1024 MB | 6 | 套件安裝、檔案掃描、大量 Git／磁碟讀寫 |
| `agent_spawn` | 0.5 核 | 256 MB | 6 | 啟動子代理本身 |

`max_concurrency` 是該類型**所有有效租約的合計上限**，不是單次申請的上限；`0` 代表無上限。

> `cpu_heavy` 已用一個 Go 專案校準，`io_heavy` 已用套件安裝校準，`agent_spawn` 只量過閒置的子代理；**`mem_heavy` 仍是尚未校準的起始值**。TypeScript、Rust、C++ 等編譯可能更吃記憶體，請實測後在設定檔調高，或改用 `mem_heavy`。

**`cpu_heavy` 的量測**（pacer 自身，Go 1.26，24 邏輯核心，每種設定各量一次；`N` 為 `go -p N`）。Windows 為整棵行程樹的已認可記憶體峰值，Linux 為容器的匿名記憶體峰值：

| 工作 | N | 記憶體峰值 | 平均使用核心 |
|---|---:|---:|---:|
| Windows：完整重新編譯 | 1 | 425 MB | 0.57 |
| | 2 | 532 MB | 0.97 |
| | 4 | 570 MB | 1.45 |
| | 8 | 1056 MB | 2.63 |
| Linux：`-race` 編譯並連結所有測試 | 1 | 524 MB | 0.77 |
| | 4 | 414 MB | 1.30 |
| | 8 | 515 MB | 2.69 |

單一 worker 的峰值為 425–524 MB，之後每增加一個 worker 的增量小得多，因此多個名額時，每名額 512 MB 偏保守。CPU 成本維持 1.0 核，以涵蓋瞬間高峰。

**`io_heavy` 的量測**（Windows，24 邏輯核心）：依鎖定檔安裝同一組相依套件（Node 約 800–900 個，Composer 約 160 個），不執行安裝腳本，每種情況各 3 次，表中為中位數。記憶體是整棵行程樹的 RSS 峰值，與上表的已認可記憶體不同；量測時可用記憶體只有約 2–5 GB，數值可能偏低。

| 工具 | 快取 | 記憶體峰值 | 平均使用核心 |
|---|---|---:|---:|
| npm 12.2 | 無 | 449 MB | 2.28 |
| | 有 | 1034 MB | 1.95 |
| pnpm 10.26 | 無 | 1370 MB | 4.67 |
| | 有 | 679 MB | 2.21 |
| Bun 1.4 | 無 | 219 MB | 0.58 |
| | 有 | 23 MB | 0.24 |
| Composer 2.11 | 無 | 225 MB | 0.56 |
| | 有 | 213 MB | 0.79 |

一個名額代表一次安裝。1024 MB 約可涵蓋 npm 與有快取的 pnpm，pnpm 重新下載時會超過。CPU 取接近平均值的 1.5 核；設為 2 核時，雙核電腦扣除保留量後永遠無法核發。磁碟讀寫量未量測，因此 6 個名額的上限仍是估計值，檔案掃描與 Git 操作也尚未量測。

**`agent_spawn` 的量測**（Claude Code 2.1.358，Windows，量一次）：同時執行 3 個只等待的子代理時，主行程的已認可記憶體維持在 328–343 MB，沒有可辨識的增加，因為子代理在同一個行程內執行。256 MB 是為對話內容變長與其執行的小型命令保留的餘裕，並非量測值。

以**獨立行程**執行的 Agent（例如另外啟動 `claude` 或 `codex`）不適用此值：同一次量測中，整個工作階段連同 MCP 伺服器等子行程約 1 GB。這種用法請在設定檔新增自訂類型。

`agent_spawn` 只涵蓋子代理本身；子代理執行編譯或測試時須另外申請租約。

### 4.2 系統保留量

- CPU：`cpu_reserve = 邏輯核心數 × reserve.cpu_pct / 100`，預設 20%。
- RAM：`ram_reserve = min(reserve.ram_mb, 總 RAM × 20%)`，預設 1024 MB。`min()` 避免小記憶體機器保留過多，也不會在門檻附近跳變。
- 磁碟：任一監控路徑的剩餘空間低於 `reserve.disk_free_mb`（預設 4096 MB）時，停止核發**所有**任務類型。

設定的 RAM 保留量因上限而降低時，`doctor` 必須顯示實際生效值。

### 4.3 公式

對每個有效租約 `i`：

```text
cost_i    = 名額數 × 該類型的單位成本
ramp_i    = clamp(租約年齡秒數 / lease_ramp_seconds, 0, 1)   # 預設 15 秒
pending_i = cost_i × (1 − ramp_i)
```

租約年齡從**首次核發**起算，續租不重置。

CPU 與 RAM 各自計算兩個上限，再取較小值：

```text
cpu_ledger   = logical_cores − cpu_reserve − Σ cpu_cost
cpu_measured = logical_cores − cpu_reserve − logical_cores × cpu_ema% − Σ cpu_pending
cpu_free     = max(0, min(cpu_ledger, cpu_measured))

ram_ledger   = total_ram − ram_reserve − Σ ram_cost
ram_measured = min(avail_ram_ema, avail_ram_now) − ram_reserve − Σ ram_pending
ram_free     = max(0, min(ram_ledger, ram_measured))
```

- **帳本上限**保證所有租約的估算總成本不超過機器容量，即使租約長時間閒置也不會重複核發。
- **實測上限**反映其他程式的用量。新任務的用量需要時間才會出現在指標中，因此在 ramp 期間逐步取消預扣，避免重複扣除。

兩者缺一不可：只有實測上限時，閒置租約的額度會在 ramp 結束後被重複核發。

名額計算：

```text
cpu_slots = floor(cpu_free / profile.cpu_cores + 1e-9)
ram_slots = floor(ram_free / profile.ram_mb + 1e-9)
cap_slots = max(0, profile.max_concurrency − 該類型已核發名額)   # 無上限時略過

max_safe    = min(cpu_slots, ram_slots, cap_slots)
              # 硬煞車、磁碟不足或指標失效時為 0
recommended = 0                                 若 max_safe = 0
              max(1, floor(max_safe × 0.75))    其他情況
throttle    = (max_safe == 0)
```

### 4.4 限制因素

`limiting_factor` 是決定 `max_safe` 的因素，即使 `throttle` 為 `false` 也會回傳。多個因素同時成立時，依下列順序取第一個：

1. `metrics_unavailable`
2. `cpu_brake`
3. `capacity`：沒有任何租約與其他負載時，帳本上限仍不足 1 個名額
4. `disk`
5. `ram`
6. `cpu`
7. `profile_cap`

### 4.5 重試時間

- 可以核發，或限制因素為 `capacity` 時，`retry_after_ms = 0`。
- 其他情況固定為 `5000`。

申請因 `allow_partial: false` 且額度不足而未核發時，即使查詢額度不為 0，仍回傳 `throttle: true` 與 `retry_after_ms: 5000`。

### 4.6 計算範例（必須成為測試案例）

| 案例 | 核心 | 總 RAM | CPU EMA | 可用 RAM | 現有租約 | 年齡 | 查詢類型 | CPU 可用 | RAM 可用 | `max_safe` | `recommended` | `limiting_factor` |
|---|---:|---:|---:|---:|---|---:|---|---:|---:|---:|---:|---|
| A 任務已穩定 | 10 | 16384 | 30% | 9216 | `agent_spawn` × 1 | 60 | `cpu_heavy` | 5.0 | 8192.0 | 5 | 3 | `cpu` |
| B 剛核發 | 10 | 16384 | 10% | 12000 | `cpu_heavy` × 2 | 3 | `cpu_heavy` | 5.4 | 10156.8 | 5 | 3 | `cpu` |
| C RAM 不足 | 8 | 16384 | 20% | 4000 | 無 | 0 | `mem_heavy` | 4.8 | 2976.0 | 0 | 0 | `ram` |
| D 租約閒置 | 10 | 16384 | 0% | 14000 | `cpu_heavy` × 8 | 60 | `cpu_heavy` | 0.0 | 11264.0 | 0 | 0 | `cpu` |
| E 可用 RAM 低於保留量 | 8 | 16384 | 20% | 900 | 無 | 0 | `cpu_heavy` | 4.8 | 0.0 | 0 | 0 | `ram` |
| F 類型已達上限 | 64 | 131072 | 25% | 100000 | `io_heavy` × 6 | 60 | `io_heavy` | 35.2 | 98976.0 | 0 | 0 | `profile_cap` |
| G 4 GB 小型機器 | 4 | 4096 | 20% | 2048 | 無 | 0 | `cpu_heavy` | 2.4 | 1228.8 | 2 | 1 | `ram` |

RAM 單位為 MB，年齡單位為秒，CPU 可用單位為核。各案例使用預設設定，磁碟空間充足、硬煞車未啟動，瞬間可用 RAM 等於 EMA。

### 4.7 已知限制

- 任務若在 ramp 結束後才開始大量使用資源，實測上限可能暫時高估；帳本上限仍然有效。
- 任務的實際用量超過 Profile 時，要等實測值上升後才會反映。
- 容器只支援 cgroup v2 的 `cpu.max` 與 `memory.max`；不讀取 cpuset 與 `memory.high`。使用 cgroup v1 的容器仍會看到宿主機的指標，由 `doctor` 警告。

## 5. 租約

### 5.1 狀態與原子性

租約只有一個有效狀態：`active`。釋放或到期後即從租約表移除。

申請時必須在**同一把互斥鎖內**完成：清除到期租約 → 檢查 `idempotency_key` → 計算額度 → 寫入租約。不得先查額度、解鎖後再寫入。

到期租約在每次租約或額度操作（包含續租）前清除，另由每秒一次的背景工作清除。

### 5.2 規則

- `allow_partial` 預設為 `true`：核發 `min(requested_count, max_safe)`。
- `allow_partial` 為 `false` 時，`max_safe` 小於 `requested_count` 就不核發。
- 最低需求（允許部分核發時為 1，否則為 `requested_count`）超過空機狀態下的帳本上限或該類型的 `max_concurrency` 時，回傳 `profile_exceeds_capacity`，因為重試不會成功。
- TTL 必須介於 10 秒與 `max_lease_ttl_seconds`。此上限限制**單次** TTL，不限制累計壽命；租約可無限次續租。
- 續租將到期時間設為 `現在 + TTL`。未指定 TTL 時沿用該租約目前的 TTL；指定時取代它。續租不改變名額，也不受硬煞車影響。
- 到期或不存在的租約不能續租，回傳 `lease_not_found`。
- 釋放具冪等性：租約不存在時仍成功，並回傳 `released: false`。
- `idempotency_key` 為選填。對應的租約仍有效時，相同參數回傳原租約，不同參數回傳 `idempotency_key_conflict`。未核發的申請不記錄。
- pacer 內部的 client 自動重試申請時，必須帶有 `idempotency_key`；呼叫端未提供時由 client 產生。
- `lease_id` 為 `crypto/rand` 產生的 16 bytes，以十六進位表示。

### 5.3 Daemon 重啟

租約只存在記憶體中，重啟後即失效。仍在執行的任務會繼續由實測上限反映。持有者續租時會收到 `lease_not_found`，應重新申請。

## 6. Daemon 生命週期

### 6.1 狀態目錄

預設為 `os.UserHomeDir()/.pacer`，三個平台一致。環境變數 `PACER_HOME` 可取代**整個目錄**；不同目錄各有獨立的 Daemon 且互不協調，因此只應用於測試隔離。

| 檔案 | 用途 |
|---|---|
| `config.json` | 使用者設定，選填 |
| `daemon.json` | `pid`、`port`、`token`、`version`、`api_version` |
| `daemon.lock` | Daemon 存活期間持有的作業系統檔案鎖 |
| `pacer.log` | 生命週期與錯誤日誌，每次啟動時清空；不得記錄 Token |
| `history.jsonl` | 使用紀錄，跨重啟保留（見第 6.5 節） |
| `hook.jsonl` | `pacer hook` 的判斷紀錄，由 hook 行程直接寫入（見第 9.3 節） |

Unix 目錄權限為 `0700`、檔案為 `0600`。Go 在 Windows 的 `Chmod` 只影響唯讀屬性，因此 Windows 依賴使用者家目錄繼承的 ACL；`PACER_HOME` 位於使用者家目錄外時，`doctor` 必須提出警告。

### 6.2 啟動流程

1. Client 先以**共享鎖**測試 `daemon.lock`；只有 Daemon 的獨占鎖會使測試失敗，client 之間不會互相誤判。鎖確實被持有時才讀取 `daemon.json` 並送出請求，否則視為殘留檔案；這可避免把 Token 送給接手舊埠號的其他程式。接著以 500 ms 逾時呼叫 `GET /v1/health`，並檢查回應的 `service` 與 `api_version`；只收到 HTTP 200 不足以認定對方是 pacer。
2. 失敗時先驗證設定檔；無效則顯示欄位錯誤並以 Exit Code 2 結束。
3. 設定有效時啟動 `pacer daemon`，每 50 ms 重試，最多等待 5 秒。
4. Daemon 取得檔案鎖，並立即刪除殘留的 `daemon.json`；取得失敗代表已有其他 Daemon，直接正常結束，且不得修改 `daemon.json`。Unix 使用 `Flock`，Windows 使用 `LockFileEx`。
5. Daemon 監聽 `127.0.0.1:0`、產生新的 32 bytes Token、完成暖機，再以「暫存檔加 rename」寫入 `daemon.json`。
6. Client 收到 401 時重新讀取一次 `daemon.json`，再重試一次。

不得以 PID 是否存在判斷 Daemon 存活，因為 PID 可能被重用。

### 6.3 背景行程

`pacer daemon` 本身一律在前景執行，由啟動它的 client 負責脫離終端機。
- 工作目錄設為狀態目錄，避免占用專案資料夾。
- Unix 使用 `Setsid`。
- Windows 使用 `DETACHED_PROCESS`、`CREATE_NEW_PROCESS_GROUP` 與 `CREATE_BREAKAWAY_FROM_JOB`；若 Job Object 禁止脫離，去除最後一個旗標後重試。後者可能隨父行程一起結束，下次呼叫時會重新啟動。
- Daemon 已在執行時，client 只需要讀取狀態目錄，因此唯讀沙箱內仍可使用。
- Agent 沙箱可能禁止背景行程或 localhost 連線。此時回傳 Exit Code 4，並提示使用者在沙箱外先執行任一 pacer 命令；`doctor` 負責檢查此情況。

### 6.4 結束與版本

- 沒有有效租約，且超過 `idle_shutdown_seconds`（預設 1800）沒有請求時自動結束；設為 `0` 則常駐。
- 每秒檢查 `config.json` 與執行檔的大小及修改時間；有變更時，在沒有有效租約後自動結束，下次呼叫即以新的設定與版本啟動。等待期間 `/v1/health` 的 `restart_pending` 為 `true`，`doctor` 會警告。
- `pacer stop` 遇到有效租約時拒絕，除非指定 `--force`。
- `api_version` 為整數，不相容變更時加一。`/v1/health` 與 `/v1/shutdown` 必須跨版本相容。
- Client 較新且沒有有效租約時，停止舊 Daemon 並重新啟動；仍有租約，或 Client 較舊時，回傳 Exit Code 4 並說明版本差異。

### 6.5 使用紀錄

Daemon 將每個事件以一行 JSON 附加到 `history.jsonl`，檔案權限 `0600`。由 Daemon 而非 CLI 寫入，因為沙箱內的 CLI 可能無法寫入狀態目錄。

| `event` | 時機 | 主要欄位 |
|---|---|---|
| `granted` | 核發當下，每個租約一筆 | `requested_count`、`granted_count`、`waited_seconds`；名額減少時有 `limiting_factor` |
| `ended` | 租約結束 | `held_seconds`；`end` 為 `released`、`expired` 或 `daemon_stopped` |
| `gave_up` | 被拒後 60 秒內沒有再申請 | `waited_seconds`、`limiting_factor` |

- 每筆都有 `time`（UTC）、`task_type`、`owner` 與 `avail_ram_mb`；`ended` 的 `avail_ram_mb` 為租約期間的最低值。`gave_up` 的 `time` 是最後一次被拒的時間。
- 不記錄命令內容與 `lease_id`。
- 相同 `owner` 與 `task_type` 的連續被拒合併為一次等待，因此每秒重試不會重複計數。
- 核發時立即寫入，Daemon 被強制終止時仍保有使用次數，只會缺少 `ended`。
- 寫入失敗只記錄警告，不得影響核發。
- 重送相同 `idempotency_key`、查詢額度，以及不申請租約的巢狀 `pacer run` 都不計入。
- 檔案不會自動縮減，每次使用約 0.5 KB；使用者可隨時刪除。

`pacer stats` 直接讀取檔案，不需要 Daemon。`total_uses`、`first_used` 與 `last_used` 涵蓋全部紀錄，其餘欄位只涵蓋最近 `--days` 個本地日曆日（含今天，預設 30）。無法解析的行略過並計入 `unreadable_lines`。

### 6.6 受管命令量測（開發版）

`pacer run` 取得實際名額、替換 `__SLOTS__` 後才檢查參數。已知工具的 worker 數超過名額，或工具可能自行平行執行且無法從參數確認上限時，向 stderr 提出警告。套件腳本只提示檢查底層工具。檢查不改寫參數、不阻擋執行。

Daemon 將受管命令的事件附加至 `runs.jsonl`（0600）。每筆包含 UTC `time`、隨機 `run_id`、`task_type`、已知的 `tool` 類別（其餘為 `other`）及 `granted_count`。不儲存命令列、路徑、PID 或租約 ID。

- `started` 在子行程啟動成功後送出。`stats --json` 的 `runs_started` 只計入區間內這類事件。續租、重新申請或沿用外層租約不增加次數。
- `stats --json` 的 `usage` 依 `task_type` 與 `tool` 彙整區間內完成的執行：`runs`、`median_ram_mb` 與 `max_ram_mb`（各次峰值除以名額），以及 `cpu_cores`（總 CPU 秒數除以「名額 × 執行時間」的總和）。缺少開始事件或記憶體樣本的執行不計入。
- `finished` 在命令結束時送出。`usage` 包含 `samples`、`peak_rss_mb`（MiB，沒有樣本時為 null）和 `cpu_seconds`（使用者與核心時間合計）。每 250 毫秒取樣一次，先加總當下行程樹 RSS，再取峰值。CPU 依 PID 和建立時間辨識行程，累加各行程的最高讀值。Windows 以結束時的 CPU 時間取代根行程讀值，Unix 取等待回傳值與取樣總和的較大者以避免重算。
- 短命行程、共用記憶體、外部服務與讀取失敗均會影響估計。命令異常中斷可能缺少結束事件。紀錄失敗只警告，不重送，不改變 Exit Code。量測不參與核發。

在儲存庫根目錄設定環境變數 `PACER_COMPARE=1`，執行 `go test -count=1 -run '^TestCompareBuilds$' -v ./tests`，可比較兩份同時完整重編的總耗時和合計記憶體峰值。測試用獨立狀態目錄，兩組皆限制每份建置最多 2 個 worker，啟用組另受預設策略調度。依停用、啟用、啟用、停用順序測量，不含 Daemon 暖機及獨立 Daemon 的記憶體。

#### 首次建置對照結果

2026-12-28，Windows amd64，24 個邏輯核心，約 16 GiB RAM，Go 1.26.0。每輪同時執行兩次 `go build -a`，每個建置的 `GOMAXPROCS=2`，每 250 毫秒從外部量測兩棵行程樹。

| 輪次 | 調度 | 兩份建置的 `-p` | 整批耗時（秒） | 合計 RSS 取樣峰值（MiB） |
|---|---|---|---:|---:|
| 1 | 停用 | 2、2 | 13.39 | 634.3 |
| 2 | 啟用 | 1、1 | 24.44 | 513.1 |
| 3 | 啟用 | 2、1 | 26.40 | 477.2 |
| 4 | 停用 | 2、2 | 16.02 | 580.6 |

本次啟用組的平均峰值低約 18%，平均耗時長約 73%。每組只有兩輪，背景負載未固定，也沒有量測操作延遲或系統整體記憶體壓力。這組資料只用來描述該次建置的取捨，不能據此調整預設成本。

## 7. HTTP API

僅供 pacer 自己的 client 使用。所有端點都要求 `Authorization: Bearer <token>`，並以固定時間比較 Token。`Host` 必須是 `127.0.0.1:<port>`；帶有 `Origin` 的請求一律拒絕。請求本文上限為 64 KB。

| 方法與路徑 | 用途 |
|---|---|
| `GET /v1/health` | `service`（固定為 `pacer`）、`version`、`api_version`、`pid`、`uptime_seconds`、`restart_pending` |
| `GET /v1/status` | 指標、硬煞車狀態與租約摘要 |
| `GET /v1/budget?task_type=cpu_heavy` | 查詢額度 |
| `GET /v1/leases` | 列出租約 |
| `POST /v1/leases` | 申請租約 |
| `POST /v1/runs` | 附加一筆受管命令事件（第 6.6 節） |
| `POST /v1/leases/{id}/renew` | 續租 |
| `DELETE /v1/leases/{id}` | 釋放 |
| `POST /v1/shutdown` | 停止 Daemon，本文為 `{"force": false}` |

### 7.1 額度回應

以下為第 4.6 節案例 A：

```json
{
  "task_type": "cpu_heavy",
  "recommended_concurrency": 3,
  "max_safe_concurrency": 5,
  "throttle": false,
  "limiting_factor": "cpu",
  "retry_after_ms": 0,
  "active_leases_count": 1,
  "reason": "cpu: 5.0 of 10.0 cores free; ram: 8192 MB free (after reserves and 1 active lease)"
}
```

`reason` 供人閱讀，程式不得解析其內容。

### 7.2 申請租約

```json
{
  "task_type": "cpu_heavy",
  "requested_count": 4,
  "owner": "my-agent",
  "ttl_seconds": 60,
  "allow_partial": true,
  "idempotency_key": "optional-unique-key"
}
```

| 欄位 | 必填 | 限制 |
|---|---|---|
| `task_type` | 是 | 內建或設定檔中的類型 |
| `requested_count` | 是 | 1–256 |
| `owner` | 是 | 1–128 字元 |
| `ttl_seconds` | 否 | 10 至 `max_lease_ttl_seconds`，預設取自設定檔 |
| `allow_partial` | 否 | 預設 `true` |
| `idempotency_key` | 否 | 1–128 字元 |

核發成功：

```json
{
  "lease_id": "4f0c2a9be1d84c7795a3d6207be81f42",
  "task_type": "cpu_heavy",
  "owner": "my-agent",
  "requested_count": 4,
  "granted_count": 4,
  "partial": false,
  "ttl_seconds": 60,
  "expires_at": "2026-01-01T12:01:00Z",
  "throttle": false,
  "limiting_factor": "cpu",
  "retry_after_ms": 0,
  "reason": "granted 4 of 4 requested"
}
```

額度不足是正常結果，回傳 HTTP 200，並設定 `lease_id: null`、`expires_at: null`、`granted_count: 0`、`partial: false`、`throttle: true`。只核發部分名額時，`partial` 為 `true`。

### 7.3 其他回應

續租的請求本文為選填的 `{"ttl_seconds": 120}`。

| 操作 | 回應欄位 |
|---|---|
| 續租 | `lease_id`、`granted_count`、`ttl_seconds`、`expires_at` |
| 釋放 | `lease_id`、`released` |
| 列出租約 | `{"leases": [...]}`；每筆含 `lease_id`、`owner`、`task_type`、`granted_count`、`age_seconds`、`remaining_ttl_seconds` |
| 狀態 | `version`、`uptime_seconds`、`logical_cores`、`cpu_current_pct`、`cpu_ema_pct`、`total_ram_mb`、`avail_ram_current_mb`、`avail_ram_ema_mb`、`effective_reserve_ram_mb`、`disk_free_mb`、`sample_age_ms`、`cpu_brake_active`、`active_leases_count` |

### 7.4 錯誤

```json
{"error": {"code": "invalid_argument", "message": "requested_count must be between 1 and 256"}}
```

| HTTP | `code` |
|---:|---|
| 400 | `invalid_argument` |
| 401 | `unauthorized` |
| 403 | `forbidden` |
| 404 | `lease_not_found` |
| 409 | `idempotency_key_conflict`、`active_leases` |
| 422 | `profile_exceeds_capacity` |
| 500 | `internal` |

## 8. MCP

`pacer mcp` 提供四個 Tool，欄位與 HTTP API 相同：

| Tool | 輸入 |
|---|---|
| `get_concurrency_budget` | `task_type` |
| `acquire_lease` | 第 7.2 節的欄位 |
| `renew_lease` | `lease_id`、選填的 `ttl_seconds` |
| `release_lease` | `lease_id` |

- 額度不足不是 Tool 錯誤；第 7.4 節的錯誤與 Daemon 無法連線才設定 `isError: true`。
- stdout 只能輸出 MCP 訊息，日誌一律寫入 stderr。
- `task_type` 在兩個 Tool 中都是必填。`pacer mcp` 啟動時讀取設定檔，將可用類型列為 enum，並把各類型的 `description` 寫入欄位說明。
- 不提供原始指標與租約列表 Tool：前者會讓 LLM 再次自行判斷並發數，後者會暴露其他 Agent 的 `lease_id`。兩者由 `pacer status` 與 `pacer lease list` 提供。
- `acquire_lease` 的說明必須提醒：可用 shell 執行的命令優先使用 `pacer run`；無法定期續租時，須設定足夠的 `ttl_seconds`。

## 9. CLI

```text
pacer budget --task <type> [--json]
pacer lease acquire --task <type> --count <n> --owner <name>
                    [--ttl <seconds>] [--strict] [--idempotency-key <key>] [--json]
pacer lease renew   --id <id> [--ttl <seconds>] [--json]
pacer lease release --id <id> [--json]
pacer lease list    [--json]
pacer run --task <type> [--count <n>] [--allow-partial] [--owner <name>]
          [--wait <duration>] -- <command> [args...]
          # 參數中的 __SLOTS__ 會換成實際核發的名額
pacer status  [--json]
pacer stats   [--days <n>] [--json]
pacer doctor  [--json]
pacer stop    [--force] [--json]
pacer hook [--agent <name>]   # 供 Agent 的 PreToolUse hook 呼叫
pacer mcp
pacer daemon          # 內部使用，一般不需手動執行
pacer version
```

使用 `--json` 時，stdout 只輸出一個 JSON 物件，錯誤也採第 7.4 節格式。`--strict` 等同 `allow_partial: false`。

### 9.1 Exit Code

| 代碼 | 意義 |
|---:|---|
| 0 | 成功 |
| 1 | 內部錯誤 |
| 2 | 參數或設定檔錯誤 |
| 3 | 額度不足（`throttle: true`）；部分核發屬於成功 |
| 4 | Daemon 無法使用、版本不相容，或因有效租約而拒絕停止 |
| 5 | 租約不存在或已到期 |
| 6 | 需求超過機器容量，重試無效 |

Go 的 `flag.ExitOnError` 與 panic 都使用代碼 2，因此代碼 2 **不得**用來表示額度不足，否則參數錯誤會被腳本當成限流而不斷重試。

`doctor` 顯示設定檔套用預設值後的內容，並檢查設定檔、權限、連線與容器環境；執行中的 Daemon 尚未套用變更，或版本與 CLI 不同時提出警告。有任何檢查失敗時回傳 1；只有警告時回傳 0。

### 9.2 `pacer run`

- 預設 `--count 1`、`--wait 60s`、`--owner run-<pid>`。
- 預設要求**完整核發** `--count`，因為命令的並發數通常已寫死，例如 `make -j4`。指定 `--allow-partial` 時，命令須自行讀取 `PACER_GRANTED_COUNT`。
- 命令參數中的 `__SLOTS__` 一律換成核發的名額數。使用它就代表命令能適應較少名額，因此 `--allow-partial` 預設改為開啟，可用 `--allow-partial=false` 關閉。不採用 `{slots}` 之類的寫法，因為 PowerShell 會將大括號視為程式區塊。
- 額度不足時依 `retry_after_ms` 重試，但間隔最長 1 秒，直到 `--wait` 逾時。5 秒的建議值是給 Agent 的；本機查詢成本很低，不應讓釋放的名額閒置。
- 直接執行命令，不經過 shell；繼承 stdin、stdout 與 stderr，pacer 訊息只寫入 stderr。
- 每 `TTL / 3` 續租一次。收到 `lease_not_found` 時重新申請；申請失敗則警告並於下一週期重試，**不終止命令**。
- 命令結束、收到中斷訊號或啟動失敗時釋放租約。Unix 將 SIGTERM 轉送給子行程；SIGINT 只在 pacer 不屬於終端機前景行程群組時轉送，因為終端機的 Ctrl+C 已直接送達子行程，重複送出會讓許多工具跳過清理；Windows 由主控台傳遞 Ctrl+C，pacer 等待子行程結束。
- 為子行程設定 `PACER_LEASE_ID`、`PACER_GRANTED_COUNT` 與 `PACER_TASK_TYPE`。
- 巢狀執行時，若已有 `PACER_LEASE_ID` 且 `PACER_TASK_TYPE` 不是 `agent_spawn`，直接執行命令而不重複申請，避免互相等待。`--count` 超過外層的 `PACER_GRANTED_COUNT` 時提出警告，`__SLOTS__` 以外層名額為上限；寫死的並發數無法限制。

命令開始後回傳命令的 Exit Code。開始前失敗則使用：

| 代碼 | 意義 |
|---:|---|
| 124 | 等待額度逾時；要求全數名額時，訊息會提示改用 `__SLOTS__` |
| 125 | pacer 本身失敗，包括參數錯誤、Daemon 無法使用與超過容量 |
| 126 | 找到命令但無法執行 |
| 127 | 找不到命令 |

### 9.3 `pacer hook`

從 stdin 讀取 Agent 的 `PreToolUse` 事件，檢查 `tool_input.command`。

- **判斷**：將命令列拆成個別命令，移除 `timeout`、`npx`、`pnpm exec`、環境變數等外層後，再比對程式名稱與子命令。引號、註解與 heredoc 內的文字不算。`bash -c` 的內容，以及交給腳本執行的命令（例如 `bash slot.sh pnpm test`）也會檢查。容器與 WSL 內的重型命令以 `docker run`、`docker exec` 或 `wsl` 為規則名稱，因為 pacer 必須包在外層。不讀取腳本檔案的內容，也不解析 shell 函式與 `powershell -Command`。
- **擋下**：輸出 `permissionDecision: "deny"` 與正確寫法。不自動改寫命令，因為改寫須同時回傳 `allow`，會略過 Agent 的權限確認。
- **放行**：不輸出任何內容，因此不影響原有的權限確認。
- **Antigravity**：命令取自 `toolCall.args.CommandLine`；拒絕時輸出 `{"decision":"deny","reason":"..."}`，放行時輸出 `{}`，因為它會把空輸出視為錯誤。
- **舊版相容**：重新編號前的早期建置沒有這個子命令，會以 Exit Code 2 結束而擋下所有命令，因此設定 hook 前必須先更新執行檔。
- **失敗時放行**：輸入無法解析，或 8 秒內連不上 Daemon 時放行。**不得**以 Exit Code 2 結束，Agent 會將它視為拒絕；參數錯誤回傳 1。
- 只有要擋下時才連線 Daemon，並在需要時啟動它，讓沙箱內的 `pacer run` 隨後能連上。
- 命令含 `PACER_SKIP=<原因>` 時放行並記錄；`wrong-match` 代表誤判。

每個符合規則的命令在 `hook.jsonl` 附加一行：

| 欄位 | 內容 |
|---|---|
| `outcome` | `paced`（嘗試使用 pacer，尚未確認權限）、`blocked`、`skipped` 或 `unavailable`（pacer 無法使用而放行） |
| `rule` | 符合的規則，例如 `go test`；`pacer run` 執行其他命令時為 `other` |
| `reason` | `PACER_SKIP` 的值 |
| `agent`、`project` | `--agent` 的值；專案目錄名稱，取自 `CLAUDE_PROJECT_DIR`，沒有時取 `cwd` |
| `session_id`、`tool_use_id` | 用來在 Agent 自己的對話紀錄中找回命令 |

不記錄命令內容。嘗試使用率為 `paced / (paced + skipped − wrong_match + unavailable)`，排除 `blocked`。此比例無法確認命令是否啟動或遵守名額。

### 9.4 Plugin

`plugins/pacer/` 是同一個資料夾，各 Agent 讀取自己的 manifest 與 hook 設定，共用 `skills/pacer/SKILL.md`：

| Agent | Manifest | Hook 設定 |
|---|---|---|
| Claude Code | `.claude-plugin/plugin.json` | `hooks/hooks.json` |
| Codex | `.codex-plugin/plugin.json` | `hooks/codex.json` |
| Antigravity | `.antigravity-plugin/plugin.json` | `hooks.json` |
| Kimi Code | `.kimi-plugin/plugin.json` | 寫在 manifest 內 |

- Hook 設定**不得共用**：Claude Code 以 `command` 加 `args` 直接執行，其他 Agent 只讀 `command` 字串。Codex 若讀到前者會執行沒有參數的 `pacer`，以代碼 2 結束而擋下所有命令。
- plugin 不含執行檔，`pacer` 必須在 `PATH` 中。
- 四份 manifest 的 `version` 必須相同，且等於發行標籤；前者由測試檢查，後者由發行流程檢查。

## 10. 設定檔

檔案位於 `~/.pacer/config.json`。以下為完整預設值；所有欄位都是選填：

```json
{
  "ema_window_seconds": 10,
  "idle_shutdown_seconds": 1800,
  "default_lease_ttl_seconds": 60,
  "max_lease_ttl_seconds": 3600,
  "lease_ramp_seconds": 15,
  "disk_paths": [],
  "reserve": {
    "cpu_pct": 20.0,
    "ram_mb": 1024,
    "disk_free_mb": 4096
  },
  "burst_guard": {
    "cpu_stop_pct": 95.0,
    "cpu_stop_ticks": 5,
    "cpu_resume_pct": 85.0,
    "cpu_resume_ticks": 3
  },
  "profiles": {
    "cpu_heavy": {
      "cpu_cores": 1.0,
      "ram_mb": 512,
      "max_concurrency": 0,
      "description": "編譯、打包、密集運算或大型靜態分析"
    },
    "mem_heavy": {
      "cpu_cores": 1.0,
      "ram_mb": 3072,
      "max_concurrency": 4,
      "description": "大型瀏覽器自動化、JVM/Node 記憶體密集測試"
    },
    "io_heavy": {
      "cpu_cores": 1.5,
      "ram_mb": 1024,
      "max_concurrency": 6,
      "description": "套件安裝、檔案掃描、大量 Git/磁碟讀寫"
    },
    "agent_spawn": {
      "cpu_cores": 0.5,
      "ram_mb": 256,
      "max_concurrency": 6,
      "description": "開啟 AI 子代理（Sub-agent）"
    }
  }
}
```

- 檔案不存在時使用全部預設值；只寫部分欄位時，其餘欄位使用預設值。
- 檔案存在但格式錯誤、數值無效、含有 `null` 或未知欄位時必須報錯，不得改用預設值。
- `disk_paths` 為空時，監控使用者家目錄所在磁碟。專案位於其他磁碟時應自行加入。
- `profiles` 依名稱合併：同名 Profile 逐欄覆寫，並可新增自訂類型；自訂類型必須提供 `cpu_cores` 與 `ram_mb`。
- 驗證規則：
  - `cpu_cores` 與 `ram_mb` 成本必須大於 0；`max_concurrency` 不得為負。
  - `reserve.cpu_pct` 須介於 0（含）與 100（不含）；其他保留量不得為負。
  - `0 < cpu_resume_pct < cpu_stop_pct ≤ 100`；次數必須大於 0。
  - `10 ≤ default_lease_ttl_seconds ≤ max_lease_ttl_seconds ≤ 86400`。
  - `ema_window_seconds` 與 `lease_ramp_seconds` 必須大於 0；`idle_shutdown_seconds` 不得為負。
- Daemon 只在啟動時讀取設定；修改後會在沒有有效租約時自動重新啟動（見第 6.4 節）。`pacer mcp` 的類型清單則要重新啟動客戶端才會更新。

採樣間隔與監聽埠刻意不開放設定：前者會連帶改變 EMA 與硬煞車的實際秒數，後者一律由作業系統分配並記錄於 `daemon.json`。

## 11. 測試

| 範圍 | 必要測試 |
|---|---|
| Config | 檔案不存在、部分欄位、未知欄位、無效數值、Profile 合併 |
| Estimator | 第 4.6 節七個案例、各種限制因素與優先順序、小型機器的 `capacity` |
| Sampler | EMA、暖機、單次突波、煞車啟動與解除、採樣中斷與重新暖機 |
| Lease | 續租、到期、重複釋放、冪等鍵、`allow_partial`、並行申請不超過上限、租約超過 ramp 且閒置時仍不超賣 |
| Daemon | 同時冷啟動、殘留的 `daemon.json`、401 重試、版本不相容、`Host` 與 `Origin` 檢查 |
| CLI | 每個 Exit Code、所有 `--json` 輸出可由 `encoding/json` 解析為單一物件 |
| `pacer run` | Exit Code、續租、Daemon 重啟、等待逾時、巢狀執行 |
| `pacer hook` | 命令比對（複合命令、heredoc、外層包裝、誤判案例）、擋下與放行、任何失敗都放行且不回傳 2、不記錄命令內容、統計 |
| Plugin | 四份 manifest 的名稱與版本一致；實際執行各 Agent 設定中的命令並確認會拒絕 |
| MCP | 四個 Tool 的 schema、額度不足與錯誤回應、stdout 只含 JSON-RPC |

整合測試在測試行程內以 `FakeProvider` 啟動 Daemon，將 `PACER_HOME` 指向暫存目錄，再執行真正的 CLI 與 MCP 行程連線。正式執行檔不提供切換假採集器的選項。

CI 在 Windows、macOS 與 Linux 執行 `go test ./...`；發行流程會先執行同一套 CI，全部通過才發行；至少在 Linux 執行 `go test -race ./...`。Windows 與 Linux 的 race detector 需要 CGO 與 C 編譯器，因此該工作不設定 `CGO_ENABLED=0`。開發機沒有 C 編譯器時，以 CI 的 `-race` 結果為準，不得直接略過。

## 12. 實作順序

| 里程碑 | 交付項目 | 完成條件 |
|---|---|---|
| M1 核心 | `config`、`provider`、`broker` | Config、Estimator、Sampler、Lease 測試；A4、A5、A12 |
| M2 Daemon | HTTP API、檔案鎖、背景啟動、安全檢查 | Daemon 測試；以測試 client 模擬 20 個同時冷啟動；A11 |
| M3 CLI | 查詢、租約、診斷、`pacer run` | CLI 與 `pacer run` 測試；A3、A6、A7、A8 |
| M4 MCP 與範本 | 四個 Tool、`docs/agents/` | MCP 測試；A2、A9 |
| M5 發行 | 六平台建置、CI、Profile 校準、實機量測 | A1、A10 |

每個里程碑的測試（含 `-race`）通過後，才進入下一個。M1 至 M4 已完成；M5 尚缺 Linux 的實機量測，以及 `mem_heavy` 的校準。驗收進度見 [PRD.md](./PRD.md#驗收進度)。
