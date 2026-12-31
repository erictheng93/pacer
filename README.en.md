# pacer

[繁體中文](./README.md) · **English** · [Which file should I download?](#download-a-binary)

**Local resource pacing for AI coding agents.** pacer measures available CPU, memory and disk space, then issues short-lived leases so agents can share a machine without all claiming the same resources.

**Windows / macOS / Linux** · **Single executable** · **MCP + CLI + hook** · **Target idle memory below 30 MB**

> **Trial release v0.1.0.** Commands and settings may change. We calibrated `cpu_heavy` on a Go project and `io_heavy` on package installs, and measured `agent_spawn` with idle Claude Code subagents. Other task costs are estimates.

## Why use pacer?

If you run Claude Code, Codex, Antigravity or scripts using GLM, Qwen or DeepSeek together, asking each model to choose a worker count from raw CPU and RAM readings can cause three problems.

1. **Inconsistent decisions.** Two models can choose worker counts that differ by a factor of two or more for the same readings.
2. **Brief spikes.** A second of background activity can look like sustained overload.
3. **Overcommitment.** Three agents can each see 8 GB free, start work at the same time and exhaust memory.

One local daemon samples and smooths the readings, calculates budgets and grants leases to all agents under the same rules.

## Features

- **One executable.** Pure Go (`CGO_ENABLED=0`) on amd64 and arm64. Running pacer requires no Python, Node.js or Docker.
- **Load monitoring.** Samples every second, smooths CPU use with a 10-second exponential moving average and pauses grants under sustained high load.
- **Task profiles.** Get a budget and its limiting factor for `cpu_heavy`, `mem_heavy`, `io_heavy` or `agent_spawn`.
- **Atomic leases.** Renew, release or let a lease expire. The default lifetime is 60 seconds.
- **Managed commands.** `pacer run` acquires, renews and releases leases for long builds and tests.
- **Agent plugins.** The plugin for Claude Code, Codex, Antigravity CLI and Kimi Code blocks recognized builds and tests that bypass pacer.
- **Shared state.** MCP and CLI clients use the same daemon, which listens only on `127.0.0.1` and requires a random token.

> pacer coordinates participating processes. It cannot terminate processes or limit programs that never request leases. The hook can only block commands the agent runs directly and pacer recognizes.

**New to pacer?** The [user manual](./docs/USER_MANUAL.en.md) walks you through installing pacer and its plugin for one or all of your projects.

## Installation

### Download a binary

**Which file should I download?** Click a filename to download the latest release. Intel and AMD PCs both use `amd64` (x64). All builds require a 64-bit OS.

| Operating system | Processor | File |
|---|---|---|
| Windows | Intel / AMD (x64) | [`pacer-windows-amd64.exe`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-windows-amd64.exe) |
| Windows | ARM64 (Snapdragon) | [`pacer-windows-arm64.exe`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-windows-arm64.exe) |
| macOS | Apple silicon (M1, M2, …) | [`pacer-darwin-arm64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-darwin-arm64) |
| macOS | Intel | [`pacer-darwin-amd64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-darwin-amd64) |
| Linux | Intel / AMD (x86_64) | [`pacer-linux-amd64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-linux-amd64) |
| Linux | ARM64 (aarch64) | [`pacer-linux-arm64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-linux-arm64) |

[Check your processor](./docs/USER_MANUAL.en.md#check-your-processor) or [browse all files and checksums](https://github.com/erictheng93/pacer/releases/latest).

Windows and macOS may warn you because these binaries lack publisher signatures. Before running the file, verify its build provenance with the [GitHub CLI](https://cli.github.com/). Replace the filename below with yours. You can also compare its checksum with `SHA256SUMS`.

```bash
gh attestation verify pacer-windows-amd64.exe --repo erictheng93/pacer
```

Rename the binary to `pacer` (`pacer.exe` on Windows) and put it on your `PATH`. On macOS and Linux, run `chmod +x pacer`. After verification, if your OS blocks the file, follow the appropriate step below.

- **Windows** — In SmartScreen, select **More info → Run anyway**, or run `Unblock-File .\pacer.exe` in PowerShell.
- **macOS** — Run `xattr -d com.apple.quarantine pacer`.

### Build from source

Use Go 1.26.12 or later. Go 1.21 and later can fetch the required toolchain automatically with the default `GOTOOLCHAIN=auto`.

```bash
git clone https://github.com/erictheng93/pacer.git
cd pacer
go build ./cmd/pacer
```

Add the resulting `pacer` or `pacer.exe` to your `PATH`.

**`go install` is not supported for now.** Versions were renumbered, and the Go module proxy still serves the earlier code, so any version, including `@latest`, may install an old build. Use a release binary or build from source.

To build all six binaries with Make, run the following command.

```bash
make build-all
```

## Quick start

The first request starts the daemon automatically.

### 1. Run a command (recommended)

```bash
pacer run --task cpu_heavy --count 8 -- make -j__SLOTS__
```

pacer requests up to eight slots, substitutes the grant for `__SLOTS__` and starts the command. It renews the lease periodically, releases it on exit and returns the command's exit code. If no slots are available, it waits up to 60 seconds by default. Use `--wait 10m` to wait longer.

For a fixed worker count such as `make -j4`, set `--count 4`. pacer waits for all four slots.

### 2. Manage leases manually

Use manual leases in scripts that control their own workers.

```bash
# A budget is advisory. It reserves no slots.
pacer budget --task cpu_heavy --json

# Request up to four slots. Add --strict to require all four.
pacer lease acquire --task cpu_heavy --count 4 --owner my-agent --json

# Replace LEASE_ID with the returned ID. Renew before expiry and release when done.
pacer lease renew --id LEASE_ID --json
pacer lease release --id LEASE_ID --json
```

Example response from `pacer budget --json`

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

Temporary shortages return exit code `3`. See [all exit codes](./IMPLEMENTATION.en.md#91-exit-codes).

### 3. Connect an MCP client

Configure an MCP `stdio` client to run `pacer mcp`. The location and format depend on the client. See the [client examples](./docs/agents/en/mcp-configs.md) or use this common JSON structure.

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

Available tools include `get_concurrency_budget`, `acquire_lease`, `renew_lease` and `release_lease`.

### 4. Add rules to AGENTS.md or CLAUDE.md

```markdown
## Concurrency rules for pacer

Get a pacer lease before starting parallel agents, builds or large test suites.

1. Wrap commands in `pacer run --task <type> --count <n> -- <command>`. Request up to `<n>` workers. Use the literal placeholder `__SLOTS__` for the actual grant, as in `pacer run --task cpu_heavy --count 8 -- make -j__SLOTS__`.
2. For subagents, call `acquire_lease` with `task_type` set to `agent_spawn` and a `ttl_seconds` long enough for the work (up to 3600 by default). Use `pacer lease acquire` if MCP is unavailable.
3. Start at most `granted_count` workers. If the grant is zero, wait at least `retry_after_ms` milliseconds before retrying. Wait for a lease before starting work.
4. If `pacer run` reports `no slots after waiting`, retry later or tell the user. Never bypass pacer on a timeout. If the command cannot use `__SLOTS__`, match `--count` to its fixed worker count. On timeout, halve both together and retry with at least one worker.
5. Release manual leases immediately on completion or failure.
6. Only if pacer itself is unavailable, run one worker and tell the user why. A shortage of slots requires waiting.
7. If the hook blocks a command, follow its instructions and retry with `pacer run`. Use `PACER_SKIP=wrong-match` only for a false positive outside builds, tests, type checks and linting.
```

## Diagnostics and configuration

```bash
pacer status        # Metrics, CPU brake and lease summary
pacer lease list    # Active leases
pacer stats         # Usage, duration and throttling. Add --days 7 for one week.
pacer doctor        # Check configuration, permissions and connectivity
pacer stop          # Stop the daemon. Active leases require --force.
```

pacer stores configuration and state in `~/.pacer`. After a configuration or binary change, the daemon restarts when it has no active leases. Edit `~/.pacer/config.json` to adjust reserves, task costs and default TTL. See [configuration fields](./IMPLEMENTATION.en.md#10-configuration). Calibrate the initial costs against your own workloads.

### Sandboxes

A sandbox such as Codex may be able to contact a running daemon but unable to start one. Run `pacer status` in a regular terminal first.

By default the daemon exits after 30 idle minutes. Run the same command outside the sandbox to restart it, or keep the daemon running with this setting in `~/.pacer/config.json`.

```json
{"idle_shutdown_seconds": 0}
```

Run `pacer status` outside the sandbox again after restarting the computer, changing configuration or updating pacer.

### Check whether pacer helps

1. **Adoption.** Lease records miss commands that run outside pacer. Run `python scripts/adoption.py` to estimate adoption among builds and tests from local Claude Code logs.
2. **Intervention.** In `pacer stats`, `limited` counts requests that waited or received fewer slots. Compare elapsed time and peak memory for the same work with pacing on and off to assess the benefit.
3. **Cost.** A high `gave up waiting` rate suggests excessive cost estimates or reserves. A high `never released` rate suggests agents forgot to release leases.

Lease records stay in `~/.pacer/history.jsonl`. Development builds also record command starts, task types, tool categories, slots and process tree usage in `runs.jsonl`. Both files omit command arguments and can be deleted at any time.

### Enforce the rules with a plugin

Install the pacer v0.1.0 trial release, then enter this command in Claude Code 2.1.275 or later.

```text
/plugin install pacer --marketplace erictheng93/pacer
```

The plugin bundles the hook and a skill explaining how to use pacer. See [plugin installation](./docs/USER_MANUAL.en.md#step-2-install-the-plugin) for older Claude Code clients, Codex, Antigravity and Kimi Code. You can also [configure the Claude Code hook manually](./docs/USER_MANUAL.en.md#manual-hook-setup-for-claude-code).

The hook checks commands before execution. It blocks recognized builds, tests, type checks and ESLint that bypass `pacer run` and explains how to retry.

- `pacer stats` shows attempted adoption before permission checks, blocks and skips per project.
- `python scripts/adoption.py --hook` retrieves blocked and skipped commands for review.
- Prefix a false positive with `PACER_SKIP=wrong-match`.
- The hook lets commands through if pacer is unavailable.

Hook records stay in `~/.pacer/hook.jsonl`, omit command text and can be deleted at any time.

## Documentation

- [User manual](./docs/USER_MANUAL.en.md) for installation, hook setup, everyday use and troubleshooting
- [Product requirements](./PRD.en.md) and acceptance criteria
- [Implementation specification](./IMPLEMENTATION.en.md) for architecture, algorithms and interface contracts
- [Agent rules](./docs/agents/en/AGENTS.md), [skill template](./docs/agents/en/SKILL.md) and [MCP examples](./docs/agents/en/mcp-configs.md)
- [Plugin files](./plugins/pacer/) for each agent

## License

[MIT License](./LICENSE)
