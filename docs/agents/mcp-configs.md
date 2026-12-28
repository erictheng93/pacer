# 註冊 `pacer mcp`

**繁體中文** · [English](./en/mcp-configs.md) · [回到 README](../../README.md)

pacer 是 `stdio` MCP server：命令是 `pacer`，參數是 `mcp`。以下設定語法於 2026-12-24 查閱官方文件；Claude Code 已實際連線並完成租約流程，Codex 與 Antigravity 的 MCP 連線尚未實測。

只要能執行 shell 命令的 Agent，就不一定需要 MCP：直接使用 `pacer run` 即可。

## 先找出執行檔的絕對路徑

```powershell
(Get-Command pacer).Source   # Windows PowerShell
```

```bash
command -v pacer             # macOS / Linux
```

## Windows 路徑寫法

| 格式 | 寫法 |
|---|---|
| JSON | 反斜線要重複：`"C:\\Tools\\pacer\\pacer.exe"`；或改用 `/`：`"C:/Tools/pacer/pacer.exe"` |
| TOML | 單引號字串不需跳脫：`'C:\Tools\pacer\pacer.exe'`；雙引號字串規則同 JSON（[TOML 規格](https://toml.io/en/v1.0.0#string)） |
| PowerShell／shell 命令列 | 路徑含空格時加引號 |

`pacer.exe` 是一般執行檔，直接指定即可，不需要包 `cmd /c`。

## Claude Code

```bash
claude mcp add --transport stdio --scope user pacer -- /usr/local/bin/pacer mcp
```

```powershell
claude mcp add --transport stdio --scope user pacer -- "C:\Tools\pacer\pacer.exe" mcp
```

`--` 之後的內容是啟動 server 的命令。`--scope`：

| 值 | 生效範圍 | 儲存位置 |
|---|---|---|
| `local`（預設） | 只有自己、目前專案 | `~/.claude.json` |
| `project` | 目前專案，可進版控 | 專案根目錄 `.mcp.json` |
| `user` | 自己的所有專案 | `~/.claude.json` |

手寫 `.mcp.json`（首次使用時 Claude Code 會要求核准）：

```json
{
  "mcpServers": {
    "pacer": {
      "command": "C:\\Tools\\pacer\\pacer.exe",
      "args": ["mcp"]
    }
  }
}
```

`.mcp.json` 會分享給團隊時，不要寫死個人路徑；把 `pacer` 放進 `PATH` 後，`command` 寫 `pacer` 即可。用 `claude mcp list` 或 `/mcp` 確認連線。

來源：[Claude Code MCP 文件](https://code.claude.com/docs/en/mcp)

## Codex

```bash
codex mcp add pacer -- /usr/local/bin/pacer mcp
```

```powershell
codex mcp add pacer -- "C:\Tools\pacer\pacer.exe" mcp
```

或編輯 `~/.codex/config.toml`（專案層級為 `.codex/config.toml`，只在受信任的專案生效）：

```toml
[mcp_servers.pacer]
command = 'C:\Tools\pacer\pacer.exe'
args = ["mcp"]
```

用 `codex mcp list` 確認。

官方文件以 `~/.codex` 表示設定目錄（可用 `CODEX_HOME` 改變），**沒有列出 Windows 的實際路徑**。通常是 `%USERPROFILE%\.codex\config.toml`，但此點未經官方文件確認。

來源：[Codex MCP 文件](https://learn.chatgpt.com/docs/extend/mcp)、[Codex 進階設定（`CODEX_HOME`）](https://learn.chatgpt.com/docs/config-file/config-advanced)

## Antigravity

| 範圍 | 檔案 |
|---|---|
| 全域 | `~/.gemini/config/mcp_config.json` |
| 工作區 | `<workspace>/.agents/mcp_config.json` |

```json
{
  "mcpServers": {
    "pacer": {
      "command": "C:\\Tools\\pacer\\pacer.exe",
      "args": ["mcp"]
    }
  }
}
```

從介面開啟設定檔：

- Antigravity IDE：agent 側邊面板上方的 **…** → **MCP Servers** → **Manage MCP Servers** → **View raw config**。
- Antigravity App：**Plugins** → **Installed** → **MCP Servers** → **Copy Config File Path**。
- Antigravity CLI：輸入 `/mcp`。

官方文件**沒有說明 `~` 在 Windows 對應的路徑**。推測是 `%USERPROFILE%\.gemini\config\mcp_config.json`，未經確認；請以介面開啟的檔案為準。

來源：[Antigravity MCP 文件](https://antigravity.google/docs/mcp)

## 疑難排解

- 可用的 `task_type` 在 `pacer mcp` 啟動時讀自設定檔；修改設定後須重新啟動客戶端，Daemon 則會自行重新啟動。
- Tool 回報 pacer 無法使用時，執行 `pacer doctor`。客戶端的沙箱可能禁止啟動背景行程或連線 localhost，請先在沙箱外執行一次 `pacer status`。
