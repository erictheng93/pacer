# pacer product requirements

[繁體中文](./PRD.md) · **English** · [README](./README.en.md)

This document defines product scope and acceptance criteria. The [implementation specification](./IMPLEMENTATION.en.md) defines formulas, defaults and interface contracts.

## 1. Background and problem

Existing local monitoring tools leave gaps for AI agents making concurrency decisions.

- **Stats and RunCat Neo** mainly display periodically sampled macOS metrics to people. They lack an MCP interface for concurrency decisions.
- **Netdata** offers MCP but has a large architecture, uses GPL-3.0 and provides monitoring without stateful concurrency leases.

Asking language models to choose worker counts directly from CPU and memory readings creates three problems.

1. Different models can recommend very different counts for the same readings.
2. Brief spikes can look like sustained overload and cause throughput to drop.
3. Multiple agents can each see 8 GB free, start work at once and exhaust memory.

## 2. Product and goals

pacer is a cross-platform **local resource broker** distributed as a single binary. It continuously samples local resources, calculates a safe concurrency budget deterministically and grants short leases so agents cannot allocate the same capacity twice.

**Limits.** Coordination is voluntary. pacer enforces a ceiling on its own grants. It cannot constrain processes that never request leases or guarantee that memory will never run out. The optional hook (F13) can block recognized builds and tests that an agent invokes directly. It cannot enforce every command.

## 3. Users and platforms

- Developers and teams running local agents in parallel for development, testing, builds or inference
- Windows, macOS and Linux on amd64 and arm64
- Claude Code, Codex, Antigravity and other MCP `stdio` clients
- Shell agents including GLM, Qwen and DeepSeek wrappers, custom CLIs and local scripts

## 4. Terms

| Term | Definition |
|---|---|
| Slot | One unit of concurrency, such as a build worker, test worker or subagent |
| Task profile | Estimated CPU and memory costs per slot, with an optional aggregate cap for the task type |
| Lease | A grant of N slots to an owner for a time to live (TTL) |
| `max_safe_concurrency` | Maximum **additional** slots available for this type after accounting for existing leases |
| `recommended_concurrency` | Suggested request size at or below the safe maximum, leaving room for other agents |
| `throttle` | True when `max_safe_concurrency` is zero |

A budget is advisory. **Only a successful lease acquisition reserves slots.**

## 5. Functional requirements

P0 items are required for the minimum viable product (MVP). P1 items follow the MVP. Deferred items need demonstrated demand.

F1–F8 and F11–F14 are complete. F9 and F10 are deferred.

| ID | Priority | Feature | Requirement |
|---|---|---|---|
| F1 | P0 | Background sampling | Sample CPU utilization, available memory and free disk space every second. Pause grants on low disk space. Use a 10-second exponential moving average (EMA) for CPU and the smaller of current and smoothed available memory. Apply a hard brake under sustained high CPU load. |
| F2 | P0 | Deterministic budgets | Provide `cpu_heavy`, `mem_heavy`, `io_heavy` and `agent_spawn`. Identical inputs produce the same budget, limiting factor and explanation. |
| F3 | P0 | Short leases | Support acquisition, renewal, release and expiry. Default TTL is 60 seconds, adjustable per request up to a default maximum of 3600 seconds. Allow repeated renewals and partial or strict grants. Account for delays before metrics reflect usage and avoid double counting. |
| F4 | P0 | Shared daemon | Start on demand. All MCP and CLI processes for a user share one daemon. Exit after 30 idle minutes by default, with an option to stay running. |
| F5 | P0 | MCP and CLI | Use `stdio` for MCP. Support `--json` and stable exit codes for CLI queries and leases. |
| F6 | P0 | Managed execution | `pacer run -- <command>` acquires a lease, runs the command, renews periodically and releases on exit. |
| F7 | P0 | Configuration and diagnostics | Provide a configuration file, `status`, `doctor`, `stop` and `lease list`. |
| F8 | P0 | Agent templates | Supply `AGENTS.md`, `SKILL.md` and configuration examples for Claude Code, Codex and Antigravity. |
| F9 | Deferred | Local Streamable HTTP | An MCP HTTP endpoint needs a stable URL, long-lived token and permanent daemon. Revisit when a client requires HTTP. |
| F10 | Deferred | More metric sources | Consider GPU metrics and Netdata when multiple agents need to share a GPU. |
| F11 | P1 | Container limits | Honor cgroup v2 CPU and memory limits. Warn about cgroup v1 in `doctor`. |
| F12 | P1 | History | Record grants, endings and abandoned waits locally without command text. Summarize usage, duration, throttling and timeouts in `pacer stats`. |
| F13 | P1 | Enforcement | Accept pre-execution events in `pacer hook`. Block recognized builds and tests that bypass pacer, explain how to retry, allow execution when pacer is unavailable and record decisions without command text. |
| F14 | P1 | Plugin | Bundle a hook and skill for Claude Code, Codex, Antigravity and Kimi Code. GLM and DeepSeek use the Claude Code integration. |

### Why managed execution matters

An agent blocked on a long command often cannot renew its lease. The lease can expire while the task still runs.

- Wrap commands with `pacer run` so the process renews for the agent.
- For subagents and other work outside the wrapper, acquire a lease directly with a sufficient TTL and release it on completion.

## 6. Nonfunctional requirements

| Area | Target |
|---|---|
| Memory | Daemon RSS or working set below 30 MB after five idle minutes |
| CPU | Five-minute idle average below 0.5% of one logical core |
| Latency | Local HTTP budget request with a running daemon takes under 20 ms at P50 and under 50 ms at P99 |
| Cold start | First call starts the daemon and returns a result within three seconds |
| Deployment | `CGO_ENABLED=0`. No Python, Node.js, Docker or service manager required on the target machine |
| Concurrency | Pass `go test -race` and keep aggregate lease costs within ledger limits |
| Licensing | MIT project with no GPL dependencies |

### Security and privacy

- Listen only on `127.0.0.1`. Require a random bearer token for all API calls.
- Restrict the token file to the current user with Unix mode `0600` or the Windows home directory ACL.
- The daemon never runs user commands. Only `pacer run` invokes the explicit command, without shell interpretation.
- Send no telemetry.

## 7. Outside the MVP

- GUI, system tray icon and long-term history database
- GPU, VRAM, temperature and fan monitoring
- Scheduling across hosts or sharing state between Windows, WSL2 and containers
- Killing processes or imposing resource limits
- Request queues and fairness guarantees. Callers retry when capacity runs out.
- Disk I/O utilization monitoring. The MVP uses a fixed slot cap for `io_heavy`.

## 8. MVP acceptance criteria

| ID | Coverage | Criterion |
|---|---|---|
| A1 | F4 | Build all six combinations of Windows, macOS and Linux with amd64 and arm64 from the same source. |
| A2 | F3, F4, F5 | With a fake provider reporting five logical cores, 0% CPU and ample RAM, the `cpu_heavy` ceiling is four. Five CLI and two MCP clients simultaneously request one slot each. Grant exactly four and return `granted_count: 0` to the other three. |
| A3 | F3 | If a client holding a 60-second lease crashes, recover capacity within two seconds of expiry. |
| A4 | F1 | A single 100% CPU spike leaves the brake off. Five consecutive samples at or above 95% engage it. |
| A5 | F2 | Pass all seven examples in [section 4.6](./IMPLEMENTATION.en.md#46-worked-examples). |
| A6 | F6 | Keep a lease valid throughout a 150-second `pacer run` command, release it immediately afterward and return the child exit code. |
| A7 | F4 | Twenty concurrent cold starts leave one daemon and return valid responses to all clients. |
| A8 | F7 | On invalid configuration, name the offending field and exit with code 2. Never silently use defaults. |
| A9 | F5, F8 | Complete end-to-end workflows with Claude Code over MCP `stdio` and one shell agent over the CLI. |
| A10 | Nonfunctional | Meet section 6 memory, CPU, latency and cold-start targets on at least one physical machine per OS. |
| A11 | Security | Missing or wrong tokens return 401. An `Origin` header or incorrect `Host` returns 403. |
| A12 | F2, F3 | After an idle task has held a lease for over 15 seconds, further requests still respect total ledger limits. |

### Acceptance status

| ID | Status | Evidence |
|---|---|---|
| A1 | Passed | Release workflow builds six binaries |
| A2, A3, A6, A7, A8, A11 | Passed | End-to-end tests in `tests/` run on all three CI platforms |
| A4, A5, A12 | Passed | Unit tests in `internal/broker` |
| A9 | Passed | Claude Code (MCP `stdio`) and Codex (CLI) on Windows |
| A10 | **Partial** | After five idle minutes, a Windows machine measured 12.3 MB and 0.57 ms P99 for budget queries. A macOS machine (arm64, 10 cores) measured 13.5 MB, 0.054% CPU and 0.16 ms P99, with a 1.4 s cold start. A physical Linux measurement is pending. |

Sleep and resume, real Windows console Ctrl+C and task costs for `mem_heavy` and `io_heavy` remain unverified. The plugin blocked commands and agents corrected them in Windows trials with Claude Code, Codex CLI and Antigravity CLI. Kimi Code, Antigravity Desktop and the Antigravity IDE remain untested.
