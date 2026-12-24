# pacer 實作規格

本文件是架構、演算法與介面的契約。產品範圍與驗收標準見 [PRD.md](./PRD.md)。

> **給實作 Agent**：整合第三方套件前，先用 `go doc` 確認已安裝版本的 API，不要憑記憶猜測方法名稱。改變本文件的公式、預設值或 JSON 欄位時，須同步更新範例與測試。

## 1. 技術棧

| 項目 | 選擇 |
|---|---|
| Go | 1.26 以上；發行版使用 `CGO_ENABLED=0` |
| 系統指標 | `github.com/shirou/gopsutil/v4` |
| MCP | 官方 `github.com/modelcontextprotocol/go-sdk`，只能由 `internal/mcpserver` 匯入 |
| 系統呼叫 | `golang.org/x/sys`，用於檔案鎖與背景行程 |
| CLI、HTTP、JSON、日誌 | 標準庫 `flag`、`net/http`、`encoding/json`、`log/slog` |

Go 版本下限來自相依套件：2026-12-24 查得 gopsutil v4.26.11 要求 Go 1.26.0，go-sdk v1.9.1 要求 Go 1.25.0。版本由 `go.mod` 與 `go.sum` 鎖定。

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
│   │   └── lease.go             # 租約表
│   ├── cli/
│   │   ├── commands.go          # 子命令與輸出
│   │   └── run.go               # pacer run
│   ├── config/config.go         # 設定、預設值、驗證與路徑
│   ├── daemon/
│   │   ├── server.go
│   │   ├── client.go            # 連線與自動啟動
│   │   ├── state.go             # daemon.json
│   │   ├── lock_unix.go
│   │   ├── lock_windows.go
│   │   ├── spawn_unix.go
│   │   └── spawn_windows.go
│   ├── mcpserver/server.go      # MCP Tool 與 schema
│   ├── protocol/types.go        # 共用 JSON 型別
│   └── provider/
│       ├── provider.go          # MetricsProvider 與 Snapshot
│       ├── gopsutil.go
│       └── fake.go              # 測試用
├── docs/agents/
│   ├── AGENTS.md
│   ├── SKILL.md
│   └── mcp-configs.md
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
    LogicalCPUs    int
    CPUPercent     float64 // 全機 0–100
    MemTotalMB     float64
    MemAvailableMB float64
    DiskFreeMB     float64 // disk_paths 中最小的剩餘空間
}

type MetricsProvider interface {
    Snapshot(context.Context) (Snapshot, error)
}
```

1 MB 在本文件中指 1,048,576 bytes。

**所有平台都不使用 load average。** gopsutil 在 Windows 的前幾個取樣週期可能回傳 0，效能計數器建立失敗時甚至會回傳 0 且沒有錯誤，會被誤認為系統閒置。

### 3.2 EMA

- 正常採樣間隔為 1 秒，`α = 2 / (10 + 1) ≈ 0.1818`。
- `ema = α × current + (1 − α) × previous`，套用於 CPU 使用率與可用記憶體。
- 額度計算使用的可用記憶體為 `min(EMA, 瞬間值)`。

**暖機**：Daemon 先以 200 ms 間隔取得 5 個有效樣本，以算術平均作為 EMA 初值，完成後才對外服務。第一次 CPU 讀值若只是建立差分基準，須捨棄。

**採樣中斷**：
- 單次失敗時保留上一份快照並記錄錯誤。
- 最後一次成功採樣超過 5 秒時，停止核發，`limiting_factor` 為 `metrics_unavailable`。
- 兩次成功採樣相隔超過 5 秒（例如系統休眠）時，重新暖機；完成前同樣停止核發。

### 3.3 CPU 硬煞車

- 瞬間 CPU **連續 5 次 ≥ 95%** 時啟動。
- 瞬間 CPU **連續 3 次 < 85%** 時解除。
- 啟動期間所有任務類型的 `max_safe_concurrency` 為 0；既有租約仍可續租與釋放。

## 4. 額度計算

### 4.1 預設 Task Profile

| 類型 | CPU／名額 | 記憶體／名額 | 名額上限 | 用途 |
|---|---:|---:|---:|---|
| `cpu_heavy` | 1.0 核 | 768 MB | 無 | 編譯、單元測試 |
| `mem_heavy` | 0.5 核 | 3072 MB | 無 | 大型建置、瀏覽器測試 |
| `io_heavy` | 0.25 核 | 256 MB | 4 | 大量檔案讀寫、套件安裝 |
| `agent_spawn` | 0.5 核 | 768 MB | 8 | 啟動子代理本身 |

> 這些是**尚未校準的起始值**。MVP 發布前須以真實專案量測，使用者也可在設定檔覆寫。

`agent_spawn` 只涵蓋子代理本身；子代理執行編譯或測試時須另外申請租約。

### 4.2 系統保留量

- CPU：`cpu_reserve = max(1 核, 邏輯核心數 × 15%)`
- 記憶體：`mem_reserve = max(2048 MB, 總記憶體 × 10%)`
- 磁碟：任一監控路徑的剩餘空間低於 2048 MB 時，停止核發 `io_heavy`

### 4.3 公式

對每個有效租約 `i`：

```text
cost_i    = 名額數 × 該類型的單位成本
ramp_i    = clamp(租約年齡秒數 / 15, 0, 1)
pending_i = cost_i × (1 − ramp_i)
```

租約年齡從**首次核發**起算，續租不重置。

CPU 與記憶體各自計算兩個上限，再取較小值：

```text
cpu_ledger   = cpu_total − cpu_reserve − Σ cpu_cost
cpu_measured = cpu_total − cpu_reserve − cpu_total × cpu_ema% − Σ cpu_pending
cpu_free     = max(0, min(cpu_ledger, cpu_measured))

mem_ledger   = mem_total − mem_reserve − Σ mem_cost
mem_measured = min(mem_available_ema, mem_available_now) − mem_reserve − Σ mem_pending
mem_free     = max(0, min(mem_ledger, mem_measured))
```

- **帳本上限**保證所有租約的估算總成本不超過機器容量。
- **實測上限**反映其他程式的用量。新任務的用量需要時間才會出現在指標中，因此 15 秒內逐步取消預扣，避免重複扣除。

名額計算：

```text
cpu_slots = floor(cpu_free / profile.cpu + 1e-9)
mem_slots = floor(mem_free / profile.mem + 1e-9)
cap_slots = max(0, profile.max_slots − 該類型已核發名額)   # 無上限時略過

max_safe    = min(cpu_slots, mem_slots, cap_slots)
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
5. `memory`
6. `cpu`
7. `profile_cap`

### 4.5 重試時間

- `throttle` 為 `false`，或限制因素為 `capacity` 時，`retry_after_ms = 0`。
- 其他情況為 `clamp(最早到期租約的剩餘毫秒數, 1000, 5000)`；沒有租約時為 5000。

申請因 `max_safe < min_count` 而未核發時也套用此規則：即使查詢額度不為 0，仍回傳 `throttle: true` 與非零的重試時間。

### 4.6 計算範例（必須成為測試案例）

| 輸入 | 案例 A：任務已穩定 | 案例 B：剛核發 | 案例 C：記憶體不足 | 案例 D：租約閒置 |
|---|---:|---:|---:|---:|
| 邏輯核心 | 12 | 12 | 8 | 8 |
| 總記憶體 MB | 32768 | 32768 | 16384 | 16384 |
| CPU EMA | 30% | 10% | 20% | 5% |
| 可用記憶體 MB | 10240 | 20000 | 5000 | 12000 |
| 現有租約 | `cpu_heavy` × 2 | `cpu_heavy` × 2 | 無 | `cpu_heavy` × 6 |
| 租約年齡 | 60 秒 | 3 秒 | — | 60 秒 |
| 查詢類型 | `cpu_heavy` | `cpu_heavy` | `mem_heavy` | `cpu_heavy` |
| **CPU 可用（核）** | 6.6 | 7.4 | 5.2 | 0.8 |
| **記憶體可用 MB** | 6963.2 | 15494.4 | 2952 | 9728 |
| **`max_safe`** | 6 | 7 | 0 | 0 |
| **`recommended`** | 4 | 5 | 0 | 0 |
| **`limiting_factor`** | `cpu` | `cpu` | `memory` | `cpu` |

各案例的磁碟空間充足、硬煞車未啟動，瞬間可用記憶體等於 EMA。

### 4.7 已知限制

- 任務若在核發 15 秒後才開始大量使用資源，實測上限可能暫時高估；帳本上限仍然有效。
- 任務的實際用量超過 Profile 時，要等實測值上升後才會反映。
- 在有資源限制的 Linux 容器中，指標可能反映宿主機。MVP 不支援此情境。

## 5. 租約

### 5.1 狀態與原子性

租約只有一個有效狀態：`active`。釋放或到期後即從租約表移除。

申請時必須在**同一把互斥鎖內**完成：清除到期租約 → 檢查 `request_id` → 計算額度 → 寫入租約。不得先查額度、解鎖後再寫入。

到期租約在每次租約或額度操作時清除，另由每秒一次的背景工作清除。

### 5.2 規則

- `granted_count = min(requested_count, max_safe)`；結果小於 `min_count` 時不核發。
- `min_count` 預設為 1，必須介於 1 與 `requested_count` 之間。
- `min_count` 超過該類型在空機狀態下的帳本上限或名額上限時，回傳 `profile_exceeds_capacity`，因為重試不會成功。
- 續租將到期時間設為 `現在 + 原 TTL`，不改變名額。續租不受硬煞車影響。
- 到期或不存在的租約不能續租，回傳 `lease_not_found`。
- 釋放具冪等性：租約不存在時仍成功，並回傳 `released: false`。
- `request_id` 為選填的冪等鍵。對應的租約仍有效時，相同參數回傳原租約，不同參數回傳 `request_id_conflict`。未核發的申請不記錄。
- Client 因連線中斷而重試申請時，必須沿用同一個 `request_id`。
- `lease_id` 為 `crypto/rand` 產生的 16 bytes，以十六進位表示。

### 5.3 Daemon 重啟

租約只存在記憶體中，重啟後即失效。仍在執行的任務會繼續由實測上限反映。持有者續租時會收到 `lease_not_found`，應重新申請。

## 6. Daemon 生命週期

### 6.1 狀態目錄

預設為 `os.UserConfigDir()/pacer`，可用環境變數 `PACER_HOME` 覆寫。

| 檔案 | 用途 |
|---|---|
| `config.json` | 使用者設定，選填 |
| `daemon.json` | `pid`、`port`、`token`、`version`、`api_version` |
| `daemon.lock` | Daemon 存活期間持有的作業系統檔案鎖 |
| `daemon.log` | 生命週期與錯誤日誌，每次啟動時清空；不得記錄 Token |

Unix 目錄權限為 `0700`、檔案為 `0600`。Go 在 Windows 的 `Chmod` 只影響唯讀屬性，因此 Windows 依賴使用者設定目錄繼承的 ACL；`PACER_HOME` 位於使用者設定檔目錄外時，`doctor` 必須提出警告。

### 6.2 啟動流程

1. Client 讀取 `daemon.json`，以 500 ms 逾時呼叫 `GET /v1/health`。
2. 失敗時先驗證設定檔；無效則顯示欄位錯誤並以 Exit Code 2 結束。
3. 設定有效時啟動 `pacer daemon`，每 50 ms 重試，最多等待 5 秒。
4. Daemon 取得檔案鎖；取得失敗代表已有其他 Daemon，直接正常結束。
5. Daemon 監聽 `127.0.0.1:0`、產生新的 32 bytes Token、完成暖機，再以「暫存檔加 rename」寫入 `daemon.json`。
6. Client 收到 401 時重新讀取一次 `daemon.json`，再重試一次。

不得以 PID 是否存在判斷 Daemon 存活，因為 PID 可能被重用。

### 6.3 背景行程

- 工作目錄設為狀態目錄，避免占用專案資料夾。
- Unix 使用 `Setsid`。
- Windows 使用 `DETACHED_PROCESS`、`CREATE_NEW_PROCESS_GROUP` 與 `CREATE_BREAKAWAY_FROM_JOB`；若 Job Object 禁止脫離，去除最後一個旗標後重試。後者可能隨父行程一起結束，下次呼叫時會重新啟動。
- Agent 沙箱可能禁止背景行程或 localhost 連線。此時回傳 Exit Code 4，並提示使用者在沙箱外先執行任一 pacer 命令；`doctor` 負責檢查此情況。

### 6.4 結束與版本

- 沒有有效租約，且連續 30 分鐘沒有請求時自動結束。
- `pacer stop` 遇到有效租約時拒絕，除非指定 `--force`。
- `api_version` 為整數，不相容變更時加一。`/v1/health` 與 `/v1/shutdown` 必須跨版本相容。
- Client 較新且沒有有效租約時，停止舊 Daemon 並重新啟動；仍有租約，或 Client 較舊時，回傳 Exit Code 4 並說明版本差異。

## 7. HTTP API

僅供 pacer 自己的 client 使用。所有端點都要求 `Authorization: Bearer <token>`，並以固定時間比較 Token。`Host` 必須是 `127.0.0.1:<port>`；帶有 `Origin` 的請求一律拒絕。請求本文上限為 64 KB。

| 方法與路徑 | 用途 |
|---|---|
| `GET /v1/health` | 版本與 PID |
| `GET /v1/status` | 指標、硬煞車狀態與租約摘要 |
| `GET /v1/budget?task_type=cpu_heavy` | 查詢額度 |
| `GET /v1/leases` | 列出租約 |
| `POST /v1/leases` | 申請租約 |
| `POST /v1/leases/{id}/renew` | 續租 |
| `DELETE /v1/leases/{id}` | 釋放 |
| `POST /v1/shutdown` | 停止 Daemon，本文為 `{"force": false}` |

### 7.1 額度回應

以下為第 4.6 節案例 A：

```json
{
  "task_type": "cpu_heavy",
  "recommended_concurrency": 4,
  "max_safe_concurrency": 6,
  "throttle": false,
  "limiting_factor": "cpu",
  "retry_after_ms": 0,
  "active_leases_count": 1,
  "reason": "cpu: 6.6 of 12.0 cores free; memory: 6963 MB free (after reserves and 1 active lease)"
}
```

`reason` 供人閱讀，程式不得解析其內容。

### 7.2 申請租約

```json
{
  "task_type": "cpu_heavy",
  "requested_count": 4,
  "min_count": 1,
  "owner": "my-agent",
  "ttl_seconds": 60,
  "request_id": "optional-unique-key"
}
```

| 欄位 | 必填 | 限制 |
|---|---|---|
| `task_type` | 是 | 內建或設定檔中的類型 |
| `requested_count` | 是 | 1–256 |
| `min_count` | 否 | 預設 1 |
| `owner` | 是 | 1–128 字元 |
| `ttl_seconds` | 否 | 10–3600，預設取自設定檔 |
| `request_id` | 否 | 1–128 字元 |

核發成功：

```json
{
  "lease_id": "4f0c2a9be1d84c7795a3d6207be81f42",
  "task_type": "cpu_heavy",
  "owner": "my-agent",
  "requested_count": 4,
  "granted_count": 4,
  "ttl_seconds": 60,
  "expires_at": "2026-01-01T12:01:00Z",
  "throttle": false,
  "limiting_factor": "cpu",
  "retry_after_ms": 0,
  "reason": "granted 4 of 4 requested"
}
```

額度不足是正常結果，回傳 HTTP 200，並設定 `lease_id: null`、`expires_at: null`、`granted_count: 0`、`throttle: true`。

續租回傳 `{"lease_id", "granted_count", "expires_at"}`；釋放回傳 `{"lease_id", "released"}`。

### 7.3 錯誤

```json
{"error": {"code": "invalid_argument", "message": "requested_count must be between 1 and 256"}}
```

| HTTP | `code` |
|---:|---|
| 400 | `invalid_argument` |
| 401 | `unauthorized` |
| 403 | `forbidden` |
| 404 | `lease_not_found` |
| 409 | `request_id_conflict`、`active_leases` |
| 422 | `profile_exceeds_capacity` |
| 500 | `internal` |

## 8. MCP

`pacer mcp` 提供四個 Tool，欄位與 HTTP API 相同：

| Tool | 輸入 |
|---|---|
| `get_concurrency_budget` | `task_type` |
| `acquire_lease` | 第 7.2 節的欄位 |
| `renew_lease` | `lease_id` |
| `release_lease` | `lease_id` |

- 額度不足不是 Tool 錯誤；第 7.3 節的錯誤與 Daemon 無法連線才設定 `isError: true`。
- stdout 只能輸出 MCP 訊息，日誌一律寫入 stderr。
- `acquire_lease` 的說明必須提醒：可用 shell 執行的命令優先使用 `pacer run`；無法定期續租時，須設定足夠的 `ttl_seconds`。

## 9. CLI

```text
pacer budget --task <type> [--json]
pacer lease acquire --task <type> --count <n> --owner <name>
                    [--min <n>] [--ttl <seconds>] [--request-id <id>] [--json]
pacer lease renew   --id <id> [--json]
pacer lease release --id <id> [--json]
pacer lease list    [--json]
pacer run --task <type> [--count <n>] [--min <n>] [--owner <name>]
          [--wait <duration>] -- <command> [args...]
pacer status  [--json]
pacer doctor  [--json]
pacer stop    [--force] [--json]
pacer mcp
pacer daemon          # 內部使用，一般不需手動執行
pacer version
```

使用 `--json` 時，stdout 只輸出一個 JSON 物件，錯誤也採第 7.3 節格式。

### 9.1 Exit Code

| 代碼 | 意義 |
|---:|---|
| 0 | 成功 |
| 1 | 內部錯誤 |
| 2 | 參數或設定檔錯誤 |
| 3 | 額度不足（`throttle: true`） |
| 4 | Daemon 無法使用、版本不相容，或因有效租約而拒絕停止 |
| 5 | 租約不存在或已到期 |
| 6 | 需求超過機器容量，重試無效 |

`doctor` 有任何檢查失敗時回傳 1；只有警告時回傳 0。

### 9.2 `pacer run`

- 預設 `--count 1`、`--wait 60s`、`--owner run-<pid>`。
- `--min` 預設**等於 `--count`**，因為命令的並發數通常已寫死，例如 `make -j4`。
- 額度不足時依 `retry_after_ms` 重試，直到 `--wait` 逾時。
- 直接執行命令，不經過 shell；繼承 stdin、stdout 與 stderr，pacer 訊息只寫入 stderr。
- 每 `TTL / 3` 續租一次。收到 `lease_not_found` 時重新申請；申請失敗則警告並於下一週期重試，**不終止命令**。
- 命令結束、收到中斷訊號或啟動失敗時釋放租約。Unix 將 SIGINT 與 SIGTERM 轉送給子行程；Windows 由主控台傳遞 Ctrl+C，pacer 等待子行程結束。
- 為子行程設定 `PACER_LEASE_ID`、`PACER_GRANTED_COUNT` 與 `PACER_TASK_TYPE`。
- 巢狀執行時，若已有 `PACER_LEASE_ID` 且 `PACER_TASK_TYPE` 不是 `agent_spawn`，直接執行命令而不重複申請，避免互相等待。

命令開始後回傳命令的 Exit Code。開始前失敗則使用：

| 代碼 | 意義 |
|---:|---|
| 124 | 等待額度逾時 |
| 125 | pacer 本身失敗，包括參數錯誤、Daemon 無法使用與超過容量 |
| 126 | 找到命令但無法執行 |
| 127 | 找不到命令 |

## 10. 設定檔

以下為完整預設值；所有欄位都是選填：

```json
{
  "default_ttl_seconds": 60,
  "ramp_seconds": 15,
  "idle_exit_minutes": 30,
  "reserve": {
    "cpu_cores": 1,
    "cpu_ratio": 0.15,
    "mem_mb": 2048,
    "mem_ratio": 0.10
  },
  "cpu_brake": {
    "on_percent": 95,
    "on_samples": 5,
    "off_percent": 85,
    "off_samples": 3
  },
  "disk_paths": [],
  "min_free_disk_mb": 2048,
  "profiles": {
    "cpu_heavy":   {"cpu_cores": 1.0,  "mem_mb": 768,  "max_slots": 0},
    "mem_heavy":   {"cpu_cores": 0.5,  "mem_mb": 3072, "max_slots": 0},
    "io_heavy":    {"cpu_cores": 0.25, "mem_mb": 256,  "max_slots": 4},
    "agent_spawn": {"cpu_cores": 0.5,  "mem_mb": 768,  "max_slots": 8}
  }
}
```

- `max_slots: 0` 代表無上限；`disk_paths` 為空時監控使用者家目錄所在磁碟。
- `profiles` 依名稱合併；同名 Profile 整筆取代，並可新增自訂類型。
- 驗證規則：Profile 成本必須大於 0；`max_slots` 不得為負；比例須介於 0（含）與 1（不含）之間；`off_percent` 必須小於 `on_percent`；TTL 須介於 10–3600；秒數、分鐘數與樣本數必須大於 0；保留量與磁碟門檻不得為負。
- 未知欄位視為錯誤，避免拼字錯誤被忽略。
- Daemon 只在啟動時讀取設定；修改後執行 `pacer stop`，下次呼叫即生效。

## 11. 測試

| 範圍 | 必要測試 |
|---|---|
| Estimator | 第 4.6 節四個案例、各種限制因素、`profile_cap`、小型機器的 `capacity` |
| Sampler | EMA、單次突波、煞車啟動與解除、採樣中斷與重新暖機 |
| Lease | 續租、到期、重複釋放、冪等鍵、`min_count`、並行申請不超過上限 |
| Daemon | 同時冷啟動、殘留的 `daemon.json`、401 重試、版本不相容、`Host` 與 `Origin` 檢查 |
| `pacer run` | Exit Code、續租、Daemon 重啟、等待逾時、巢狀執行 |
| MCP | 四個 Tool 的 schema、額度不足與錯誤回應、stdout 無雜訊 |

整合測試在測試行程內以 `FakeProvider` 啟動 Daemon，將 `PACER_HOME` 指向暫存目錄，再執行真正的 CLI 與 MCP 行程連線。正式執行檔不提供切換假採集器的選項。

CI 在 Windows、macOS 與 Linux 執行 `go test ./...`；至少在 Linux 執行 `go test -race ./...`。Race detector 需要 CGO，因此該工作不設定 `CGO_ENABLED=0`。

## 12. 實作順序

1. **核心**：`config`、`provider`、`broker`；完成 Estimator、Sampler 與 Lease 測試。
2. **Daemon**：HTTP API、檔案鎖、背景啟動與安全檢查；完成 A2、A7、A11。
3. **CLI**：查詢、租約、診斷與 `pacer run`；完成 A3、A6、A8。
4. **MCP 與範本**：四個 Tool 與 `docs/agents/`；完成 A9。
5. **發行**：六平台建置、Profile 校準與實機量測；完成 A1、A10。

A4 與 A5 在第 1 階段完成。每個階段的測試通過後，才進入下一階段。
