---
name: pacer
description: Get a lease before resource-intensive local work such as starting subagents, parallel builds, bundling, large test suites, browser automation, package installation or file scans. Use this skill to handle throttling, partial grants and pacer errors.
---

# Pace local work with pacer

pacer grants short leases based on available CPU, RAM and disk space. Acquire a lease before starting work.

## Choose a task type

| Task type | Use for |
|---|---|
| `cpu_heavy` | Builds, bundling, intensive computation and large static analysis jobs |
| `mem_heavy` | Browser automation and memory-intensive JVM or Node.js tests |
| `io_heavy` | Package installation, file scans and heavy Git or disk operations |
| `agent_spawn` | Starting subagents. Each subagent needs a separate lease for builds or tests. |

Users can add profiles. Check the MCP tool's `task_type` enum for the current list.

## Run shell commands with pacer run

Prefer managed execution. pacer handles acquisition, renewal and release.

```bash
pacer run --task cpu_heavy --count 8 -- make -j__SLOTS__
```

- Set `--count` to the desired concurrency. With `__SLOTS__` in the arguments, pacer substitutes the actual grant and runs as soon as one slot is available.
- With zero slots, the default wait is 60 seconds. Add `--wait 10m` to wait longer.
- For fixed concurrency such as `make -j4`, set `--count` to the same number. The command requires a full grant.
- If the program reads concurrency from the environment, add `--allow-partial` and have it read `PACER_GRANTED_COUNT`.
- A single memory-intensive program such as `vue-tsc` can use about 1.1 GB. Request `--count 2` to reserve more RAM.

## Manage leases for subagents and other work outside the shell

1. Call `acquire_lease` with `task_type: "agent_spawn"`, `requested_count`, `owner` and `ttl_seconds`.
2. Start only `granted_count` subagents.
3. Call `renew_lease` before expiry if the work lasts longer. If you cannot renew while waiting, request enough time up front. The default maximum is 3600 seconds.
4. Call `release_lease` on completion or failure.

- Each release covers the whole lease. Acquire a separate lease per subagent if they need to release independently.
- Subagents need additional leases for builds and tests.
- Include an `idempotency_key` if you may resend a request.
- Use `get_concurrency_budget` for batch planning. It reserves no slots.
- Without MCP, use `pacer lease acquire`, `pacer lease renew` and `pacer lease release` with `--json`.

## Handle responses

| Result | Action |
|---|---|
| `granted_count: 0` and `throttle: true` | Wait at least `retry_after_ms` milliseconds before retrying. Do light work meanwhile. If this persists, report the `reason` to the user. |
| `partial: true` | Start only `granted_count` workers. Request the rest in another lease after slots are released. |
| `profile_exceeds_capacity` | Reduce `requested_count` or set `allow_partial: true`. If even one slot cannot fit, stop and tell the user. |
| Budget reports `limiting_factor: "capacity"` | Even one slot cannot fit on this machine. Stop retrying and tell the user. |
| `lease_not_found` | The lease expired or the daemon restarted. Acquire a new lease. |
| `invalid_argument` or `idempotency_key_conflict` | Correct the arguments using the error message. |
| Hook blocks a command | Follow the instructions and use `pacer run` with the literal `__SLOTS__`. Use `PACER_SKIP=wrong-match` only for a false positive outside builds, tests, type checks and linting. |
| pacer unavailable | Follow the fallback below. |

## When pacer is unavailable

Treat a missing executable with no usable MCP tool, an `internal` tool error or CLI exit code `4` as unavailability. A shortage of slots requires waiting.

If pacer is unavailable, run one worker and tell the user why. Suggest `pacer doctor`. A sandbox may need the daemon started outside it with `pacer status`.

For `pacer run`, read stderr on `125` to distinguish failure from exceeding capacity. On `124`, the wait timed out. Retry later or tell the user. For fixed concurrency, halve both `--count` and the command's worker count together, keeping at least one worker. If the shell maps errors to `1`, as `powershell -Command` can, use stderr.
