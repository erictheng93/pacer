# pacer user manual

[繁體中文](./USER_MANUAL.md) · **English** · [README](../README.en.md)

Allow about ten minutes to install pacer and connect it to your coding agent. You can follow these steps without writing code.

- [What pacer does](#what-pacer-does)
- [Step 1. Install pacer](#step-1-install-pacer)
  - [Which file should I download?](#which-file-should-i-download)
  - [Check your processor](#check-your-processor)
- [Step 2. Install the plugin](#step-2-install-the-plugin)
- [Step 3. Check that it works](#step-3-check-that-it-works)
- [Step 4. Add project rules](#step-4-add-project-rules)
- [Everyday use](#everyday-use)
- [Read pacer stats](#read-pacer-stats)
- [Adjust settings](#adjust-settings)
- [Manual hook setup for Claude Code](#manual-hook-setup-for-claude-code)
- [Troubleshooting](#troubleshooting)
- [Update, disable or uninstall](#update-disable-or-uninstall)

## What pacer does

When several agents build or test code at once, they can use up your CPU and memory. pacer checks how much capacity remains and grants each job a number of **slots**. Each worker uses one slot and returns it when done.

A **hook** lets an agent check a command before running it. A **plugin** bundles the hook with instructions for the agent. For example, Claude might try to run `go test ./...` directly. The hook blocks that attempt and shows Claude how to retry using pacer.

```text
pacer run --task cpu_heavy --count 4 -- go test -p __SLOTS__ ./...
```

Claude can retry automatically. Everyday commands like `ls` and `git status` pass through.

## Step 1. Install pacer

> **Download the renumbered v0.1.0 trial release from [Releases](https://github.com/erictheng93/pacer/releases/latest).** Install the executable separately from the plugin. Replace earlier test builds even if their version looks the same or higher. A binary without hook support can block every command.

Developers who prefer to compile pacer can follow [Build from source](../README.en.md#build-from-source) in the README. `go install` is not supported for now.

### Which file should I download?

Install pacer once per computer. Click the filename below and save it to **Downloads** with its original name. You can also find it under **Assets** on the [latest release](https://github.com/erictheng93/pacer/releases/latest).

| Operating system | Processor | File |
|---|---|---|
| Windows | Intel / AMD (x64) | [`pacer-windows-amd64.exe`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-windows-amd64.exe) |
| Windows | ARM64 (Snapdragon) | [`pacer-windows-arm64.exe`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-windows-arm64.exe) |
| macOS | Apple silicon (M1, M2, …) | [`pacer-darwin-arm64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-darwin-arm64) |
| macOS | Intel | [`pacer-darwin-amd64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-darwin-amd64) |
| Linux | Intel / AMD (x86_64) | [`pacer-linux-amd64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-linux-amd64) |
| Linux | ARM64 (aarch64) | [`pacer-linux-arm64`](https://github.com/erictheng93/pacer/releases/latest/download/pacer-linux-arm64) |

`amd64` means x64 (x86-64) and works on both Intel and AMD PCs. `darwin` means macOS. All builds require a 64-bit operating system.

### Check your processor

- **Windows** — Open **Settings → System → About**. Under **Device specifications**, check [System type](https://support.microsoft.com/en-us/windows/experience/compatibility/32-bit-and-64-bit-windows-frequently-asked-questions). Confirm you have a 64-bit OS, then choose `amd64` for x64 or `arm64` for ARM.
- **macOS** — Open the Apple menu and select [About This Mac](https://support.apple.com/en-us/116943). An Apple chip uses `arm64`. An Intel processor uses `amd64`.
- **Linux** — Run `uname -m` in a terminal. Choose `amd64` for `x86_64` or `arm64` for `aarch64` or `arm64`.

[Verify the download](../README.en.md#download-a-binary) before unblocking or running it.

### Windows

1. Find the file in **Downloads**. On an ARM PC, replace `pacer-windows-amd64.exe` below with `pacer-windows-arm64.exe`.
2. Open PowerShell. Move the file into a permanent folder, rename it and remove the Windows download block.

   ```powershell
   New-Item -ItemType Directory -Force "$HOME\.local\bin" | Out-Null
   Move-Item "$HOME\Downloads\pacer-windows-amd64.exe" "$HOME\.local\bin\pacer.exe" -Force
   Unblock-File "$HOME\.local\bin\pacer.exe"
   ```

3. Add that folder to your user `PATH` so Windows can find pacer from any project.

   ```powershell
   $bin = "$HOME\.local\bin"
   $path = [Environment]::GetEnvironmentVariable('Path', 'User')
   if (($path -split ';') -notcontains $bin) {
     [Environment]::SetEnvironmentVariable('Path', "$path;$bin", 'User')
   }
   ```

4. **Close every terminal and your agent, then reopen them** to load the new `PATH`.

### macOS and Linux

This example uses a Mac with Apple silicon. Replace `pacer-darwin-arm64` with your downloaded filename and run these commands in a terminal.

```bash
mkdir -p ~/.local/bin
mv ~/Downloads/pacer-darwin-arm64 ~/.local/bin/pacer
chmod +x ~/.local/bin/pacer
```

On macOS only, run this additional command. You can ignore `No such xattr`.

```bash
xattr -d com.apple.quarantine ~/.local/bin/pacer
```

If the next step reports that pacer cannot be found, add `export PATH="$HOME/.local/bin:$PATH"` to `~/.zshrc` on macOS or `~/.bashrc` on most Linux systems. Reopen the terminal.

### Confirm the installation

```text
pacer version
pacer hook --help
pacer doctor
```

The current trial release prints `pacer v0.1.0`. Check that the second command lists `pacer hook` and that `pacer doctor` shows no `[fail]` entries.

## Step 2. Install the plugin

Install the plugin once for each agent you use. Remove any manual pacer hook first so the agent checks and counts each command only once.

| Agent | Verification |
|---|---|
| [Claude Code](#claude-code) | Tested on Windows |
| [GLM and DeepSeek in Claude Code](#glm-and-deepseek) | Same setup, untested with these models |
| [Codex](#codex) | CLI tested on Windows |
| [Antigravity](#antigravity) | CLI tested on Windows. Desktop and IDE remain untested. [Some users report missing hook calls](https://discuss.ai.google.dev/t/do-antigravity-ide-2-0-actually-execute-plugin-hooks-pretooluse-posttooluse-or-is-that-cli-only-right-now/176814). |
| [Kimi Code](#kimi-code) | Based on the documented format, untested |

### Claude Code

For **all your projects**, run these commands in a terminal.

```bash
claude plugin marketplace add erictheng93/pacer
claude plugin install pacer@pacer
```

To try it in **one project**, add the marketplace as above, open that project's folder in your terminal and use the following command in place of the second line.

```bash
claude plugin install pacer@pacer --scope local
```

Reopen Claude Code.

### GLM and DeepSeek

When using [GLM](https://docs.z.ai/devpack/tool/claude) or [DeepSeek](https://api-docs.deepseek.com/guides/agent_integrations/claude_code) through Claude Code, install the Claude Code plugin once. Switching models requires no reinstall. For another client, follow its instructions here or copy the [agent rules](./agents/en/AGENTS.md) into your project's `AGENTS.md` if the client is unlisted.

### Codex

```bash
codex plugin marketplace add erictheng93/pacer
codex plugin add pacer@pacer
```

Open Codex, type `/hooks`, review the pacer entry and **mark the hook as trusted**. Codex skips untrusted hooks. Check trust again after updates.

The hook tries to start the daemon for sandboxed commands. If pacer remains unavailable, run `pacer status` in a regular terminal outside the sandbox.

### Antigravity

Install [Git](https://git-scm.com/) first, then run these commands.

```bash
git clone https://github.com/erictheng93/pacer.git
agy plugin install ./pacer/plugins/pacer
```

Restart Antigravity CLI and look for `pacer` in `/hooks`.

### Kimi Code

Enter these commands in Kimi Code.

```text
/plugins install https://github.com/erictheng93/pacer/tree/main/plugins/pacer
/reload
```

## Step 3. Check that it works

### Test pacer directly

In Windows PowerShell, run this command.

```powershell
'{"tool_input":{"command":"go test ./..."}}' | pacer hook
```

On macOS or Linux, run this command.

```bash
echo '{"tool_input":{"command":"go test ./..."}}' | pacer hook
```

Look for `"permissionDecision":"deny"`. This simulates a request without running tests or requiring Go.

### Test your agent

1. Reopen your agent in the project.
2. In Claude Code, Codex or Antigravity CLI, enter `/hooks` and look for `pacer`.
3. Ask the agent to run the project's tests and report the result.
4. If your agent first tries a recognized test command directly, expect a block followed by a retry with `pacer run`. The agent may already use pacer on the first attempt.
5. Run `pacer stats` in a terminal. Look for your project in the last table.

> A `PreToolUse:Bash hook error` accompanied by pacer's instructions to retry can be an expected block.

## Step 4. Add project rules

This step is optional. Copy the [rules template](./agents/en/AGENTS.md) into `CLAUDE.md` or `AGENTS.md` in your project so the agent knows to use pacer from the start.

## Everyday use

Ask your agent to work as usual. You can also run commands yourself.

```bash
pacer run --task cpu_heavy --count 4 -- npx vitest run --maxWorkers=__SLOTS__
```

- Use `cpu_heavy` for typical builds, tests and type checks and `io_heavy` for package installation. For Playwright, limit workers first and measure before switching to `mem_heavy`. Its default cost of 3072 MB per slot may leave no slots available.
- `--count 4` requests up to four parallel workers.
- Type `__SLOTS__` **exactly as shown**. pacer substitutes the number granted, which may be less than four.
- Everything after `--` is the original command.
- For memory-intensive single processes, reserve extra slots. For example, `vue-tsc` can use about 1.1 GB, so use `--count 2`.

When all slots are busy, pacer waits up to 60 seconds. Add `--wait 10m` before `--` to wait longer.

Development builds check common worker flags against the grant. Warnings go to stderr and leave the command unchanged. Go's `-p` controls package concurrency. Parallel tests within each package also have a separate `-parallel` setting. Check the underlying tool before passing worker flags to an npm script.

```bash
pacer run --task cpu_heavy --count 4 -- go test -p __SLOTS__ ./...
pacer run --task cpu_heavy --count 4 -- npx playwright test --workers=__SLOTS__
```

## Read pacer stats

```bash
pacer stats --days 7
```

| Field | Meaning | What to look for |
|---|---|---|
| `limited` | Requests that waited or received fewer slots | A positive count means pacing took effect. A persistent zero suggests you may have spare capacity. |
| `gave up waiting` | Share of requests that timed out | Aim for under 5%. See [troubleshooting](#troubleshooting) if higher. |
| `never released` | Leases reclaimed by expiry | Aim for close to zero. |
| `ADOPTION` | Share of eligible attempts using pacer | Even at 100%, check actual starts and worker settings separately. |
| `BLOCKED` | Commands stopped by the hook | Usually declines after step 4. |
| `SKIPPED` | Uses of `PACER_SKIP` | `wrong match` marks false positives. |
| `UNAVAILABLE` | Commands allowed through because pacer failed | Run `pacer doctor` if greater than zero. |

Adoption excludes blocks and false positives. The hook counts `PACED` before permission checks. The `uses` count covers all lease grants including manual ones. Development builds show `recorded command starts` (JSON `runs_started`) for managed commands that started, even if they later failed. Nested commands sharing a lease are counted once. The populations differ, so subtracting these counts cannot tell you how many attempts were denied.

Development builds record the task type, tool category, granted slots and process tree measurements in `~/.pacer/runs.jsonl`. Older records cannot establish starts. Peak memory uses the sum of resident sizes sampled every 250 ms and may count shared pages twice. Sampling can miss short-lived processes and excludes work in external Docker or Gradle daemons. Measurements leave settings unchanged.

Once there are measurements, `measured per slot` lists the usage of one slot by task type and tool, in the units of `ram_mb` and `cpu_cores` under `profiles` in `config.json`. If `HIGHEST` is often above the `ram_mb` of that type, first check that the workers do not exceed the slots, then consider a higher setting or `--count`. Do not adjust on a handful of runs.

To review blocked commands, install Python, download [scripts/adoption.py](../scripts/adoption.py) and run this in the directory containing the script.

```bash
python adoption.py --hook 7
```

**Privacy.** pacer keeps its records locally in `~/.pacer` and omits command text. The review script retrieves commands from Claude Code's own local conversation history.

## Adjust settings

The defaults suit most users. To change them, create `~/.pacer/config.json` and include only your overrides.

```json
{
  "idle_shutdown_seconds": 0,
  "reserve": { "ram_mb": 1024 },
  "profiles": {
    "cpu_heavy": { "ram_mb": 512 }
  }
}
```

| Setting | Meaning | Default |
|---|---|---|
| `idle_shutdown_seconds` | Seconds before an idle daemon exits. Set to `0` to keep it running. | `1800` |
| `reserve.ram_mb` | Memory reserved for other programs, reduced automatically on smaller machines | `1024` |
| `reserve.disk_free_mb` | Minimum free MB on the system disk before grants pause | `4096` |
| `profiles.cpu_heavy.ram_mb` | Estimated MB per build or test slot | `512` |

Changes take effect once no leases are active. Run `pacer doctor` to check them. See the [full configuration](../IMPLEMENTATION.en.md#10-configuration).

## Manual hook setup for Claude Code

Skip this section if you installed the plugin. These steps work with Claude Code and the pacer v0.1.0 trial release. Use them if you prefer project files or your organization restricts plugins.

Start with one project. Repeat this setup and the checks in step 3 for each additional project, or use [your personal settings for all projects](#choose-the-scope) and remove any duplicate entries from individual projects.

In the top folder of your project, usually the one containing `.git`, find or create this file.

```text
your-project/
└── .claude/
    └── settings.local.json
```

This file applies only to you in this project. Choose the case that matches your file.

### A. The file does not exist

Create the `.claude` folder if needed and paste the entire block into `settings.local.json`.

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

Make sure `.gitignore` includes `.claude/settings.local.json` so you do not commit personal settings.

### B. The file exists without a hooks section

Keep the existing settings. Add a comma after the last entry and insert the `"hooks"` section. Here is an example with an existing permissions entry.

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

### C. The file already has a hooks section

Keep a single `"hooks"` key. Duplicate keys can cause one set of settings to disappear.

- If `"PreToolUse"` is missing, add it inside `"hooks"`. Separate entries with commas and keep existing hooks, as in this example.

  ```json
  {
    "hooks": {
      "PostToolUse": [
        { "matcher": "Edit|Write", "hooks": [{ "type": "command", "command": "your-existing-command" }] }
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

- If `"PreToolUse"` already exists, append the entire `{ "matcher": "Bash|PowerShell", ... }` object from case A inside its array (`[ ]`). Separate it from the previous object with a comma.

> **Prefer to skip editing JSON?** Paste this request into Claude Code.
>
> Follow https://github.com/erictheng93/pacer/blob/main/docs/USER_MANUAL.en.md#manual-hook-setup-for-claude-code to add the pacer hook to this project's `.claude/settings.local.json`. Preserve all existing settings and avoid duplicate hooks.

### Choose the scope

| File | Who it affects | When to use it |
|---|---|---|
| `project/.claude/settings.local.json` | You in one project | First trial |
| `project/.claude/settings.json` | Everyone in one project | Everyone has verified hook support |
| `~/.claude/settings.json` | You in all projects | After a successful trial |

On Windows, `~` means your home folder, such as `C:\Users\your-name`. Configure the hook in only one place to avoid double counting.

Before sharing settings with a team, have everyone check that `pacer hook --help` lists the hook command. Missing installations cause repeated errors. Older versions can block every command.

## Troubleshooting

### The agent blocks every command

Run `pacer hook --help`. If it fails or omits the hook command, [update pacer](#step-1-install-pacer). Disable the plugin or remove the manual hook temporarily if you need to work immediately.

### Claude Code cannot find pacer

Close Claude Code and all terminals, then reopen them. If pacer works only in a terminal, replace `"pacer"` in the hook's `"command"` field with an absolute path such as `"C:/Users/your-name/.local/bin/pacer.exe"`.

### A test ran without being blocked

1. Check `/hooks` for pacer. If missing, reopen the agent. In Codex, confirm trust. For manual setup, check the file location and JSON syntax.
2. Did the agent already use `pacer run`? That should pass through.
3. Does a script such as `bash run-tests.sh` hide the test command? Use `pacer run` inside the script.
4. Are you in a different Git worktree? Local settings do not follow it. Add the file there or use `~/.claude/settings.json`.

### A harmless command was blocked

Use `PACER_SKIP=wrong-match` for a false positive. The hook records the skip.

```bash
PACER_SKIP=wrong-match make docs-test
```

```powershell
$env:PACER_SKIP='wrong-match'; make docs-test
```

The denial tells Claude how to do this. You can report false positives in [Issues](https://github.com/erictheng93/pacer/issues).

### No slots after waiting (exit code 124)

The message shows the remaining capacity.

```text
cpu: 18.1 of 24.0 cores free; ram: 736 MB free (after reserves and 0 active leases)
```

Here the machine has plenty of CPU but only 736 MB free. At 512 MB per `cpu_heavy` slot, only one worker fits.

| Message | Action |
|---|---|
| Very little `ram` | Close unused programs. Reduce the profile's `ram_mb` only if measured use is lower. |
| Very little `cpu` or `cpu brake is on` | Retry later or add `--wait 10m`. |
| Starts with `disk` | Free space on the system disk. By default, grants pause below 4 GB. |
| `all 4 were required` | Replace the fixed worker count with `__SLOTS__` to use a smaller grant. |

### Claude asks for more permissions

A rule allowing `npx vitest` may no longer match `pacer run ... -- npx vitest`. Review each prompt. Avoid blanket permission for `Bash(pacer run:*)` because pacer can run arbitrary commands.

### Can I keep working if pacer fails?

Yes. If the hook cannot reach the daemon, it lets the command through and records `UNAVAILABLE`. Older versions without the hook can still block all commands.

## Update, disable or uninstall

- **Update** by replacing the executable. The daemon switches when idle. If Windows says the file is in use, run `pacer stop` first.
- **Update the binary before the plugin.** Use the commands below for your client.
- **Uninstall** by removing the plugin or manual hook, running `pacer stop` and deleting the executable and `~/.pacer` directory.

| Agent | Update plugin | Disable | Remove |
|---|---|---|---|
| Claude Code | `claude plugin marketplace update pacer` then `claude plugin update pacer@pacer` | `claude plugin disable pacer@pacer` | `claude plugin uninstall pacer@pacer` |
| Codex | `codex plugin marketplace upgrade pacer` then `codex plugin add pacer@pacer` | Disable in `/hooks` | `codex plugin remove pacer@pacer` |
| Antigravity | Run `git pull` in the clone and repeat `agy plugin install` | `agy plugin disable pacer` | `agy plugin uninstall pacer` |
| Kimi Code | Repeat the install command | `/plugins disable pacer` | `/plugins remove pacer` |

If you installed the Claude Code plugin with `--scope local`, include that flag when updating, disabling or removing it. To disable a manual hook, remove the pacer entry from your settings, preserving other hooks and valid commas.
