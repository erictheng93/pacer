---
name: pacer
description: 在本機開始耗資源的平行工作前，先向 pacer 取得租約。當你要啟動子代理（sub-agent）、平行編譯或打包、跑大量測試、瀏覽器自動化、套件安裝或大量檔案掃描時使用；遇到 pacer 回報額度不足、部分核發或錯誤時也使用。
---

# pacer：本機並發配速

pacer 依本機 CPU、RAM、磁碟餘量核發短效租約（lease）。沒有租約就不要開工。

## 選擇 `task_type`

| 類型 | 適用工作 |
|---|---|
| `cpu_heavy` | 編譯、打包、密集運算、大型靜態分析 |
| `mem_heavy` | 瀏覽器自動化、JVM／Node 記憶體密集測試 |
| `io_heavy` | 套件安裝、檔案掃描、大量 Git／磁碟讀寫 |
| `agent_spawn` | 啟動子代理本身 |

使用者可能在設定檔新增類型，以 MCP tool 的 `task_type` enum 為準。

## 能在 shell 執行的命令：`pacer run`

優先使用，它會自動申請、續租、釋放。

```bash
pacer run --task cpu_heavy --count 8 -- make -j__SLOTS__
```

- `--count` 是想要的並發數。pacer 把參數中的 `__SLOTS__` 換成實際拿到的名額，只要有 1 個就會執行。
- `vue-tsc` 這類單一程式就很吃記憶體（約 1.1 GB），用 `--count 2` 保留足夠的 RAM。
- 一個名額都沒有時最多等 60 秒；需要更久就加 `--wait 10m`。
- 並發數寫死的命令（例如 `make -j4`），`--count` 必須與它相同，並且要拿滿才會執行。
- 不是用參數設定並發數的命令，加 `--allow-partial` 並讀取環境變數 `PACER_GRANTED_COUNT`。

## 子代理等無法包裝的工作：租約

1. `acquire_lease`：`task_type: "agent_spawn"`、`requested_count`、`owner`、`ttl_seconds`。
2. 只啟動 `granted_count` 個。
3. 工作超過 TTL 時，在到期前呼叫 `renew_lease`。等子代理時無法續租的話，一開始就把 `ttl_seconds` 設得夠長（預設上限 3600）。
4. 完成或失敗後呼叫 `release_lease`。

- 租約不能只釋放一部分。要讓子代理個別釋放，就每個子代理各申請一個租約。
- `agent_spawn` 只涵蓋子代理本身。子代理要編譯或測試時，需另外取得租約。
- 可能重送同一個申請時，帶上 `idempotency_key`，避免拿到兩份租約。
- `get_concurrency_budget` 只供規劃批次大小，不會保留名額。
- 沒有 MCP 時用 `pacer lease acquire|renew|release`（加 `--json`）。

## 各種結果的處理

| 情況 | 做法 |
|---|---|
| `granted_count: 0`（`throttle: true`） | 正常結果。等至少 `retry_after_ms` 毫秒再申請。期間可做不耗資源的事；一直拿不到就告知使用者，附上 `reason`。 |
| 部分核發（`partial: true`） | 只啟動 `granted_count` 個，其餘等釋放後再申請下一份租約。 |
| `profile_exceeds_capacity` | 原樣重試永遠不會成功。降低 `requested_count`，或改用 `allow_partial: true`。連 1 個都不行就停止並告知使用者。 |
| 查詢額度時 `limiting_factor: "capacity"` | 這台機器放不下該類型的 1 個名額，不要重試，告知使用者。 |
| `lease_not_found` | 租約已過期或 Daemon 重啟過。重新申請。 |
| `invalid_argument`、`idempotency_key_conflict` | 依錯誤訊息修正參數。 |
| 命令被 pacer 的 hook 擋下 | 依訊息改用 `pacer run`，`__SLOTS__` 照原樣寫。不是編譯、測試、型別檢查或 lint 時，才加上 `PACER_SKIP=wrong-match`。 |
| pacer 無法使用 | 見下節。 |

## pacer 無法使用

指的是找不到 `pacer`、沒有 MCP tool 也沒有 CLI、Tool 回傳 `internal`，或 CLI Exit Code `4`。額度不足**不算**。

此時以並發數 1 執行，並告知使用者原因。可建議使用者執行 `pacer doctor`；在沙箱中，可能需要先在沙箱外執行一次任一 pacer 命令來啟動 Daemon。

`pacer run` 的 `125` 包含「pacer 失敗」與「超過容量」，請看 stderr 訊息分辨。`124` 是等待額度逾時，不是 pacer 故障：稍後再試或告知使用者；沒有使用 `__SLOTS__` 時，把 `--count` 與命令的並發數一起減半再試。若 shell 把 Exit Code 都變成 `1`（例如 `powershell -Command`），請依 stderr 訊息判斷。
