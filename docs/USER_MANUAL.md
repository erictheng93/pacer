# pacer 使用手冊

**繁體中文** · [English](./USER_MANUAL.en.md) · [回到 README](../README.md)

這份手冊教你把 pacer 裝到電腦上，並接到自己的專案，讓 AI Agent 不會同時開太多工作而拖垮電腦。照著做約需 10 分鐘，不需要會寫程式。

- [pacer 會做什麼](#pacer-會做什麼)
- [步驟 1：安裝 pacer](#步驟-1安裝-pacer)
  - [我該下載哪個版本？](#我該下載哪個版本)
  - [如何確認電腦架構](#如何確認電腦架構)
- [步驟 2：安裝 plugin](#步驟-2安裝-plugin)
- [步驟 3：確認有生效](#步驟-3確認有生效)
- [步驟 4：把規則寫進專案（建議）](#步驟-4把規則寫進專案建議)
- [平常怎麼用](#平常怎麼用)
- [看懂 `pacer stats`](#看懂-pacer-stats)
- [調整設定](#調整設定)
- [不用 plugin，自己設定 hook](#不用-plugin自己設定-hook)
- [常見問題](#常見問題)
- [更新、停用與移除](#更新停用與移除)

## pacer 會做什麼

編譯和測試很吃 CPU 與記憶體。好幾個 AI Agent 同時執行時，電腦可能變慢，甚至因為記憶體不足而當掉。

pacer 像停車場的管理員：依電腦目前的餘裕，決定還有幾個「名額」。每個工作先拿到名額才開始，做完就歸還。

**hook** 是 AI Agent 在執行每個命令前，會先呼叫的檢查程式。**plugin** 則是把 hook 和使用說明包在一起，讓你一次裝好。接上 pacer 之後（以 Claude 為例）：

```text
Claude 想執行：go test ./...
        │
        ▼
pacer hook 檢查：這是測試，而且沒有經過 pacer
        │
        ▼
擋下，並告訴 Claude 正確寫法
        │
        ▼
Claude 改成執行：pacer run --task cpu_heavy --count 4 -- go test -p __SLOTS__ ./...
```

整個過程會自動完成，你不需要介入。`ls`、`git status` 這類一般命令不受影響。

## 步驟 1：安裝 pacer

> **請從 [Releases](https://github.com/erictheng93/pacer/releases/latest) 下載重新編號後的 v0.1.0 試用版。** 若你曾安裝早期測試版，即使版本號相同或更高，也請先更新。舊程式可能沒有 hook 功能，接上後會擋下所有命令。

plugin 不包含 pacer 程式本身，所以這一步不能省略。

想從原始碼編譯的開發者，請看 README 的[自行編譯](../README.md#自行編譯)；目前不支援 `go install`。

### 我該下載哪個版本？

每台電腦只需安裝一次。點選下表的檔名，將檔案存入「下載」資料夾，保留原檔名。也可以到 [Releases](https://github.com/erictheng93/pacer/releases/latest) 的 **Assets** 選擇同名檔案。

| 作業系統 | 處理器 | 下載檔案 |
|---|---|---|
| Windows | Intel / AMD (x64) | [`pacer-windows-amd64.exe`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-windows-amd64.exe) |
| Windows | ARM64 (Snapdragon) | [`pacer-windows-arm64.exe`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-windows-arm64.exe) |
| macOS | Apple silicon (M1, M2, …) | [`pacer-darwin-arm64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-darwin-arm64) |
| macOS | Intel | [`pacer-darwin-amd64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-darwin-amd64) |
| Linux | Intel / AMD (x86_64) | [`pacer-linux-amd64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-linux-amd64) |
| Linux | ARM64 (aarch64) | [`pacer-linux-arm64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-linux-arm64) |

`amd64` 就是 x64（x86-64），Intel 和 AMD 處理器都適用。`darwin` 代表 macOS。目前只提供 64 位元版本。

### 如何確認電腦架構

- **Windows**：開啟「設定」→「系統」→「關於」，查看「裝置規格」的[系統類型](https://support.microsoft.com/en-us/windows/experience/compatibility/32-bit-and-64-bit-windows-frequently-asked-questions)。確認是 64 位元作業系統後，x64 處理器選 `amd64`，ARM 處理器選 `arm64`。
- **macOS**：從左上角 Apple 選單開啟[關於這台 Mac](https://support.apple.com/en-us/116943)。看到 Apple 晶片選 `arm64`，看到 Intel 處理器選 `amd64`。
- **Linux**：在終端機執行 `uname -m`。看到 `x86_64` 選 `amd64`，看到 `aarch64` 或 `arm64` 選 `arm64`。

執行或解除封鎖前，請先[確認下載檔案的來源](../README.md#下載執行檔)。

### Windows

1. 確認「下載」資料夾裡有剛下載的檔案。若使用 ARM 電腦，請把下面的 `pacer-windows-amd64.exe` 改成 `pacer-windows-arm64.exe`。
2. 在 PowerShell 執行以下命令，把它放進固定的資料夾，並改名為 `pacer.exe`：

   ```powershell
   New-Item -ItemType Directory -Force "$HOME\.local\bin" | Out-Null
   Move-Item "$HOME\Downloads\pacer-windows-amd64.exe" "$HOME\.local\bin\pacer.exe" -Force
   Unblock-File "$HOME\.local\bin\pacer.exe"
   ```

   `Unblock-File` 用來解除 Windows 對下載檔案的封鎖。執行前若想確認檔案來源，見 [README 的驗證方式](../README.md#下載執行檔)。

3. 把這個資料夾加入 `PATH`，讓系統在任何位置都找得到 `pacer`：

   ```powershell
   $bin = "$HOME\.local\bin"
   $path = [Environment]::GetEnvironmentVariable('Path', 'User')
   if (($path -split ';') -notcontains $bin) {
     [Environment]::SetEnvironmentVariable('Path', "$path;$bin", 'User')
   }
   ```

4. **關閉所有終端機和 AI Agent，再重新開啟**，新的 `PATH` 才會生效。

### macOS 與 Linux

下例使用 Apple 晶片的 Mac。請把 `pacer-darwin-arm64` 換成上表中你下載的檔名。在終端機執行：

```bash
mkdir -p ~/.local/bin
mv ~/Downloads/pacer-darwin-arm64 ~/.local/bin/pacer   # 檔名換成你下載的
chmod +x ~/.local/bin/pacer
```

只有 macOS 需要再執行以下命令。若顯示 `No such xattr` 可忽略。

```bash
xattr -d com.apple.quarantine ~/.local/bin/pacer
```

如果下一步顯示找不到 `pacer`，請把 `export PATH="$HOME/.local/bin:$PATH"` 加到 `~/.zshrc`（macOS）或 `~/.bashrc`（多數 Linux），再重新開啟終端機。

### 確認安裝成功

```text
pacer version
pacer hook --help
pacer doctor
```

目前試用版會顯示 `pacer v0.1.0`。請確認第二個指令的說明中列出 `pacer hook`，且 `pacer doctor` 沒有顯示 `[fail]`。

## 步驟 2：安裝 plugin

找到你使用的 Agent，照著做即可。用好幾個 Agent 的話，每個都要裝。

| Agent | 狀態 |
|---|---|
| [Claude Code](#claude-code) | 已實測 |
| [透過 Claude Code 使用的 GLM、DeepSeek](#glmdeepseek) | 與 Claude Code 相同，尚未用這些模型實測 |
| [Codex](#codex) | 已在 CLI 實測 |
| [Antigravity](#antigravity) | 已在 CLI 實測；桌面版與 IDE 未實測，[有使用者回報不會執行 hook](https://discuss.ai.google.dev/t/do-antigravity-ide-2-0-actually-execute-plugin-hooks-pretooluse-posttooluse-or-is-that-cli-only-right-now/176814) |
| [Kimi Code](#kimi-code) | 依官方文件製作，尚未實測 |

> 之前已經自己設定過 pacer 的 hook？請先移除，否則同一個命令會檢查並計數兩次。

### Claude Code

在終端機執行：

```bash
claude plugin marketplace add erictheng93/pacer
claude plugin install pacer@pacer
```

這會套用到**你的所有專案**。只想先在一個專案試用，請先切換到該專案的資料夾，再把第二行換成：

```bash
claude plugin install pacer@pacer --scope local
```

完成後重新開啟 Claude Code。

### GLM、DeepSeek

GLM 與 DeepSeek 是模型，不是 Agent。只要你是在 Claude Code 裡使用它們（[GLM 設定說明](https://docs.z.ai/devpack/tool/claude)、[DeepSeek 設定說明](https://api-docs.deepseek.com/guides/agent_integrations/claude_code)），照上面 Claude Code 的步驟安裝一次就好，換模型不必重裝。

若你在其他工具裡使用它們，請看該工具是否列在上表；沒有的話，把[規則範本](./agents/AGENTS.md)貼進專案的 `AGENTS.md`。

### Codex

```bash
codex plugin marketplace add erictheng93/pacer
codex plugin add pacer@pacer
```

接著**必須信任這個 hook**，否則 Codex 會直接略過它：開啟 Codex，輸入 `/hooks`，檢視 pacer 的項目並選擇信任。之後 plugin 更新時，可能需要再信任一次。

Codex 的沙箱可能無法啟動 pacer 的背景程式。hook 會嘗試代為啟動；若仍顯示 pacer 無法使用，請在一般終端機執行一次 `pacer status`。

### Antigravity

需要安裝 [Git](https://git-scm.com/)：

```bash
git clone https://github.com/erictheng93/pacer.git
agy plugin install ./pacer/plugins/pacer
```

完成後重新開啟 Antigravity CLI，輸入 `/hooks`，應能看到 `pacer`。

### Kimi Code

在 Kimi Code 中輸入：

```text
/plugins install https://github.com/erictheng93/pacer/tree/main/plugins/pacer
/reload
```

## 步驟 3：確認有生效

### 先測試 pacer 本身

Windows PowerShell：

```powershell
'{"tool_input":{"command":"go test ./..."}}' | pacer hook
```

macOS 或 Linux：

```bash
echo '{"tool_input":{"command":"go test ./..."}}' | pacer hook
```

畫面出現 `"permissionDecision":"deny"`，代表 pacer 會擋下這個命令。這只是模擬，不會真的執行測試，也不需要安裝 Go。

### 再測試你的 Agent

1. 在專案中重新開啟 Agent。
2. 在 Claude Code、Codex 或 Antigravity 輸入 `/hooks`，應能看到 `pacer`。
3. 請它執行專案的測試，例如：「執行測試，告訴我結果」。
4. 它應該會使用 `pacer run`。plugin 附有使用說明，所以它可能一開始就寫對；沒寫對時，會先被擋下再自行改正。
5. 在終端機執行 `pacer stats`，最下方的表格應出現你的專案名稱。

> 畫面上的 `PreToolUse:Bash hook error` 是 Claude Code 顯示「被擋下」的方式，**不代表故障**。

## 步驟 4：把規則寫進專案（建議）

沒有這一步也能運作，但 Agent 可能要先被擋一次才想起規則。把[規則範本](./agents/AGENTS.md)的內容貼到專案的 `CLAUDE.md` 或 `AGENTS.md`，它就更常從一開始使用正確寫法。

## 平常怎麼用

設定好之後不必做任何事，照常請 Agent 工作即可。

你自己也能用 pacer 執行命令：

```bash
pacer run --task cpu_heavy --count 4 -- npx vitest run --maxWorkers=__SLOTS__
```

- 編譯、測試與型別檢查通常用 `cpu_heavy`，安裝套件用 `io_heavy`。Playwright 先限制 worker，量測後再評估是否改用 `mem_heavy`。該類型預設每名額 3072 MB，可能暫時拿不到名額。
- `--count 4`：最多想同時開 4 個。
- `__SLOTS__`：**照原樣輸入**，pacer 會換成實際拿到的數量，可能少於 4。
- `--` 後面是原本要執行的命令。
- 很吃記憶體的單一程式，可以多拿名額來保留記憶體。例如 `vue-tsc` 一次約用 1.1 GB，請用 `--count 2`。

名額用完時，pacer 最多等待 60 秒。要等久一點可加 `--wait 10m`。

開發版會在取得名額後檢查常見工具的並發參數。警告只寫到 stderr，命令仍照原樣執行。例如 Go 的 `-p` 控制套件並發數，套件內的平行測試另受 `-parallel` 控制。若使用 npm 腳本，先確認底層工具支援哪些參數。

```bash
pacer run --task cpu_heavy --count 4 -- go test -p __SLOTS__ ./...
pacer run --task cpu_heavy --count 4 -- npx playwright test --workers=__SLOTS__
```

## 看懂 `pacer stats`

```bash
pacer stats --days 7
```

| 畫面上的文字 | 意思 | 怎麼判斷 |
|---|---|---|
| `limited` | 名額被減少或需要等待的次數 | 代表 pacer 有介入，實際效益要靠對照測試評估 |
| `gave up waiting` | 等不到名額而放棄的比例 | 建議低於 5%；偏高時見[常見問題](#常見問題) |
| `never released` | 沒有歸還名額，靠逾時回收 | 應接近 0 |
| `ADOPTION` | Hook 放行的有效嘗試中，使用 pacer 的比例 | 即使達到 100%，也要另外確認啟動次數和 worker 設定 |
| `BLOCKED` | 被 hook 擋下的次數 | 剛開始較多，加入步驟 4 的規則後應會減少 |
| `SKIPPED` | 用 `PACER_SKIP` 略過的次數 | 其中的 `wrong match` 是誤擋 |
| `UNAVAILABLE` | pacer 故障而放行的次數 | 應為 0；否則執行 `pacer doctor` |

`BLOCKED` 和誤判不列入 `ADOPTION`。Hook 在權限確認前就會計入 `PACED`，而 `uses` 計算所有核發的租約，包含手動申請。開發版的 `recorded command starts`（JSON 的 `runs_started`）只計入成功啟動並留下紀錄的受管命令，包含之後執行失敗的命令。沿用外層租約的巢狀命令不重複計數。這三項的涵蓋範圍不同，不能相減推算遭拒次數。

開發版將任務類型、工具類別、核發名額和行程樹量測寫入 `~/.pacer/runs.jsonl`。舊紀錄無法回推啟動次數。記憶體峰值取自每 250 毫秒的 RSS 加總，可能重複計入共享頁面。取樣可能漏掉短命行程，也看不到外部 Docker 或 Gradle daemon 的工作。量測結果不會自動更改設定。

有量測資料時，`measured per slot` 會依任務類型與工具列出每個名額的用量，單位和 `config.json` 中 `profiles` 的 `ram_mb`、`cpu_cores` 相同。`HIGHEST` 經常高於該類型的 `ram_mb` 時，先確認 worker 數沒有超過名額，再考慮調高設定或增加 `--count`。執行次數少時先別調整。

想看被擋下的是哪些命令，需要安裝 Python，並下載本倉庫的 [`scripts/adoption.py`](../scripts/adoption.py)：

```bash
python adoption.py --hook 7
```

**隱私**：所有紀錄只存在你電腦的 `~/.pacer` 資料夾，不會上傳，也不含命令內容。上面的工具是從 Claude Code 自己的對話紀錄中找回命令。

## 調整設定

預設值適合大多數人。需要調整時，建立 `~/.pacer/config.json`，只寫要改的項目：

```json
{
  "idle_shutdown_seconds": 0,
  "reserve": { "ram_mb": 1024 },
  "profiles": {
    "cpu_heavy": { "ram_mb": 512 }
  }
}
```

| 設定 | 意思 | 預設值 |
|---|---|---|
| `idle_shutdown_seconds` | 閒置幾秒後結束背景程式；`0` 是不結束 | `1800` |
| `reserve.ram_mb` | 永遠留給其他程式的記憶體（MB）；總記憶體較小時會自動降低 | `1024` |
| `reserve.disk_free_mb` | 系統磁碟低於這個空間（MB）時停發所有名額 | `4096` |
| `profiles.cpu_heavy.ram_mb` | 估計每個編譯或測試名額用多少記憶體（MB） | `512` |

存檔後，pacer 會在沒有工作執行時自動套用。用 `pacer doctor` 確認內容，全部欄位見 [IMPLEMENTATION.md](../IMPLEMENTATION.md#10-設定檔)。

## 不用 plugin，自己設定 hook

已經安裝 plugin 的人請跳過這一節。以下只適用於 Claude Code，適合想把設定跟專案放在一起，或公司不允許安裝 plugin 的情況。

只想在幾個專案啟用，就在每個專案重複以下設定並依步驟 3 驗證。想一次套用到自己的所有專案，請改用[個人全域設定](#要放在哪個檔案)，並移除重複的專案設定。

在專案的**最上層資料夾**（通常是有 `.git` 的那一層），找到或建立這個檔案：

```text
你的專案/
└── .claude/
    └── settings.local.json
```

`settings.local.json` 只影響你自己，不會影響其他同事。

### 情況 A：檔案不存在

建立檔案，貼上全部內容：

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash|PowerShell",
        "hooks": [
          {
            "type": "command",
            "command": "pacer",
            "args": ["hook", "--agent", "claude-code"],
            "timeout": 10
          }
        ]
      }
    ]
  }
}
```

自行建立這個檔案時，請確認 `.gitignore` 內有 `.claude/settings.local.json`，避免不小心提交。

### 情況 B：檔案已存在，但沒有 `"hooks"`

保留原本的內容，在最後一個項目後面加上逗號，再加入 `"hooks"` 整段。例如：

```json
{
  "permissions": {
    "allow": ["Bash(git status)"]
  },
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash|PowerShell",
        "hooks": [
          { "type": "command", "command": "pacer", "args": ["hook", "--agent", "claude-code"], "timeout": 10 }
        ]
      }
    ]
  }
}
```

### 情況 C：檔案已經有 `"hooks"`

**不要**再加第二個 `"hooks"`，否則其中一個會失效。

- 裡面沒有 `"PreToolUse"`：在 `"hooks"` 的大括號內加入 `"PreToolUse"` 那一段，並與其他項目以逗號分隔：

  ```json
  {
    "hooks": {
      "PostToolUse": [
        { "matcher": "Edit|Write", "hooks": [{ "type": "command", "command": "你原本的命令" }] }
      ],
      "PreToolUse": [
        {
          "matcher": "Bash|PowerShell",
          "hooks": [
            { "type": "command", "command": "pacer", "args": ["hook", "--agent", "claude-code"], "timeout": 10 }
          ]
        }
      ]
    }
  }
  ```

- 裡面已有 `"PreToolUse"`：在它的中括號 `[ ]` 內，再加入一個 `{ "matcher": "Bash|PowerShell", ... }` 物件，並以逗號分隔。

> **不想自己改 JSON？** 把這段話貼給 Claude Code：「請依照 https://github.com/erictheng93/pacer/blob/main/docs/USER_MANUAL.md 的「不用 plugin，自己設定 hook」一節，把 pacer 的 hook 加進這個專案的 `.claude/settings.local.json`，並保留原有設定。」

### 要放在哪個檔案？

| 檔案 | 影響範圍 | 適合 |
|---|---|---|
| `專案/.claude/settings.local.json` | 你、這個專案 | **剛開始試用** |
| `專案/.claude/settings.json` | 整個團隊、這個專案 | 團隊都已安裝新版並確認支援 hook |
| `~/.claude/settings.json` | 你、所有專案 | 試用滿意之後 |

Windows 的 `~` 是 `C:\Users\你的帳號`。同一個 hook 只要放在一個地方，重複設定會重複計數。

放進團隊共用的設定前，請每個人執行 `pacer hook --help`，確認支援 hook。沒安裝的人會一直看到錯誤訊息，**沒有 hook 功能的舊程式則可能擋下所有命令**。

## 常見問題

### 所有命令都被擋下

多半是 pacer 太舊，沒有 hook 功能。執行 `pacer hook --help`，若顯示錯誤，就依[步驟 1](#步驟-1安裝-pacer) 更新。急著工作時，可先停用 plugin 或移除 hook。

### 出現找不到 `pacer` 的錯誤

`PATH` 還沒生效。先完全關閉 Claude Code 與終端機再開啟。若在終端機能用、在 Claude Code 不行，把設定中的 `"command": "pacer"` 改成完整路徑，例如 `"C:/Users/你的帳號/.local/bin/pacer.exe"`。

### 測試沒有被擋下

依序檢查：

1. `/hooks` 裡看得到 `pacer` 嗎？看不到，請重新開啟 Agent；自己設定 hook 的人，請檢查檔案位置與 JSON 格式。Codex 還要確認已經信任。
2. Claude 是否已經使用 `pacer run`？那就不需要擋。
3. 命令是否包在自己的腳本裡，例如 `bash run-tests.sh`？這類命令認不出來，請在腳本**裡面**使用 `pacer run`。
4. （自己設定 hook 的人）你是否從另一個 git worktree 資料夾開啟 Claude Code？`settings.local.json` 不會自動複製過去，需要在那裡也放一份，或改設在 `~/.claude/settings.json`。

### 擋錯了

在命令前加上 `PACER_SKIP=wrong-match`，它會放行並記錄：

```bash
PACER_SKIP=wrong-match make docs-test
```

```powershell
$env:PACER_SKIP='wrong-match'; make docs-test
```

提示訊息已告訴 Claude 這個方法，它通常會自行處理。歡迎把誤擋的命令回報到 [Issues](https://github.com/erictheng93/pacer/issues)。

### 一直等不到名額（`no slots after waiting`，Exit Code 124）

訊息會列出目前的餘裕，例如：

```text
cpu: 18.1 of 24.0 cores free; ram: 736 MB free (after reserves and 0 active leases)
```

這個例子的 CPU 很充足，但記憶體只剩 736 MB，每個 `cpu_heavy` 名額要 512 MB，所以只夠 1 個。

| 看到什麼 | 處理方式 |
|---|---|
| `ram` 的數字很小 | 關閉不用的程式。若工作實際用量不大，可調低該類型的 `ram_mb` |
| `cpu` 的數字很小，或 `cpu brake is on` | 電腦正忙，稍後再試或加上 `--wait 10m` |
| 開頭是 `disk` | 清理系統磁碟；低於 4 GB 時會停發所有名額 |
| `all 4 were required` | 命令的並發數寫死了。把它改成 `__SLOTS__`，有幾個名額就先用幾個 |

### Claude 開始頻繁詢問權限

你可能允許過 `npx vitest`，但命令變成 `pacer run ... -- npx vitest`，舊規則就不適用了。可以在詢問時逐一允許。**不建議**直接允許 `Bash(pacer run:*)`，因為 `pacer run` 後面可以接任何命令，等於全部放行。

### pacer 壞掉時，會不會不能工作？

不會。連不上 pacer 的背景程式時，hook 會直接放行並記錄為 `UNAVAILABLE`。唯一的例外是上面提到的舊版本。

## 更新、停用與移除

- **更新**：下載新版並取代原本的檔案。背景程式會在沒有工作時自動換成新版。Windows 若顯示檔案使用中，先執行 `pacer stop`。**先更新程式，再更新 plugin。**
- **完全移除**：先移除 plugin 或 hook 設定，執行 `pacer stop`，再刪除執行檔與 `~/.pacer` 資料夾。

| Agent | 更新 plugin | 暫時停用 | 移除 |
|---|---|---|---|
| Claude Code | `claude plugin marketplace update pacer`，再執行 `claude plugin update pacer@pacer` | `claude plugin disable pacer@pacer` | `claude plugin uninstall pacer@pacer` |
| Codex | `codex plugin marketplace upgrade pacer`，再執行 `codex plugin add pacer@pacer` | 在 `/hooks` 停用 | `codex plugin remove pacer@pacer` |
| Antigravity | `git pull` 後重新執行 `agy plugin install` | `agy plugin disable pacer` | `agy plugin uninstall pacer` |
| Kimi Code | 重新執行安裝命令 | `/plugins disable pacer` | `/plugins remove pacer` |

Claude Code 若以 `--scope local` 安裝，停用、更新與移除時也要加上 `--scope local`。自己設定 hook 的人，刪除設定檔中 `"matcher": "Bash|PowerShell"` 那個物件即可，注意逗號。
