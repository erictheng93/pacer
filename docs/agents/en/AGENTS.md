<!-- Copy the rules below into your project's AGENTS.md or CLAUDE.md. -->

## Concurrency rules for pacer

Get a pacer lease before starting parallel agents, builds or large test suites.

1. Wrap commands in `pacer run --task <type> --count <n> -- <command>`. Request up to `<n>` workers. Use the literal placeholder `__SLOTS__` for the actual grant, as in `pacer run --task cpu_heavy --count 8 -- make -j__SLOTS__`.
2. For subagents, call `acquire_lease` with `task_type` set to `agent_spawn` and a `ttl_seconds` long enough for the work (up to 3600 by default). Use `pacer lease acquire` if MCP is unavailable.
3. Start at most `granted_count` workers. If the grant is zero, wait at least `retry_after_ms` milliseconds before retrying. Wait for a lease before starting work.
4. If `pacer run` reports `no slots after waiting`, retry later or tell the user. Never bypass pacer on a timeout. If the command cannot use `__SLOTS__`, match `--count` to its fixed worker count. On timeout, halve both together and retry with at least one worker.
5. Release manual leases immediately on completion or failure.
6. Only if pacer itself is unavailable, run one worker and tell the user why. A shortage of slots requires waiting.
7. If the hook blocks a command, follow its instructions and retry with `pacer run`. Use `PACER_SKIP=wrong-match` only for a false positive outside builds, tests, type checks and linting.

| Task type | Use for |
|---|---|
| `cpu_heavy` | Builds, bundling, intensive computation and large static analysis jobs |
| `mem_heavy` | Browser automation and memory-intensive JVM or Node.js tests |
| `io_heavy` | Package installation, file scans and heavy Git or disk operations |
| `agent_spawn` | Starting subagents. Each subagent needs a separate lease for builds or tests. |

For `pacer lease` and `pacer budget`, exit code `3` means retry later, `4` means pacer is unavailable (rule 6), and `6` means the request exceeds capacity. Reduce the request or tell the user before retrying.

For `pacer run`, `124` means the wait timed out. For `125`, read stderr to distinguish a pacer failure from a capacity limit. Once the command starts, pacer returns its exit code. Some shells such as `powershell -Command` map failures to `1`. Use stderr in that case.
