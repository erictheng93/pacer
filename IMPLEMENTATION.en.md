# pacer implementation specification

[繁體中文](./IMPLEMENTATION.md) · **English** · [README](./README.en.md)

This document defines the architecture, algorithms and interface contracts. See the [product requirements](./PRD.en.md) for scope and acceptance criteria.

> **For implementation agents.** Check the installed API with `go doc` before integrating a third-party package. Update examples and tests whenever formulas, defaults or JSON fields change.

## 1. Technology stack

| Component | Choice |
|---|---|
| Go | 1.26.12 or later, `CGO_ENABLED=0` for releases |
| System metrics | `github.com/shirou/gopsutil/v4` |
| MCP | Official `github.com/modelcontextprotocol/go-sdk`, imported only by `internal/mcpserver` |
| System calls | `golang.org/x/sys` for file locks and background processes |
| CLI, HTTP, JSON and logging | Standard packages `flag`, `net/http`, `encoding/json` and `log/slog` |

The dependency requirements checked on December 24, 2026 set the minimum Go version. gopsutil v4.26.11 requires Go 1.26.0 and go-sdk v1.9.1 requires Go 1.25.0. `go.mod` also names a patch release, because CI and the release workflow install exactly that version. Raise it when the standard library gets security fixes; CI checks this with `govulncheck`. See `go.mod` and `go.sum` for pinned dependencies and checksums.

## 2. Architecture

```text
Claude Code / Codex ──stdio──> pacer mcp ──┐
Shell Agent ─────────────────> pacer CLI ──┼─ HTTP 127.0.0.1 ─> pacer daemon
Long command ────────────────> pacer run ──┘                     ├─ Sampler
                                                                ├─ Estimator
                                                                └─ LeaseManager
```

- The daemon alone owns sampling and lease state.
- MCP and CLI clients forward requests. All budget calculations happen in the broker.
- An agent invokes `pacer hook` before execution. The hook checks whether a command uses `pacer run` without acquiring a lease (section 9.3).
- The broker must remain independent of HTTP, CLI and MCP packages.
- The estimator is a pure function of a snapshot, leases, configuration and time.

### Directory layout

```text
pacer/
├── cmd/pacer/main.go
├── internal/
│   ├── broker/
│   │   ├── broker.go            # Mutex and coordination
│   │   ├── sampler.go           # Sampling, EMA and CPU brake
│   │   ├── estimator.go         # Pure budget calculation
│   │   ├── history.go           # Usage events
│   │   └── lease.go             # Lease table
│   ├── cli/
│   │   ├── commands.go          # Commands and output
│   │   ├── doctor.go
│   │   ├── hook.go              # Agent PreToolUse hook
│   │   ├── stats.go             # Usage summaries
│   │   ├── signal_unix.go
│   │   ├── signal_windows.go
│   │   └── run.go               # pacer run
│   ├── config/config.go         # Settings, defaults, validation and paths
│   ├── daemon/
│   │   ├── server.go
│   │   ├── client.go            # Connection and automatic startup
│   │   ├── state.go             # daemon.json, history.jsonl and hook.jsonl
│   │   ├── lock_unix.go
│   │   ├── lock_windows.go
│   │   ├── spawn_unix.go
│   │   └── spawn_windows.go
│   ├── mcpserver/server.go      # MCP tools and schemas
│   ├── protocol/types.go        # Shared JSON types
│   └── provider/
│       ├── provider.go          # MetricsProvider and Snapshot
│       ├── gopsutil.go
│       ├── cgroup.go            # Container CPU and RAM limits
│       └── fake.go              # Test provider
├── docs/
│   ├── USER_MANUAL.md           # User manual (also USER_MANUAL.en.md)
│   └── agents/
│       ├── en/                  # English templates and MCP examples
│       ├── AGENTS.md
│       └── mcp-configs.md
├── .claude-plugin/marketplace.json  # Shared Claude Code and Codex marketplace
├── plugins/pacer/               # Plugin manifests, hooks and skill (section 9.4)
├── scripts/adoption.py          # Estimate adoption and inspect false positives in Claude Code logs
├── tests/                       # End-to-end tests
├── go.mod
├── go.sum
└── Makefile                     # test, race, build-all
```

Inject time with `now func() time.Time`. A separate clock interface is unnecessary. Keep the `MetricsProvider` interface for production and test implementations.

## 3. Sampling

### 3.1 Snapshot

```go
type Snapshot struct {
    At             time.Time
    LogicalCores   float64 // Container quotas can be fractional, e.g. 1.5
    CPUPercent     float64 // 0–100 percent of LogicalCores
    TotalRAMMB     float64
    AvailRAMMB     float64 // Use gopsutil Available. Free excludes reclaimable memory.
    DiskFreeMB     float64 // Least free space across disk_paths
}

type MetricsProvider interface {
    Snapshot(context.Context) (Snapshot, error)
}
```

One MB means 1,048,576 bytes throughout this specification.

**Use `float64` for all capacity arithmetic.** Convert gopsutil's `uint64` values inside the provider. Unsigned subtraction of reserves from available resources could underflow and yield a huge budget.

**Linux containers with cgroup v2.** Apply the strictest visible constraint from the current cgroup and its ancestors.

- Logical cores equal the minimum of the host count and each `cpu.max` quota.
- Available cores equal the minimum of host idle cores and each quota minus actual usage from `cpu.stat`. Convert that result to `CPUPercent` so the standard EMA and brake logic still apply.
- Limit total RAM by the lowest `memory.max`. Limit available RAM by the smallest `memory.max − (memory.current − inactive_file)`.
- Missing files and `max` indicate no limit at that level. If an existing limit is unreadable, fail the sample. Falling back to host values would overstate capacity.

Avoid load average on every platform. On Windows, gopsutil can initially report zero and may silently return zero if performance counter creation fails, making a busy machine look idle.

### 3.2 Exponential moving average

- Sample every second. Set `α = 2 / (ema_window_seconds + 1)`. A ten-second window gives `α ≈ 0.1818`.
- Apply `ema = α × current + (1 − α) × previous` to CPU utilization and available RAM.
- Use `min(EMA, current)` for available RAM in the budget.

**Warm-up.** Before serving requests, collect five valid samples 200 ms apart. Initialize each EMA to the arithmetic mean. Discard the first CPU reading if it only establishes the baseline for a delta.

**Interrupted sampling**

- Collect samples outside the broker mutex. Acquire the lock only to update the snapshot.
- On a single failure, retain the previous snapshot and log the error.
- If the last successful sample is older than ten seconds, pause grants with `limiting_factor` set to `metrics_unavailable`.
- If more than ten seconds pass between successful samples, such as across sleep, repeat warm-up and pause grants until it completes.

### 3.3 CPU hard brake

- Engage after five consecutive instantaneous readings at or above 95%.
- Release after three consecutive readings below 85%.
- Configure both thresholds and sample counts under `burst_guard`.
- While engaged, set `max_safe_concurrency` to zero for every profile. Existing leases can still be renewed or released.

## 4. Budget calculation

### 4.1 Default task profiles

| Task | Cores per slot | RAM per slot | Aggregate cap | Workload |
|---|---:|---:|---:|---|
| `cpu_heavy` | 1.0 | 512 MB | Unlimited | Builds, bundling and computation |
| `mem_heavy` | 1.0 | 3072 MB | 4 | Browser automation and memory-intensive JVM or Node.js tests |
| `io_heavy` | 1.5 | 1024 MB | 6 | Package installation, scans and heavy Git or disk operations |
| `agent_spawn` | 0.5 | 256 MB | 6 | Starting a subagent |

`max_concurrency` caps the **sum across all active leases of a type**. Zero means unlimited.

> We calibrated `cpu_heavy` on one Go project and `io_heavy` on package installs, and measured only idle subagents for `agent_spawn`. The `mem_heavy` default remains uncalibrated. Measure TypeScript, Rust and C++ builds before choosing higher memory estimates or switching to `mem_heavy`.

**CPU workload measurements.** We built pacer itself with Go 1.26 and 24 logical cores, once per setting. N is the value in `go -p N`. Peak memory measures committed memory across the Windows process tree or anonymous memory in the Linux container.

| Work | N | Peak memory | Average cores |
|---|---:|---:|---:|
| Windows full rebuild | 1 | 425 MB | 0.57 |
| | 2 | 532 MB | 0.97 |
| | 4 | 570 MB | 1.45 |
| | 8 | 1056 MB | 2.63 |
| Linux compile and link all tests with `-race` | 1 | 524 MB | 0.77 |
| | 4 | 414 MB | 1.30 |
| | 8 | 515 MB | 2.69 |

One worker peaked at 425–524 MB. Additional workers added much less, making 512 MB per slot conservative for parallel builds. The estimate stays at one core per slot to cover spikes.

**Package install measurements.** On Windows with 24 logical cores, we installed one set of dependencies from a lockfile (about 800 to 900 Node packages, or 160 for Composer) without install scripts. The table shows the median of three runs. Memory is the peak resident size of the process tree, unlike the committed memory above. Only about 2 to 5 GB were free at the time, so the values may be low.

| Tool | Cache | Peak memory | Average cores |
|---|---|---:|---:|
| npm 12.2 | Empty | 449 MB | 2.28 |
| | Filled | 1034 MB | 1.95 |
| pnpm 10.26 | Empty | 1370 MB | 4.67 |
| | Filled | 679 MB | 2.21 |
| Bun 1.4 | Empty | 219 MB | 0.58 |
| | Filled | 23 MB | 0.24 |
| Composer 2.11 | Empty | 225 MB | 0.56 |
| | Filled | 213 MB | 0.79 |

One slot stands for one install. 1024 MB roughly covers npm and pnpm with a filled cache; pnpm exceeds it when downloading. The estimate of 1.5 cores is close to the average. With 2, a dual-core computer could never grant a slot after the reserve. Disk throughput was not measured, so the cap of six slots remains an estimate, as do the costs of file scans and Git operations.

**Subagent measurements.** In one Windows run with Claude Code 2.1.358, three waiting subagents shared the parent process. Committed memory stayed at 328–343 MB with no discernible increase. The 256 MB allowance provides headroom for conversation growth and small commands.

For agents in separate processes such as standalone `claude` or `codex` sessions, configure a custom profile. The entire session including child processes such as MCP servers used about 1 GB in the same measurement.

`agent_spawn` covers only the subagent itself. Builds and tests need their own leases.

### 4.2 System reserves

- CPU uses `cpu_reserve = logical_cores × reserve.cpu_pct / 100`, default 20%.
- Memory uses `ram_reserve = min(reserve.ram_mb, total_ram × 20%)`, default 1024 MB. The minimum avoids excessive reserves on small machines and discontinuities near the threshold.
- Pause **all** grants if free space on any monitored path falls below `reserve.disk_free_mb`, default 4096 MB.

When the cap reduces the RAM reserve, `doctor` must display the effective value.

### 4.3 Formulas

For each active lease `i`, compute the following for CPU and RAM separately.

```text
cost_i    = slot_count × cost_per_slot
ramp_i    = clamp(lease_age_seconds / lease_ramp_seconds, 0, 1)   # default 15 seconds
pending_i = cost_i × (1 − ramp_i)
```

Age starts at the original grant. Renewals preserve it. Apply the smaller of the two limits for each resource.

```text
cpu_ledger   = logical_cores − cpu_reserve − Σ cpu_cost
cpu_measured = logical_cores − cpu_reserve − logical_cores × cpu_ema% − Σ cpu_pending
cpu_free     = max(0, min(cpu_ledger, cpu_measured))

ram_ledger   = total_ram − ram_reserve − Σ ram_cost
ram_measured = min(avail_ram_ema, avail_ram_now) − ram_reserve − Σ ram_pending
ram_free     = max(0, min(ram_ledger, ram_measured))
```

- The **ledger limit** keeps total estimated costs within capacity even for long-idle leases.
- The **measured limit** accounts for other programs. As new work becomes visible in the metrics, the pending deduction gradually disappears to avoid counting it twice.

Both limits are necessary. After the ramp ends, measurements alone would let the broker grant capacity already held by idle leases.

```text
cpu_slots = floor(cpu_free / profile.cpu_cores + 1e-9)
ram_slots = floor(ram_free / profile.ram_mb + 1e-9)
cap_slots = max(0, profile.max_concurrency − granted_slots_of_type)   # omit if unlimited

max_safe    = min(cpu_slots, ram_slots, cap_slots)
              # zero under CPU brake, low disk space or missing metrics
recommended = 0                                 if max_safe = 0
              max(1, floor(max_safe × 0.75))    otherwise
throttle    = (max_safe == 0)
```

### 4.4 Limiting factor

Always report the factor that determines `max_safe`, even when `throttle` is false. Break ties in this order.

1. `metrics_unavailable`
2. `cpu_brake`
3. `capacity` when the ledger cannot fit even one slot on an otherwise idle machine with no leases
4. `disk`
5. `ram`
6. `cpu`
7. `profile_cap`

### 4.5 Retry delay

Set `retry_after_ms` to zero when slots are available or the limiting factor is `capacity`. Otherwise use `5000`.

When a strict request (`allow_partial: false`) cannot be fulfilled, return `throttle: true` and `retry_after_ms: 5000` even if a budget query shows some available slots.

### 4.6 Worked examples

Every row must have a test.

| Case | Cores | Total RAM | CPU EMA | Available RAM | Active leases | Age | Task | CPU free | RAM free | `max_safe` | `recommended` | `limiting_factor` |
|---|---:|---:|---:|---:|---|---:|---|---:|---:|---:|---:|---|
| A Steady load | 10 | 16384 | 30% | 9216 | `agent_spawn` × 1 | 60 | `cpu_heavy` | 5.0 | 8192.0 | 5 | 3 | `cpu` |
| B New grant | 10 | 16384 | 10% | 12000 | `cpu_heavy` × 2 | 3 | `cpu_heavy` | 5.4 | 10156.8 | 5 | 3 | `cpu` |
| C Low RAM | 8 | 16384 | 20% | 4000 | None | 0 | `mem_heavy` | 4.8 | 2976.0 | 0 | 0 | `ram` |
| D Idle lease | 10 | 16384 | 0% | 14000 | `cpu_heavy` × 8 | 60 | `cpu_heavy` | 0.0 | 11264.0 | 0 | 0 | `cpu` |
| E RAM below reserve | 8 | 16384 | 20% | 900 | None | 0 | `cpu_heavy` | 4.8 | 0.0 | 0 | 0 | `ram` |
| F Profile at cap | 64 | 131072 | 25% | 100000 | `io_heavy` × 6 | 60 | `io_heavy` | 35.2 | 98976.0 | 0 | 0 | `profile_cap` |
| G 4 GB machine | 4 | 4096 | 20% | 2048 | None | 0 | `cpu_heavy` | 2.4 | 1228.8 | 2 | 1 | `ram` |

RAM is in MB, age in seconds and CPU availability in cores. Each example uses default settings, sufficient disk space, an inactive CPU brake and instantaneous available RAM equal to its EMA.

### 4.7 Known limitations

- A task that starts heavy work after its ramp can temporarily inflate measured availability. The ledger limit still applies.
- Actual usage above a profile estimate only affects the measured limit once samples reflect it.
- Container support covers cgroup v2 `cpu.max` and `memory.max`. It ignores cpusets and `memory.high`. In cgroup v1 containers, pacer sees host metrics and `doctor` warns the user.

## 5. Leases

### 5.1 State and atomicity

The only live state is `active`. Remove leases from the table on release or expiry.

Hold the **same mutex** while pruning expired leases, checking `idempotency_key`, computing the budget and inserting the lease. Never unlock between checking capacity and recording the grant.

Prune before every budget or lease operation, including renewals, and once a second in the background.

### 5.2 Rules

- With `allow_partial: true` (default), grant `min(requested_count, max_safe)`.
- With `allow_partial: false`, grant nothing if `max_safe` is below `requested_count`.
- The minimum request is one slot when partial grants are allowed, otherwise `requested_count`. If it exceeds the idle machine's ledger ceiling or the profile's `max_concurrency`, return `profile_exceeds_capacity`. Retrying unchanged cannot succeed.
- TTL ranges from 10 seconds to `max_lease_ttl_seconds`. The ceiling applies per renewal. A lease can be renewed indefinitely.
- Renewal sets expiry to `now + TTL`. An explicit TTL replaces the current value, otherwise reuse it. Renewal preserves the slot count and works during a CPU brake.
- Renewing an expired or missing lease returns `lease_not_found`.
- Release is idempotent. Releasing a missing lease succeeds with `released: false`.
- An optional `idempotency_key` maps to a live grant. Identical parameters return the original lease. Different parameters return `idempotency_key_conflict`. Ungranted requests create no entry.
- Automatic acquisition retries by internal clients must reuse an `idempotency_key`. Generate one if the caller supplies none.
- Generate each `lease_id` from 16 bytes of `crypto/rand` output encoded as hexadecimal.

### 5.3 Daemon restarts

Leases live in memory and disappear on restart. Measurements still capture ongoing work. When renewal returns `lease_not_found`, acquire a new lease.

## 6. Daemon lifecycle

### 6.1 State directory

All platforms default to `os.UserHomeDir()/.pacer`. The `PACER_HOME` environment variable overrides the entire directory. Each directory has an independent daemon with no cross-directory coordination. Reserve overrides for test isolation.

| File | Purpose |
|---|---|
| `config.json` | Optional user settings |
| `daemon.json` | `pid`, `port`, `token`, `version` and `api_version` |
| `daemon.lock` | OS file lock held throughout the daemon's lifetime |
| `pacer.log` | Lifecycle and errors, truncated at startup. Never log tokens. |
| `history.jsonl` | Usage records retained across restarts (section 6.5) |
| `hook.jsonl` | Decisions written by the hook process (section 9.3) |

Use Unix mode `0700` for directories and `0600` for files. On Windows, Go's `Chmod` affects only the read-only attribute. Rely on ACLs inherited from the user's home directory. If `PACER_HOME` is outside it, `doctor` must warn the user.

### 6.2 Startup

1. Probe `daemon.lock` with a shared lock so only an exclusive daemon lock causes contention. This prevents clients mistaking each other for a daemon. Read `daemon.json` and send requests only when the daemon holds the lock. Otherwise treat it as stale to avoid sending the token to a different process that inherited the port. Call `GET /v1/health` with a 500 ms timeout and validate `service` and `api_version` in addition to HTTP 200.
2. If the probe fails, validate configuration. On invalid settings, report the field and exit with code 2.
3. Start `pacer daemon` with valid settings. Retry every 50 ms for up to five seconds.
4. Acquire the file lock with `Flock` on Unix or `LockFileEx` on Windows. On success, remove stale `daemon.json` immediately. On contention, exit successfully and leave the state file alone.
5. Listen on `127.0.0.1:0`, generate a fresh 32-byte token, complete warm-up and publish `daemon.json` by renaming a temporary file.
6. If the client receives 401, reread `daemon.json` once and retry once.

A PID alone cannot prove liveness because operating systems reuse PIDs.

### 6.3 Background processes

The `pacer daemon` command runs in the foreground. Its launching client detaches it from the terminal.

- Use the state directory as the working directory to avoid holding the project folder open.
- On Unix, use `Setsid`.
- On Windows, use `DETACHED_PROCESS`, `CREATE_NEW_PROCESS_GROUP` and `CREATE_BREAKAWAY_FROM_JOB`. If the Job Object prevents breakaway, retry without the last flag. The daemon may then exit with its parent and restart on demand.
- Clients need only read access to the state directory when the daemon is running. This permits read-only sandboxes.
- When an agent sandbox blocks background processes or localhost access, return code 4 and suggest running `pacer status` outside the sandbox. Check this in `doctor`.

### 6.4 Shutdown and versions

- Exit when no leases are active and no requests have arrived for `idle_shutdown_seconds` (default 1800). Set it to zero to stay running.
- Check size and modification time of `config.json` and the executable every second. After a change, exit once all leases end. The next call starts the updated daemon. While waiting, `/v1/health` reports `restart_pending: true` and `doctor` warns.
- Refuse `pacer stop` when leases are active unless `--force` is present.
- Increment the integer `api_version` for incompatible changes. Keep `/v1/health` and `/v1/shutdown` compatible across versions.
- For a version mismatch, a newer client stops and restarts an older daemon when there are no active leases. If leases remain or the client is older, return code 4 and explain the mismatch.

### 6.5 Usage history

The daemon appends one JSON object per line to `history.jsonl` with mode `0600`. A sandboxed CLI may lack write access to the state directory.

| `event` | When | Main fields |
|---|---|---|
| `granted` | Immediately, once per granted lease | `requested_count`, `granted_count`, `waited_seconds` and `limiting_factor` if reduced |
| `ended` | Lease ends | `held_seconds` and `end` set to `released`, `expired` or `daemon_stopped` |
| `gave_up` | No further request within 60 seconds of denial | `waited_seconds` and `limiting_factor` |

- All records include `time` in UTC, `task_type`, `owner` and `avail_ram_mb`. For `ended` use the minimum available RAM during the lease. For `gave_up` use the last denial time.
- Omit command text and `lease_id`.
- Merge consecutive denials for the same `owner` and `task_type` into one wait so frequent retries count once.
- Write grants immediately. A forced shutdown can lose the ending event but preserves the usage count.
- Warn on write failures and continue granting.
- Exclude repeated idempotent acquisitions, budget queries and nested `pacer run` calls that skip acquisition.
- History grows by about 0.5 KB per use without automatic trimming. Users may delete it at any time.

`pacer stats` reads the file directly without requiring a daemon. `total_uses`, `first_used` and `last_used` span the entire file. Other fields cover the last `--days` local calendar days including today (default 30). Skip malformed lines and count them in `unreadable_lines`.

### 6.6 Managed command measurements (development builds)

After replacing `__SLOTS__`, `pacer run` checks known worker flags against the actual grant. Warn on stderr if a limit exceeds the grant or a parallel tool lacks a verifiable limit. For package scripts, ask the caller to check the underlying tool. Leave execution and arguments unchanged.

The daemon appends events to `runs.jsonl` (0600). Each includes UTC `time`, a random `run_id`, `task_type`, a recognized `tool` category or `other`, and `granted_count`. Omit command lines, paths, PIDs and lease IDs.

- Send `started` only after the child starts. The `runs_started` field of `stats --json` counts these events within the selected days. Renewals, reacquisitions and nested commands sharing the outer lease do not add starts.
- The `usage` field of `stats --json` groups the runs that finished within the selected days by `task_type` and `tool`: `runs`, `median_ram_mb` and `max_ram_mb` (each run's peak divided by its slots) and `cpu_cores` (total CPU seconds divided by the sum of slots times run time). Runs without a start or a memory sample are left out.
- Send `finished` on exit. Its `usage` contains `samples`, `peak_rss_mb` (MiB or null without samples) and `cpu_seconds` (user plus system). Every 250 ms sum the resident sizes across the process tree and retain the highest sum. For CPU, sum the highest readings per PID and creation time. On Windows replace the root reading with its final CPU time. On Unix use the larger of the sampled sum and wait accounting to avoid double counting.
- Short-lived processes, shared memory, external services and read failures affect accuracy. Abrupt shutdown can leave a start without a finish. Log failures warn without retries or changes to exit codes. Measurements have no effect on grants.

Set `PACER_COMPARE=1` and run `go test -count=1 -run '^TestCompareBuilds$' -v ./tests` from the repository root to compare elapsed time and combined peak memory for two concurrent full rebuilds. Use isolated state, up to two workers per build in both arms and the default policy in paced runs. The order is off, on, on, off. Results exclude daemon warm-up and the separate daemon's memory.

#### First build comparison

2026-12-28 on Windows amd64 with 24 logical cores, about 16 GiB of RAM and Go 1.26.0. Each trial launched two concurrent `go build -a` commands with `GOMAXPROCS=2` per build. An external sampler observed both process trees every 250 ms.

| Trial | Pacing | Build `-p` settings | Batch time (s) | Combined sampled peak RSS (MiB) |
|---|---|---|---:|---:|
| 1 | Off | 2, 2 | 13.39 | 634.3 |
| 2 | On | 1, 1 | 24.44 | 513.1 |
| 3 | On | 2, 1 | 26.40 | 477.2 |
| 4 | Off | 2, 2 | 16.02 | 580.6 |

With pacing, mean peak RSS was about 18% lower and mean elapsed time about 73% longer. Each arm had only two trials with uncontrolled background load. The experiment did not measure interactive latency or system-wide memory pressure. These results describe the trade-off for this run and are insufficient to tune defaults.

## 7. HTTP API

Only pacer's own clients use this API. Require `Authorization: Bearer <token>` on all endpoints and compare tokens in constant time. Require `Host` to equal `127.0.0.1:<port>`. Reject requests containing `Origin`. Limit request bodies to 64 KB.

| Method and path | Purpose |
|---|---|
| `GET /v1/health` | `service` (always `pacer`), `version`, `api_version`, `pid`, `uptime_seconds` and `restart_pending` |
| `GET /v1/status` | Metrics, brake state and lease summary |
| `GET /v1/budget?task_type=cpu_heavy` | Query budget |
| `GET /v1/leases` | List leases |
| `POST /v1/leases` | Acquire a lease |
| `POST /v1/runs` | Append one managed command event (section 6.6) |
| `POST /v1/leases/{id}/renew` | Renew |
| `DELETE /v1/leases/{id}` | Release |
| `POST /v1/shutdown` | Stop the daemon with body `{"force": false}` |

### 7.1 Budget response

Case A from section 4.6 produces the following response.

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

`reason` is for human readers. Clients must never parse its contents.

### 7.2 Acquire a lease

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

| Field | Required | Constraint |
|---|---|---|
| `task_type` | Yes | Built-in or configured type |
| `requested_count` | Yes | 1–256 |
| `owner` | Yes | 1–128 characters |
| `ttl_seconds` | No | 10 to `max_lease_ttl_seconds`, defaults to configured TTL |
| `allow_partial` | No | Defaults to `true` |
| `idempotency_key` | No | 1–128 characters |

Example successful grant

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

A temporary shortage is a normal HTTP 200 result with `lease_id: null`, `expires_at: null`, `granted_count: 0`, `partial: false` and `throttle: true`. Set `partial` to true when granting some of the requested slots.

### 7.3 Other responses

Renewals accept an optional request body such as `{"ttl_seconds": 120}`.

| Operation | Response fields |
|---|---|
| Renew | `lease_id`, `granted_count`, `ttl_seconds`, `expires_at` |
| Release | `lease_id`, `released` |
| List | `{"leases": [...]}` with `lease_id`, `owner`, `task_type`, `granted_count`, `age_seconds` and `remaining_ttl_seconds` per item |
| Status | `version`, `uptime_seconds`, `logical_cores`, `cpu_current_pct`, `cpu_ema_pct`, `total_ram_mb`, `avail_ram_current_mb`, `avail_ram_ema_mb`, `effective_reserve_ram_mb`, `disk_free_mb`, `sample_age_ms`, `cpu_brake_active`, `active_leases_count` |

### 7.4 Errors

```json
{"error": {"code": "invalid_argument", "message": "requested_count must be between 1 and 256"}}
```

| HTTP | `code` |
|---:|---|
| 400 | `invalid_argument` |
| 401 | `unauthorized` |
| 403 | `forbidden` |
| 404 | `lease_not_found` |
| 409 | `idempotency_key_conflict`, `active_leases` |
| 422 | `profile_exceeds_capacity` |
| 500 | `internal` |

## 8. MCP

`pacer mcp` exposes four tools with the same fields as the HTTP API.

| Tool | Input |
|---|---|
| `get_concurrency_budget` | `task_type` |
| `acquire_lease` | Fields from section 7.2 |
| `renew_lease` | `lease_id` and optional `ttl_seconds` |
| `release_lease` | `lease_id` |

- A temporary shortage is a normal result. Set `isError: true` only for section 7.4 errors or a daemon connection failure.
- Reserve stdout for MCP messages. Log to stderr.
- Budget and acquisition both require `task_type`. At startup, read configured types into an enum and include each profile's `description` in the field documentation.
- Keep raw metrics and lease lists in `pacer status` and `pacer lease list`. Exposing them as tools could encourage model-based concurrency guesses or disclose other agents' lease IDs.
- The `acquire_lease` description must recommend `pacer run` for shell commands and a sufficient `ttl_seconds` when periodic renewal is impossible.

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
          # Replace __SLOTS__ in arguments with the grant
pacer status  [--json]
pacer stats   [--days <n>] [--json]
pacer doctor  [--json]
pacer stop    [--force] [--json]
pacer hook [--agent <name>]   # Invoked by an agent PreToolUse hook
pacer mcp
pacer daemon          # Internal, normally started automatically
pacer version
```

With `--json`, stdout contains exactly one JSON object. Errors use the format in section 7.4. `--strict` means `allow_partial: false`.

### 9.1 Exit codes

| Code | Meaning |
|---:|---|
| 0 | Success |
| 1 | Internal error |
| 2 | Invalid arguments or configuration |
| 3 | Insufficient slots (`throttle: true`). Partial grants count as success. |
| 4 | Unavailable daemon, incompatible version or shutdown refused because leases remain |
| 5 | Missing or expired lease |
| 6 | Request exceeds machine capacity. Retrying unchanged cannot succeed. |

Go's `flag.ExitOnError` and panics both use code 2. Never use 2 for throttling, or scripts could retry argument errors indefinitely.

`doctor` displays configuration with defaults applied and checks settings, permissions, connectivity and the container environment. Warn when the running daemon has pending changes or differs in version from the CLI. Return 1 for any failed check and 0 for warnings alone.

### 9.2 pacer run

- Defaults are `--count 1`, `--wait 60s` and `--owner run-<pid>`.
- Require the full `--count` by default because commands often specify fixed concurrency such as `make -j4`. With explicit `--allow-partial` and no placeholder, the command must read `PACER_GRANTED_COUNT`.
- Replace every `__SLOTS__` in command arguments with the grant. Using this placeholder enables partial grants by default. Override with `--allow-partial=false`. PowerShell treats braces in alternatives such as `{slots}` as a script block.
- On shortage, retry according to `retry_after_ms` with a maximum interval of one second until `--wait` expires. Agents receive a five-second suggestion. Cheap local checks allow the wrapper to use released slots sooner.
- Run the command directly without a shell. Inherit stdin, stdout and stderr. Direct pacer's messages to stderr.
- Renew every `TTL / 3`. On `lease_not_found`, reacquire. If that fails, warn and retry next cycle while leaving the command running.
- Release on completion, interruption or launch failure. On Unix, forward SIGTERM. Forward SIGINT only when pacer is outside the terminal's foreground process group. The terminal already sends Ctrl+C to foreground children and duplicates can skip cleanup. On Windows, the console delivers Ctrl+C and pacer waits for the child.
- Set `PACER_LEASE_ID`, `PACER_GRANTED_COUNT` and `PACER_TASK_TYPE` for the child.
- For nested commands with `PACER_LEASE_ID` and a task type other than `agent_spawn`, reuse the outer lease to avoid deadlock. Warn if `--count` exceeds the outer `PACER_GRANTED_COUNT`. Cap `__SLOTS__` at the outer grant. Fixed worker counts cannot be constrained.

Return the child's exit code once the command starts. Before launch use these codes.

| Code | Meaning |
|---:|---|
| 124 | Timed out waiting for slots. For strict requests suggest `__SLOTS__`. |
| 125 | pacer failure, including invalid arguments, unavailable daemon or request beyond capacity |
| 126 | Command found but execution failed |
| 127 | Command missing |

### 9.3 pacer hook

Read an agent's `PreToolUse` event from stdin and inspect `tool_input.command`.

- Split the command line into commands. Remove wrappers such as `timeout`, `npx`, `pnpm exec` and environment assignments before matching program and subcommand. Ignore quoted text, comments and heredoc contents. Also inspect the text of `bash -c` and commands handed to a script, such as `bash slot.sh pnpm test`. Heavy commands inside a container or WSL match the rule `docker run`, `docker exec` or `wsl`, because pacer must wrap the outer command. Do not read script files or inspect shell functions or `powershell -Command`.
- To block a command, return `permissionDecision: "deny"` with instructions to retry. Rewriting would require `allow`, bypassing the agent's permission prompt.
- To let a command through, print nothing so the usual permission checks still apply.
- For Antigravity, read `toolCall.args.CommandLine`. Return `{"decision":"deny","reason":"..."}` for denials and `{}` to pass through. Empty output triggers an error in this client.
- Before enabling the hook, install the renumbered v0.1.0 release and check `pacer hook --help`. Some early builds lack this subcommand and can block every command by returning code 2.
- Let commands through on malformed input or failure to reach the daemon within eight seconds. Never return code 2, which agents interpret as denial. Return 1 for argument errors.
- Contact the daemon only for a potential denial. Start it if needed so a subsequent sandboxed `pacer run` can connect.
- A command containing `PACER_SKIP=<reason>` passes through and records the reason. `wrong-match` indicates a false positive.

Append one line per matched command to `hook.jsonl`.

| Field | Meaning |
|---|---|
| `outcome` | `paced` (attempted before permission checks), `blocked`, `skipped` or `unavailable` (allowed because pacer failed) |
| `rule` | Matched rule such as `go test`, or `other` for other commands under `pacer run` |
| `reason` | Value of `PACER_SKIP` |
| `agent`, `project` | Value of `--agent` and project directory name from `CLAUDE_PROJECT_DIR` or, if absent, `cwd` |
| `session_id`, `tool_use_id` | Keys for recovering the original command from the agent's own conversation logs |

Omit command text. Attempted adoption equals `paced / (paced + skipped − wrong_match + unavailable)`. Exclude blocked attempts. This ratio cannot establish command starts or compliance with the grant.

### 9.4 Plugin

The agents share `plugins/pacer/` and its `skills/pacer/SKILL.md`. Each reads its own manifest and hook configuration.

| Agent | Manifest | Hooks |
|---|---|---|
| Claude Code | `.claude-plugin/plugin.json` | `hooks/hooks.json` |
| Codex | `.codex-plugin/plugin.json` | `hooks/codex.json` |
| Antigravity | `.antigravity-plugin/plugin.json` | `hooks.json` |
| Kimi Code | `.kimi-plugin/plugin.json` | Embedded in the manifest |

- Keep hook definitions separate. Claude Code uses `command` with `args`. The other agents read only a command string. Given the Claude Code entry, Codex would run `pacer` without arguments, returning code 2 and blocking every command.
- The plugin requires a separately installed `pacer` executable on `PATH`.
- Tests require identical versions across the four manifests. The release workflow checks that the version matches the release tag.

## 10. Configuration

All fields in `~/.pacer/config.json` are optional. The full defaults below preserve the original Chinese `description` strings. See [the profile table](#41-default-task-profiles) for their English meanings.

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

- Use all defaults when the file is absent. For partial files, apply defaults to omitted fields.
- Reject malformed files, invalid values, `null` and unknown fields. Report errors without silently substituting defaults.
- With empty `disk_paths`, monitor the disk containing the home directory. Add paths for projects on other disks.
- Merge `profiles` by name, overriding individual fields. Custom profiles require `cpu_cores` and `ram_mb`.
- Validate all settings.
  - Require positive `cpu_cores` and `ram_mb` costs and nonnegative `max_concurrency`.
  - Require `0 ≤ reserve.cpu_pct < 100` and nonnegative remaining reserves.
  - Require `0 < cpu_resume_pct < cpu_stop_pct ≤ 100` and positive sample counts.
  - Require `10 ≤ default_lease_ttl_seconds ≤ max_lease_ttl_seconds ≤ 86400`.
  - Require positive `ema_window_seconds` and `lease_ramp_seconds` and nonnegative `idle_shutdown_seconds`.
- The daemon reads settings only at startup and restarts after changes when leases end (section 6.4). Restart the MCP client to refresh the task list.

Keep the sampling interval fixed because it determines EMA and brake timing. The OS assigns the listening port, recorded in `daemon.json`.

## 11. Tests

| Area | Required coverage |
|---|---|
| Config | Missing file, partial fields, unknown fields, invalid values and profile merging |
| Estimator | Seven cases in section 4.6, limiting factors and precedence, `capacity` on small machines |
| Sampler | EMA, warm-up, isolated spikes, brake engagement and release, interruptions and repeat warm-up |
| Lease | Renewal, expiry, repeated release, idempotency, `allow_partial`, concurrent requests within limits and idle leases beyond the ramp |
| Daemon | Concurrent cold starts, stale `daemon.json`, 401 retry, version mismatch, `Host` and `Origin` checks |
| CLI | Every exit code and one object decodable by `encoding/json` for every `--json` response |
| `pacer run` | Exit codes, renewal, daemon restart, wait timeout and nesting |
| `pacer hook` | Compound commands, heredocs, wrappers, false positives, blocking, pass-through, failures allowing execution without code 2, command privacy and statistics |
| Plugin | Matching names and versions in all four manifests, actual execution of each configured command with a denial check |
| MCP | Four tool schemas, shortages and errors, JSON-RPC only on stdout |

Integration tests start the daemon in the test process with `FakeProvider`, set `PACER_HOME` to a temporary directory and launch real CLI and MCP processes. The production binary offers no switch to enable fake metrics.

The release workflow runs the same CI first and publishes only if every job passes. CI runs `go test ./...` on Windows, macOS and Linux and `go test -race ./...` on at least Linux. Windows and Linux race detection requires CGO and a C compiler. Keep CGO enabled for that job. Developers without a C compiler must check the CI race result.

## 12. Implementation sequence

| Milestone | Deliverables | Completion criteria |
|---|---|---|
| M1 Core | `config`, `provider`, `broker` | Config, estimator, sampler and lease tests, A4, A5, A12 |
| M2 Daemon | HTTP API, locking, background startup and security checks | Daemon tests, 20 simultaneous cold starts with test clients, A11 |
| M3 CLI | Queries, leases, diagnostics and `pacer run` | CLI and managed command tests, A3, A6, A7, A8 |
| M4 MCP and templates | Four tools and `docs/agents/` | MCP tests, A2, A9 |
| M5 Release | Six builds, CI, profile calibration and hardware measurements | A1, A10 |

Pass each milestone's tests, including race detection, before proceeding. M1 through M4 are complete. M5 still needs a physical Linux measurement and calibration of `mem_heavy`. See [acceptance status](./PRD.en.md#acceptance-status).
