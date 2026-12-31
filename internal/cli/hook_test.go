package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/erictheng93/pacer/internal/protocol"
)

func TestInspectCommand(t *testing.T) {
	for _, c := range []struct{ command, outcome, rule string }{
		// Heavy commands, however they are embedded.
		{"go test ./...", "blocked", "go test"},
		{"cd /d/x && FOO=1 go build -o x . 2>&1 | tail -3", "blocked", "go build"},
		{"go -C sub vet ./...", "blocked", "go vet"},
		{"(cd frontend; timeout -k 5 90 bunx vue-tsc --noEmit | head) & wait", "blocked", "vue-tsc"},
		{"for i in 1 2; do pnpm --filter api test:unit; done", "blocked", "pnpm test"},
		{"if npm run build >/dev/null; then echo ok; fi", "blocked", "npm build"},
		{"npx --yes vitest run", "blocked", "vitest"},
		{"pnpm exec tsc --noEmit", "blocked", "tsc"},
		{"npx playwright test", "blocked", "playwright"},
		{"python -m pytest -q", "blocked", "pytest"},
		{"uv run pytest", "blocked", "pytest"},
		{"./gradlew assemble", "blocked", "gradle"},
		{"make -j8", "blocked", "make"},
		{"cargo +nightly clippy", "blocked", "cargo clippy"},
		{"docker compose build api", "blocked", "docker build"},
		{`& "C:\Program Files\Go\bin\go.exe" test ./...`, "blocked", "go test"},
		{"cat <<'EOF' > a.txt\nit's text\nEOF\ngo test ./...", "blocked", "go test"},

		// Inside scripts, shells and containers.
		{"bash $S/slot.sh pnpm exec vitest run 2>&1 | tail", "blocked", "vitest"},
		{"./slot.sh pnpm run typecheck", "blocked", "pnpm typecheck"},
		{"timeout 90 bash -lc 'cd apps/api && pnpm exec vitest run' </dev/null", "blocked", "vitest"},
		{`bash slot.sh bash -c "cd x; bash -c \"go test ./...\""`, "blocked", "go test"},
		{`docker run --rm -v "D:/x:/src:ro" -w /src -e A=1 golang:1.26 go test -race ./...`, "blocked", "docker run"},
		{"docker run --rm rust:1 sh -c 'cargo fmt --check && cargo clippy'", "blocked", "docker run"},
		{"docker compose exec app php artisan test", "blocked", "docker exec"},
		{"wsl -d Ubuntu-22.04 -- bash -lc 'make -j8'", "blocked", "wsl"},
		{"node --max-old-space-size=4096 node_modules/typescript/bin/tsc", "blocked", "tsc"},
		{"node $W/node_modules/vitest/vitest.mjs run", "blocked", "vitest"},
		{"php -d memory_limit=1G artisan test --filter=A", "blocked", "artisan test"},
		{"php vendor/bin/phpunit; vendor/bin/phpstan analyse", "blocked", "phpunit"},
		{"bunx eslint .", "blocked", "eslint"},
		{"pnpm exec turbo run lint typecheck --affected", "blocked", "turbo typecheck"},

		// Text that only mentions them.
		{"bash slot.sh; bash -n build.sh; bash deploy.sh test", "", ""},
		{"docker run -d --name jest -p 80:80 nginx", "", ""},
		{"docker exec db psql -c 'select 1'; docker run jest", "", ""},
		{"wsl -l -v; wsl -d Ubuntu -- which go make", "", ""},
		{"node make.js build; node -e \"require('jest')\"", "", ""},
		{"php artisan migrate; cat phpunit.xml eslint.config.js", "", ""},
		{`git commit -m "fix: go test ./... && npm test"`, "", ""},
		{"git commit -m \"$(cat <<'EOF'\nsay \"hi\"\ngo test ./...\nEOF\n)\"", "", ""},
		{"$m = @'\ngo test ./...\n'@\ngit commit -m $m", "", ""},
		{"npm view vue-tsc version", "", ""},
		{"echo go test # go build", "", ""},
		{"ls node_modules/.bin/vitest", "", ""},
		{"go env GOCACHE; go doc fmt; go mod tidy", "", ""},
		{"go test --help", "", ""},
		{"npx playwright install", "", ""},
		{"npm run dev", "", ""},
		{"npm ci && composer install", "", ""},
		{"make clean", "", ""},
		{"", "", ""},
		{`echo "unterminated`, "", ""},

		// Already managed, or left out on purpose.
		{"cd x && pacer run --task cpu_heavy --count 4 -- go test -p __SLOTS__ ./... | tail", "paced", "go test"},
		{`C:\bin\pacer.exe run --task io_heavy -- ./slow.sh`, "paced", "other"},
		{"pacer run --task cpu_heavy -- go build ./... && go test ./...", "blocked", "go test"},
		{"pacer stats; pacer lease list", "", ""},
		{"pacer run --task cpu_heavy -- bash -c 'cd x && go test ./...'", "paced", "go test"},
		{"bash -c 'pacer run --task cpu_heavy -- go test ./...'", "paced", "go test"},
		{"bash slot.sh pacer run --task cpu_heavy -- go test ./...", "paced", "go test"},
		{"pacer run --task cpu_heavy --count 4 -- docker run --cpus=__SLOTS__ golang go test ./...", "paced", "docker run"},
		{"PACER_SKIP=wrong-match bash -c 'go test ./...'", "skipped", "go test"},
		{"PACER_SKIP=wrong-match go test ./...", "skipped", "go test"},
		{"$env:PACER_SKIP='wrong-match'; go test ./...", "skipped", "go test"},
	} {
		outcome, rule, _ := inspectCommand(c.command)
		if outcome != c.outcome || rule != c.rule {
			t.Errorf("%q: got %q %q, want %q %q", c.command, outcome, rule, c.outcome, c.rule)
		}
	}
	if _, _, reason := inspectCommand("PACER_SKIP=wrong-match go test"); reason != "wrong-match" {
		t.Errorf("skip reason %q", reason)
	}
}

// pacer run passes the arguments that it is about to execute.
func TestUnwrapLeavesTheArgumentsAlone(t *testing.T) {
	argv := []string{"node", "node_modules/vitest/vitest.mjs", "run"}
	if got := heavy(unwrap(argv)); got != "vitest" || argv[1] != "node_modules/vitest/vitest.mjs" {
		t.Errorf("%q, %q", got, argv)
	}
}

func hookInput(command string) string {
	b, _ := json.Marshal(map[string]any{"session_id": "s1", "tool_use_id": "t1", "cwd": filepath.Join("home", "me", "shop"),
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": command}})
	return string(b)
}

func (h *harness) hook(input string) int {
	h.app.stdin = strings.NewReader(input)
	return h.run("hook", "--agent", "claude-code")
}

func hookEvents(t *testing.T) []protocol.HookEvent {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("PACER_HOME"), "hook.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "./...") {
		t.Errorf("the log holds a command: %s", b)
	}
	var events []protocol.HookEvent
	for line := range strings.Lines(string(b)) {
		var e protocol.HookEvent
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	return events
}

func TestHookBlocksAndRecords(t *testing.T) {
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	h := newHarness(t, brokerClient{newBroker(t)})
	if code := h.hook(hookInput("go test ./...")); code != 0 {
		t.Fatal(code, h.err)
	}
	out := oneObject(t, h.out.String())["hookSpecificOutput"].(map[string]any)
	if out["hookEventName"] != "PreToolUse" || out["permissionDecision"] != "deny" {
		t.Errorf("%v", out)
	}
	for _, want := range []string{"pacer run --task cpu_heavy", "go test -p __SLOTS__", "PACER_SKIP=wrong-match", "literally"} {
		if !strings.Contains(out["permissionDecisionReason"].(string), want) {
			t.Errorf("reason lacks %q: %v", want, out["permissionDecisionReason"])
		}
	}
	// Anything but a denial prints nothing: "allow" would skip the permission prompt.
	for _, command := range []string{"ls", "pacer run --task cpu_heavy -- go vet ./...", "PACER_SKIP=wrong-match go test ./..."} {
		if code := h.hook(hookInput(command)); code != 0 || h.out.String() != "" {
			t.Errorf("%q: exit %d, %q", command, code, h.out)
		}
	}
	events := hookEvents(t)
	if len(events) != 3 {
		t.Fatalf("%+v", events)
	}
	e := events[0]
	if e.Time.IsZero() || e.Outcome != "blocked" || e.Rule != "go test" || e.Agent != "claude-code" || e.Project != "shop" || e.SessionID != "s1" || e.ToolUseID != "t1" {
		t.Errorf("%+v", e)
	}
	if events[1].Outcome != "paced" || events[2].Outcome != "skipped" || events[2].Reason != "wrong-match" {
		t.Errorf("%+v", events[1:])
	}
}

// PowerShell may put a byte order mark before piped text.
func TestHookAcceptsAByteOrderMark(t *testing.T) {
	h := newHarness(t, brokerClient{newBroker(t)})
	if h.hook("\ufeff" + hookInput("go test ./...")); !strings.Contains(h.out.String(), "deny") {
		t.Errorf("%q", h.out)
	}
}

// The agent may have changed into a subdirectory of the project.
func TestHookPrefersTheProjectDirectory(t *testing.T) {
	h := newHarness(t, nil)
	t.Setenv("CLAUDE_PROJECT_DIR", filepath.Join("code", "store"))
	h.hook(hookInput("pacer run --task cpu_heavy -- go test ./..."))
	if e := hookEvents(t); len(e) != 1 || e[0].Project != "store" {
		t.Errorf("%+v", e)
	}
}

// A fixed number of workers waits for all its slots even if some are free.
func TestTimeoutOfAFixedCountTellsHowToTakeFewer(t *testing.T) {
	h := newHarness(t, throttled{})
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"--count", "4", "--", "go", "version"}, true},
		{[]string{"--count", "1", "--", "go", "version"}, false},
		{[]string{"--count", "4", "--", "go", "version", "__SLOTS__"}, false},
	} {
		code := h.run(append([]string{"run", "--task", "cpu_heavy", "--wait", "0s"}, c.args...)...)
		if got := strings.Contains(h.err.String(), "__SLOTS__"); code != 124 || got != c.want {
			t.Errorf("%v: exit %d, %s", c.args, code, h.err)
		}
	}
}

type throttled struct{ client }

func (throttled) Acquire(context.Context, protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	return protocol.AcquireResponse{Throttle: true, Reason: "ram"}, nil
}

// Antigravity has its own field names, and wants JSON for every answer.
func TestHookSpeaksAntigravity(t *testing.T) {
	h := newHarness(t, brokerClient{newBroker(t)})
	input := func(command string) string {
		b, _ := json.Marshal(map[string]any{"conversationId": "c1", "cwd": filepath.Join("home", "me", "shop"), "hookEventName": "PreToolUse",
			"toolCall": map[string]any{"id": "t1", "name": "run_command", "args": map[string]any{"CommandLine": command, "WaitMsBeforeAsync": 500}}})
		return string(b)
	}
	if code := h.hook(input("go test ./...")); code != 0 {
		t.Fatal(code, h.err)
	}
	m := oneObject(t, h.out.String())
	if reason, _ := m["reason"].(string); m["decision"] != "deny" || !strings.Contains(reason, "pacer run") {
		t.Errorf("%v", m)
	}
	for _, command := range []string{"ls", "pacer run --task cpu_heavy -- go test ./..."} {
		// No decision: "allow" and the like might skip a permission prompt.
		if code := h.hook(input(command)); code != 0 || len(oneObject(t, h.out.String())) != 0 {
			t.Errorf("%q: exit %d, %q", command, code, h.out)
		}
	}
	if e := hookEvents(t); len(e) != 2 || e[0].Project != "shop" || e[0].SessionID != "c1" || e[0].ToolUseID != "t1" {
		t.Errorf("%+v", e)
	}
}

// One vue-tsc was measured at 1.1 GB, about two slots.
func TestDenialReservesEnoughForVueTsc(t *testing.T) {
	if s := denial("vue-tsc"); !strings.Contains(s, "--count 2 -- <the same vue-tsc command>") {
		t.Error(s)
	}
	if s := denial("docker run"); !strings.Contains(s, "docker run --cpus=__SLOTS__ <the rest") {
		t.Error(s)
	}
	for _, rule := range []string{"go test", "make", "vitest", "pytest", "vue-tsc"} {
		if s := denial(rule); strings.Contains(s, "%!") {
			t.Errorf("%s: %s", rule, s)
		}
	}
}

// A broken pacer or odd input must never keep the agent from working.
func TestHookFailsOpen(t *testing.T) {
	h := newHarness(t, failing{err: errors.New("no daemon")})
	if code := h.hook(hookInput("go test ./...")); code != 0 || h.out.String() != "" {
		t.Errorf("exit %d, %q", code, h.out)
	}
	if e := hookEvents(t); len(e) != 1 || e[0].Outcome != "unavailable" {
		t.Errorf("%+v", e)
	}
	for _, input := range []string{"", "not json", "[]", `{"tool_input":"x"}`, `{"tool_input":{"command":7}}`, `{"tool_name":"Read","tool_input":{"file_path":"go test"}}`} {
		if code := h.hook(input); code != 0 || h.out.String() != "" {
			t.Errorf("%q: exit %d, %q", input, code, h.out)
		}
	}
	// Not even wrong flags: exit code 2 would block every command.
	h.app.stdin = strings.NewReader(hookInput("ls"))
	if code := h.run("hook", "--nonsense"); code != 1 {
		t.Errorf("wrong flag: exit %d", code)
	}
}

func TestStatsOfTheHook(t *testing.T) {
	h := newHarness(t, brokerClient{newBroker(t)})
	for _, command := range []string{"go test ./...", "go test ./...", "pacer run --task cpu_heavy -- go test ./...",
		"pacer run --task cpu_heavy -- go test ./...", "pacer run --task cpu_heavy -- go test ./...",
		"PACER_SKIP=wrong-match go test ./...", "PACER_SKIP=urgent go test ./..."} {
		h.hook(hookInput(command))
	}
	if code := h.run("stats", "--json"); code != 0 {
		t.Fatal(code, h.err)
	}
	m := oneObject(t, h.out.String())["hook"].(map[string]any)
	for field, want := range map[string]float64{"paced": 3, "blocked": 2, "skipped": 2, "wrong_match": 1, "unavailable": 0, "adoption_pct": 75} {
		if m[field] != want {
			t.Errorf("%s = %v, want %v", field, m[field], want)
		}
	}
	if p := m["by_project"].(map[string]any)["shop"].(map[string]any); p["paced"] != 3.0 || p["blocked"] != 2.0 {
		t.Errorf("by_project %v", p)
	}
	h.run("stats")
	for _, want := range []string{"75.0%", "wrong match", "shop"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, h.out)
		}
	}
}
