# pacer

**繁體中文** · [English](./README.en.md) · [我該下載哪個版本？](#下載執行檔)

> **Local resource pacing for AI coding agents.**  
> 給本機 AI 編程智能體用的跨平台「配速員」：採樣硬體餘量、以確定性演算法計算並發額度，並透過短效租約（Lease）避免多個 Agent 同時搶用資源。

**Windows / macOS / Linux** · **單一執行檔** · **MCP + CLI + Hook** · **常駐記憶體目標低於 30 MB**

> **開發狀態：早期版本。** 內建的任務成本只有 `cpu_heavy` 以 Go 專案、`io_heavy` 以套件安裝校準過，`agent_spawn` 以閒置的 Claude Code 子代理量過，其餘仍是估計值。

---

## 為什麼需要 pacer？

同時執行 Claude Code、Codex、Antigravity，或 GLM / Qwen / DeepSeek 腳本時，讓 LLM 自行根據 CPU / RAM 數值決定並發數，通常會遇到三個問題：

1. **模型判斷不一致**：同一組數據，不同模型開出的 worker 數量可能差一倍以上。
2. **瞬時抖動誤判**：背景行程剛好飆高 1 秒，AI 就誤以為系統滿載。
3. **多 Agent 競態超賣（Oversell）**：三個子代理同時查到「還剩 8 GB 記憶體」，各自啟動任務，最後系統卡死或 OOM。

`pacer` 把「採樣 → 平滑 → 計算額度 → 核發租約」集中在同一個本機 Daemon，讓所有 Agent 使用同一套規則。

## 核心特色

- **單一執行檔**：純 Go（`CGO_ENABLED=0`），支援 amd64 與 arm64，不需安裝 Python、Node.js 或 Docker。
- **平滑採樣與突波保護**：每秒採樣，以 10 秒 EMA 平滑 CPU，並在連續高負載時停止核發。
- **任務畫像**：內建 `cpu_heavy`、`mem_heavy`、`io_heavy` 與 `agent_spawn`，回傳額度及限制原因。
- **原子短效租約**：預設 TTL 60 秒，支援續租、釋放與逾時回收。
- **受管執行**：`pacer run` 自動申請、續租與釋放，適合編譯與測試等長時間命令。
- **強制執行**：plugin 可接上 Claude Code、Codex、Antigravity CLI 與 Kimi Code，擋下忘記使用 pacer 的編譯與測試。
- **共享 Daemon**：MCP 與 CLI 共用狀態，只監聽 `127.0.0.1`，並以隨機 Token 保護。

> `pacer` 是協調工具，不會終止行程，也無法限制沒有申請租約的程式。hook 只能擋下 Agent 直接執行、而且認得出來的命令。

> 目前為 **v0.1.0 試用版**，指令與設定仍可能變動。

**第一次使用？** 請看[使用手冊](./docs/USER_MANUAL.md)，從安裝程式到加上 plugin，一步一步說明。

---

## 安裝

### 下載執行檔

**我該下載哪個版本？** 點選檔名即可下載最新版。一般 Intel 和 AMD 電腦都選 `amd64`（x64）。目前只提供 64 位元版本。

| 作業系統 | 處理器 | 下載檔案 |
|---|---|---|
| Windows | Intel / AMD (x64) | [`pacer-windows-amd64.exe`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-windows-amd64.exe) |
| Windows | ARM64 (Snapdragon) | [`pacer-windows-arm64.exe`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-windows-arm64.exe) |
| macOS | Apple silicon (M1, M2, …) | [`pacer-darwin-arm64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-darwin-arm64) |
| macOS | Intel | [`pacer-darwin-amd64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-darwin-amd64) |
| Linux | Intel / AMD (x86_64) | [`pacer-linux-amd64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-linux-amd64) |
| Linux | ARM64 (aarch64) | [`pacer-linux-arm64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-linux-arm64) |

不確定處理器型號？請看[如何確認電腦架構](./docs/USER_MANUAL.md#如何確認電腦架構)。也可到 [Releases](https://github.com/erictheng93/pacer/releases/latest) 查看所有檔案與校驗碼。

將下載的檔案改名為 `pacer`（Windows 為 `pacer.exe`）並放入 `PATH`。macOS 與 Linux 還需執行 `chmod +x pacer`。

執行檔**沒有 Windows 或 macOS 的發行者簽章**，系統可能會警告。請先確認檔案確實由本倉庫的原始碼建置（需要 [GitHub CLI](https://cli.github.com/)），也可以比對 `SHA256SUMS`。請把下列範例中的檔名換成你下載的檔案名稱。

```bash
gh attestation verify pacer-windows-amd64.exe --repo erictheng93/pacer
```

確認後再允許執行：

- **Windows**：在 SmartScreen 視窗選「其他資訊」→「仍要執行」，或在 PowerShell 執行 `Unblock-File .\pacer.exe`。
- **macOS**：執行 `xattr -d com.apple.quarantine pacer`。

### 自行編譯

需要 Go 1.26.12 以上。Go 1.21 以上若保留預設的 `GOTOOLCHAIN=auto`，會自動下載所需的工具鏈。

```bash
git clone https://github.com/erictheng93/pacer.git
cd pacer
go build ./cmd/pacer
```

這會在目前目錄產生 `pacer`（Windows 為 `pacer.exe`）。請將它放入 `PATH`。

**目前不支援 `go install`。** 版本號曾重新編排，Go 模組 proxy 仍保留舊程式，因此不論指定哪個版本或 `@latest`，都可能裝到舊版。請使用上方的執行檔或從原始碼編譯。

一次建置六個平台的執行檔（需要 `make`）：

```bash
make build-all
```

---

## 快速上手

不需要手動啟動服務，第一次呼叫時會自動在背景啟動 Daemon。

### 1. 執行命令（建議）

```bash
pacer run --task cpu_heavy --count 8 -- make -j__SLOTS__
```

`pacer` 會取得最多 8 個名額，把 `__SLOTS__` 換成實際拿到的數量再執行命令，並定期續租、結束後釋放，回傳命令本身的 Exit Code。一個名額都沒有時，預設最多等待 60 秒，可用 `--wait 10m` 調整。

若命令的並發數寫死（例如 `make -j4`），請讓 `--count` 與它一致；此時要拿滿全部名額才會執行。

### 2. 手動管理租約

適合需要自行控制 worker 的腳本：

```bash
# 查詢建議額度；只供參考，不會保留資源
pacer budget --task cpu_heavy --json

# 申請最多 4 個名額，可能只核發一部分；加上 --strict 則要求全部核發
pacer lease acquire --task cpu_heavy --count 4 --owner my-agent --json

# 到期前續租，完成後釋放
pacer lease renew --id <LEASE_ID> --json
pacer lease release --id <LEASE_ID> --json
```

`pacer budget --json` 回傳範例：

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

額度不足時 Exit Code 為 `3`。完整代碼見 [IMPLEMENTATION.md](./IMPLEMENTATION.md#91-exit-code)。

### 3. MCP 模式

在支援 MCP `stdio` 的客戶端設定中加入 `pacer mcp`。以下為常見的 JSON 格式，實際位置與格式依客戶端而定：

```json
{
  "mcpServers": {
    "pacer": {
      "command": "/absolute/path/to/pacer",
      "args": ["mcp"]
    }
  }
}
```

提供的 Tool：`get_concurrency_budget`、`acquire_lease`、`renew_lease`、`release_lease`。

### 4. 寫入專案規則（`AGENTS.md` / `CLAUDE.md`）

```markdown
## 並發調度規範（pacer）

啟動平行子代理、多工編譯或大量測試前，必須先取得 pacer 租約：

1. 執行命令時，使用 `pacer run --task <type> --count <n> -- <command>`。`<n>` 是想要的並發數，命令中的並發數寫成 `__SLOTS__`，pacer 會換成實際拿到的名額，例如 `pacer run --task cpu_heavy --count 8 -- make -j__SLOTS__`。
2. 啟動子代理時，呼叫 `acquire_lease`，將 `task_type` 設為 `agent_spawn`，並以 `ttl_seconds` 涵蓋預估時間（上限 3600）。沒有 MCP 時改用 `pacer lease acquire`。
3. 啟動數量不得超過 `granted_count`。若為 `0`，至少等待 `retry_after_ms` 毫秒再重試，**不得**在沒有租約時自行開工。
4. `pacer run` 等待逾時（訊息含 `no slots after waiting`）代表目前沒有名額：稍後再試或告知使用者，**不得**直接執行命令。若命令無法使用 `__SLOTS__`，則 `<n>` 必須等於命令的並發數，逾時就把兩者一起減半再試。
5. 工作完成或失敗後，立即釋放手動申請的租約。
6. 只有在 pacer 本身無法使用時（不是額度不足），才以並發數 1 執行，並告知使用者。
7. 命令被 pacer 的 hook 擋下時，依訊息改用 `pacer run` 重新執行。只有在它確實不是編譯、測試、型別檢查或 lint 時，才加上 `PACER_SKIP=wrong-match`。
```

---

## 診斷與設定

```bash
pacer status        # 指標、硬煞車狀態與租約摘要
pacer lease list    # 有效租約
pacer stats         # 使用次數、時間與被限流的比例；可加 --days 7
pacer doctor        # 檢查設定、權限與連線
pacer stop          # 停止 Daemon；有租約時需加 --force
```

設定與狀態檔位於 `~/.pacer`。修改設定或更新執行檔後，Daemon 會在沒有租約時自動重新啟動。保留資源、任務成本與預設 TTL 可在 `~/.pacer/config.json` 調整，欄位見 [IMPLEMENTATION.md](./IMPLEMENTATION.md#10-設定檔)。內建的任務成本只是起始值，建議依專案實際用量校準。

### 在沙箱中使用

Codex 等 Agent 的沙箱可能無法啟動 Daemon，但可以使用已在執行的 Daemon。請先在一般終端機執行一次 `pacer status`。

Daemon 閒置 30 分鐘後會自動結束，之後要在沙箱外再執行一次。若不想重複操作，可在 `~/.pacer/config.json` 設為常駐：

```json
{"idle_shutdown_seconds": 0}
```

重新開機、修改設定或更新 pacer 之後，仍需在沙箱外執行一次。

### 確認 pacer 是否有效

1. **有被使用嗎？** pacer 看不到沒有申請租約的命令。`python scripts/adoption.py` 會讀取本機的 Claude Code 紀錄，估算編譯與測試命令中有多少使用了 pacer。
2. **有介入調度嗎？** `pacer stats` 的 `limited` 是名額被減少或需要等待的次數。要判斷效益，請比較啟用與停用時相同工作的耗時和記憶體峰值。
3. **代價是否合理？** `gave up waiting` 比例偏高，代表任務成本估得太高或保留量太大；`never released` 偏高，代表 Agent 沒有依規則釋放租約。

租約紀錄存在 `~/.pacer/history.jsonl`。開發版另以 `runs.jsonl` 記錄受管命令的啟動、任務類型、工具類別、名額與行程樹用量。兩者只留在本機，不含命令參數，可隨時刪除。

### 用 plugin 強制執行

安裝好 pacer 程式後，在 Claude Code 中：

```text
/plugin install pacer --marketplace erictheng93/pacer
```

需要 Claude Code 2.1.275 以上。較舊的版本，以及 Codex、Antigravity 與 Kimi Code 的安裝方式，見[使用手冊](./docs/USER_MANUAL.md#步驟-2安裝-plugin)。

`AGENTS.md` 只是請 Agent 配合，Agent 仍可能忘記。`pacer hook` 會在命令執行前檢查：沒有透過 `pacer run` 的編譯、測試、型別檢查與 ESLint 會被擋下，並告訴 Agent 正確寫法。plugin 包含這個 hook 與一份使用說明（skill）。

- `pacer stats` 會顯示各專案在權限確認前嘗試使用 pacer 的比例、擋下與略過的次數。
- `python scripts/adoption.py --hook` 列出被擋下或略過的原始命令，用來檢查是否誤擋。
- 誤擋時，在命令前加上 `PACER_SKIP=wrong-match`。
- pacer 本身無法使用時一律放行，不會讓 Agent 停擺。

紀錄存在 `~/.pacer/hook.jsonl`，只留在本機，不含命令內容，可隨時刪除。

## 文件

- [使用手冊](./docs/USER_MANUAL.md)：安裝程式與 plugin、日常使用與疑難排解
- [PRD.md](./PRD.md)：產品需求與驗收標準
- [IMPLEMENTATION.md](./IMPLEMENTATION.md)：架構、演算法與介面契約
- [Agent 規則範本](./docs/agents/AGENTS.md)、[技能範本](./plugins/pacer/skills/pacer/SKILL.md)與 [MCP 設定範例](./docs/agents/mcp-configs.md)
- [plugins/pacer/](./plugins/pacer/)：各 Agent 的 plugin

## 授權

[MIT License](./LICENSE)
