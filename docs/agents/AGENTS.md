<!-- pacer 規則範本：把以下內容複製到專案的 AGENTS.md 或 CLAUDE.md。 -->

## 並發調度規範（pacer）

啟動平行子代理、多工編譯或大量測試前，必須先取得 pacer 租約：

1. 執行命令時，使用 `pacer run --task <type> --count <n> -- <command>`。`<n>` 是想要的並發數，命令中的並發數寫成 `__SLOTS__`，pacer 會換成實際拿到的名額，例如 `pacer run --task cpu_heavy --count 8 -- make -j__SLOTS__`。
2. 啟動子代理時，呼叫 `acquire_lease`，將 `task_type` 設為 `agent_spawn`，並以 `ttl_seconds` 涵蓋預估時間（上限 3600）。沒有 MCP 時改用 `pacer lease acquire`。
3. 啟動數量不得超過 `granted_count`。若為 `0`，至少等待 `retry_after_ms` 毫秒再重試，**不得**在沒有租約時自行開工。
4. `pacer run` 等待逾時（訊息含 `no slots after waiting`）代表目前沒有名額：稍後再試或告知使用者，**不得**直接執行命令。若命令無法使用 `__SLOTS__`，則 `<n>` 必須等於命令的並發數，逾時就把兩者一起減半再試。
5. 工作完成或失敗後，立即釋放手動申請的租約。
6. 只有在 pacer 本身無法使用時（不是額度不足），才以並發數 1 執行，並告知使用者。
7. 命令被 pacer 的 hook 擋下時，依訊息改用 `pacer run` 重新執行。只有在它確實不是編譯、測試、型別檢查或 lint 時，才加上 `PACER_SKIP=wrong-match`。

| `<type>` | 適用工作 |
|---|---|
| `cpu_heavy` | 編譯、打包、密集運算、大型靜態分析 |
| `mem_heavy` | 瀏覽器自動化、JVM／Node 記憶體密集測試 |
| `io_heavy` | 套件安裝、檔案掃描、大量 Git／磁碟讀寫 |
| `agent_spawn` | 啟動子代理（子代理執行編譯或測試時要另外申請） |

`pacer lease` 與 `pacer budget` 的 Exit Code：`3` 是額度不足（稍後重試），`4` 是 pacer 無法使用（套用規則 6），`6` 是超過機器容量（重試無效，請降低需求或告知使用者）。`pacer run` 使用另一組代碼：`124` 是等待額度逾時，`125` 是 pacer 失敗或超過容量（看 stderr 訊息分辨）；命令開始後則是命令本身的 Exit Code。若 shell 把這些代碼都變成 `1`（例如 `powershell -Command`），請依 stderr 訊息判斷。
