# Register pacer mcp

[繁體中文](../mcp-configs.md) · **English** · [README](../../../README.en.md)

pacer is an MCP `stdio` server. Run `pacer` with the argument `mcp`. The configuration examples reflect the official documentation reviewed on December 24, 2026. Claude Code completed a real lease cycle. MCP connections with Codex and Antigravity remain untested.

Agents with shell access can also use `pacer run` directly.

## Find the absolute path

```powershell
(Get-Command pacer).Source   # Windows PowerShell
```

```bash
command -v pacer             # macOS / Linux
```

## Write Windows paths

| Format | Example |
|---|---|
| JSON | Escape backslashes as `"C:\\Tools\\pacer\\pacer.exe"` or use `"C:/Tools/pacer/pacer.exe"` |
| TOML | Single quotes preserve backslashes in `'C:\Tools\pacer\pacer.exe'`. Double quotes follow JSON escaping rules for these paths. See the [TOML specification](https://toml.io/en/v1.0.0#string). |
| PowerShell or shell | Quote paths containing spaces. |

Run `pacer.exe` directly without a `cmd /c` wrapper.

## Claude Code

```bash
claude mcp add --transport stdio --scope user pacer -- /usr/local/bin/pacer mcp
```

```powershell
claude mcp add --transport stdio --scope user pacer -- "C:\Tools\pacer\pacer.exe" mcp
```

Everything after `--` starts the server. Choose a `--scope` for the registration.

| Value | Scope | File |
|---|---|---|
| `local` (default) | Only you in this project | `~/.claude.json` |
| `project` | This project, shareable in version control | `.mcp.json` in the project root |
| `user` | You in every project | `~/.claude.json` |

You can also edit `.mcp.json` directly. Claude Code asks for approval on first use.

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

For a shared file, put pacer on everyone's `PATH` and use `"command": "pacer"` to avoid personal paths. Check the connection with `claude mcp list` or `/mcp`. See [Claude Code MCP](https://code.claude.com/docs/en/mcp).

## Codex

```bash
codex mcp add pacer -- /usr/local/bin/pacer mcp
```

```powershell
codex mcp add pacer -- "C:\Tools\pacer\pacer.exe" mcp
```

Alternatively, edit `~/.codex/config.toml`. Project settings in `.codex/config.toml` apply only to trusted projects.

```toml
[mcp_servers.pacer]
command = 'C:\Tools\pacer\pacer.exe'
args = ["mcp"]
```

Check with `codex mcp list`. The documentation uses `~/.codex`, configurable via `CODEX_HOME`. The typical Windows path is `%USERPROFILE%\.codex\config.toml`. The referenced documentation does not confirm that exact Windows path.

See [Codex MCP](https://learn.chatgpt.com/docs/extend/mcp) and [advanced configuration](https://learn.chatgpt.com/docs/config-file/config-advanced).

## Antigravity

| Scope | File |
|---|---|
| Global | `~/.gemini/config/mcp_config.json` |
| Workspace | `<workspace>/.agents/mcp_config.json` |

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

Open the configuration from your client.

- **Antigravity IDE** — At the top of the agent sidebar, select **… → MCP Servers → Manage MCP Servers → View raw config**.
- **Antigravity App** — Select **Plugins → Installed → MCP Servers → Copy Config File Path**.
- **Antigravity CLI** — Enter `/mcp`.

The [Antigravity MCP documentation](https://antigravity.google/docs/mcp) does not specify the Windows equivalent of `~`. The likely path is `%USERPROFILE%\.gemini\config\mcp_config.json`. Use the path shown in the client.

## Troubleshooting

- `pacer mcp` reads available task types at startup. Restart the client after configuration changes. The daemon restarts automatically.
- If a tool reports that pacer is unavailable, run `pacer doctor`. A sandbox may block background processes or localhost access. Try `pacer status` outside the sandbox first.
