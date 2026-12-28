#!/usr/bin/env bash
# Checks pacer on a real macOS or Linux computer (PRD A10) and saves the results
# in verify-<os>-<arch>.txt. Needs Go, a C compiler and python3. An installed
# pacer and its ~/.pacer stay untouched. Close other programs first.
set -u
cd "$(dirname "$0")/.." || exit 1
# The tests check the PACER_ variables that a command gets.
unset PACER_HOME PACER_LEASE_ID PACER_TASK_TYPE PACER_GRANTED_COUNT
idle=${1:-5m} # the PRD defines 5m
work=$(mktemp -d)
pacer="$work/pacer"
trap 'PACER_HOME="$work/home" "$pacer" stop --force >/dev/null 2>&1; rm -rf "$work"' EXIT
if [ "$(uname -s)" = Darwin ]; then caffeinate -i -w $$ & fi

step() {
	echo "== $1"
	shift
	"$@"
	echo "exit $?"
}

# Two processes that hold 300 MB each, so peak_rss_mb should be a little over 600.
hold='for i in 1 2; do python3 -c "import time; b = b\"x\" * (300 << 20); time.sleep(4)" & done; wait'

{
	echo "commit $(git rev-parse --short HEAD), $(uname -srm), $(getconf _NPROCESSORS_ONLN) cores, $(go version)"
	step "race" env CGO_ENABLED=1 go test -count=1 -race ./...
	step "build" env CGO_ENABLED=0 go build -o "$pacer" ./cmd/pacer
	# The limits are for the released build, which has no cgo.
	step "idle" env CGO_ENABLED=0 PACER_PERF="$idle" go test -count=1 -run '^TestA10_Performance$' -v ./tests
	export PACER_HOME="$work/home"
	echo "== cold start: real must be under 3 s"
	time "$pacer" status
	step "memory: peak_rss_mb should be a little over 600" "$pacer" run --task cpu_heavy --count 2 -- sh -c "$hold"
	echo "== cpu: cpu_seconds should be close to user + sys"
	time "$pacer" run --task cpu_heavy --count 2 -- go build -a -p __SLOTS__ -o "$work/x" ./cmd/pacer
	grep finished "$PACER_HOME/runs.jsonl"
	"$pacer" stop
	step "compare" env PACER_COMPARE=1 go test -count=1 -run '^TestCompareBuilds$' -v ./tests
} 2>&1 | tee "verify-$(uname -s)-$(uname -m).txt"
