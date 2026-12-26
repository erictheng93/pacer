"""How often did Claude Code use pacer when it should have?

pacer only sees those who ask, so this reads Claude Code's local transcripts.
It matches keywords, so take the result as an estimate. Nothing leaves the machine.

    python scripts/adoption.py [days]        # default 14
"""
import collections
import datetime
import glob
import json
import os
import re
import sys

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


def main():
    days = int(sys.argv[1]) if len(sys.argv) > 1 else 14
    since = datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(days=days)
    root = os.path.join(os.environ.get("CLAUDE_CONFIG_DIR", os.path.expanduser("~/.claude")), "projects")
    seen, projects = set(), collections.defaultdict(collections.Counter)
    for path in glob.glob(os.path.join(root, "**", "*.jsonl"), recursive=True):
        if os.path.getmtime(path) < since.timestamp():
            continue
        project = os.path.relpath(path, root).split(os.sep)[0]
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
                    if not isinstance(b, dict) or b.get("type") != "tool_use" or b.get("id") in seen:
                        continue
                    seen.add(b.get("id"))
                    projects[project].update(kinds(b.get("name", ""), str((b.get("input") or {}).get("command", ""))))

    print(f"last {days} days\n{'heavy':>6} {'paced':>6} {'share':>6} {'agents':>7} {'leases':>7}  project")
    total = sum(projects.values(), collections.Counter())
    rows = sorted(((c, p) for p, c in projects.items() if c), key=lambda r: -r[0]["heavy"])
    for c, project in rows + [(total, "TOTAL")]:
        share = f"{100 * c['paced'] / c['heavy']:.0f}%" if c["heavy"] else "-"
        print(f"{c['heavy']:>6} {c['paced']:>6} {share:>6} {c['subagents']:>7} {c['leases']:>7}  {project}")


if __name__ == "__main__":
    main()
