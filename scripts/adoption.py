"""How often did Claude Code use pacer when it should have?

pacer only sees those who ask, so this reads Claude Code's local transcripts.
It matches keywords, so take the result as an estimate. Nothing leaves the machine.

    python scripts/adoption.py [days]        # default 14
    python scripts/adoption.py --hook [days] # the commands that pacer hook blocked or skipped
"""
import collections
import datetime
import glob
import json
import os
import re
import sys

sys.stdout.reconfigure(encoding="utf-8", errors="replace")

HEAVY = re.compile(
    r"\b(go (build|test|vet)|cargo (build|test|check|clippy)|(npm|pnpm|yarn|bun) (run )?(build|test)"
    r"|npx? (vitest|jest|playwright)|pytest|tsc\b|make (-j|build|test)|dotnet (build|test)|gradle|mvn"
    r"|next build|vite build|docker build)")
PACED = re.compile(r"\bpacer(\.exe)?['\"]? run\b")
LEASED = re.compile(r"\bpacer(\.exe)?['\"]? lease acquire\b")


def kinds(name, command):
    if name in ("Agent", "Task"):
        yield "subagents"
    if name.endswith("__acquire_lease") or LEASED.search(command):
        yield "leases"
    if HEAVY.search(command):
        yield "heavy"
        if PACED.search(command):
            yield "paced"


def transcripts(since):
    """Yields the project, ID, tool and command of each tool call."""
    root = os.path.join(os.environ.get("CLAUDE_CONFIG_DIR", os.path.expanduser("~/.claude")), "projects")
    for path in glob.glob(os.path.join(root, "**", "*.jsonl"), recursive=True):
        if os.path.getmtime(path) < since.timestamp():
            continue
        with open(path, encoding="utf-8", errors="replace") as lines:
            for line in lines:
                if '"tool_use"' not in line:
                    continue
                try:
                    entry = json.loads(line)
                    if entry["timestamp"] < since.strftime("%Y-%m-%dT%H:%M:%S"):
                        continue
                    blocks = entry["message"]["content"]
                except (ValueError, KeyError, TypeError):
                    continue
                for b in blocks if isinstance(blocks, list) else []:
                    if isinstance(b, dict) and b.get("type") == "tool_use":
                        yield (os.path.relpath(path, root).split(os.sep)[0], b.get("id"), b.get("name", ""),
                               str((b.get("input") or {}).get("command", "")))


def review_hook(since):
    """pacer logs no commands, so they are looked up by their tool call ID."""
    home = os.environ.get("PACER_HOME", os.path.expanduser("~/.pacer"))
    try:
        with open(os.path.join(home, "hook.jsonl"), encoding="utf-8") as lines:
            events = [json.loads(line) for line in lines]
    except FileNotFoundError:
        sys.exit("pacer hook has recorded nothing yet")
    events = [e for e in events if e["outcome"] in ("blocked", "skipped") and e["time"] >= since.strftime("%Y-%m-%dT%H:%M:%S")]
    commands = {i: command for _, i, _, command in transcripts(since)}
    for e in events:
        print(f"{e['time'][:16]}  {e['outcome']} {e.get('reason', '')}  {e.get('project', '')}  [{e['rule']}]")
        print("    " + commands.get(e.get("tool_use_id"), "(not in the transcripts)")[:600].replace("\n", "\n    "))


def main():
    args = sys.argv[1:]
    hook = "--hook" in args
    args = [a for a in args if a != "--hook"]
    days = int(args[0]) if args else 14
    since = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=days)
    if hook:
        return review_hook(since)
    seen, projects = set(), collections.defaultdict(collections.Counter)
    for project, call, name, command in transcripts(since):
        if call not in seen:
            seen.add(call)
            projects[project].update(kinds(name, command))

    print(f"last {days} days\n{'heavy':>6} {'paced':>6} {'share':>6} {'agents':>7} {'leases':>7}  project")
    total = sum(projects.values(), collections.Counter())
    rows = sorted(((c, p) for p, c in projects.items() if c), key=lambda r: -r[0]["heavy"])
    for c, project in rows + [(total, "TOTAL")]:
        share = f"{100 * c['paced'] / c['heavy']:.0f}%" if c["heavy"] else "-"
        print(f"{c['heavy']:>6} {c['paced']:>6} {share:>6} {c['subagents']:>7} {c['leases']:>7}  {project}")


if __name__ == "__main__":
    main()
