package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/erictheng93/pacer/internal/protocol"
)

func TestWorkerWarnings(t *testing.T) {
	for _, tt := range []struct{ cmd, tool, warning string }{
		{"go test ./...", "go test", "-p __SLOTS__"},
		{"go test -parallel 1 ./...", "go test", "-p __SLOTS__"},
		{"go test -p=2 ./...", "go test", ""},
		{"go test ./... -args -p 2", "go test", "no verifiable"},
		{"go -C dir build -p 3 ./...", "go build", "3 workers"},
		{"go test -p 1 ./...", "go test", ""},
		{"go test -p 2 -p=4 ./...", "go test", "4 workers"},
		{"make -j8", "make", "8 workers"},
		{"make --jobs=2", "make", ""},
		{"make -j", "make", "no verifiable"},
		{"make", "make", ""},
		{"cargo +nightly test -j 4", "cargo test", "4 workers"},
		{"cargo build --jobs 2", "cargo build", ""},
		{"cargo test -- -j2", "cargo test", "no verifiable"},
		{"npx playwright test", "playwright", "--workers=__SLOTS__"},
		{"npx playwright test --workers=2", "playwright", ""},
		{"pnpm exec playwright test --workers 8", "playwright", "8 workers"},
		{"npx jest --runInBand", "jest", ""},
		{"npx jest --maxWorkers=50%", "jest", "no verifiable"},
		{"vitest run --maxWorkers 8", "vitest", "8 workers"},
		{"./gradlew test --max-workers=2", "gradle", ""},
		{"cmake --build . --parallel 3", "cmake", "3 workers"},
		{"ninja", "ninja", "no verifiable"},
		{"pytest -n auto", "pytest", "no verifiable"},
		{"pytest -n 1", "pytest", ""},
		{"npx turbo run build --concurrency=3", "turbo build", "3 workers"},
		{"docker run --cpus=2 golang go test ./...", "docker run", ""},
		{"npm run build:secret", "npm build", "underlying tool"},
		{"private-secret -j99", "other", ""},
		{"npm ci --ignore-scripts", "npm install", ""},
		{"pnpm --filter secret add secret", "pnpm install", ""},
		{"yarn", "yarn install", ""},
		{"timeout 90 bun i", "bun install", ""},
		{"composer update --no-dev", "composer install", ""},
		{"python -m pip install secret", "pip install", ""},
		{"uv sync", "uv install", ""},
		{"npm view install", "other", ""},
		{"go test --help", "other", ""},
		{"go test -p=secret", "go test", "no verifiable"},
	} {
		t.Run(tt.cmd, func(t *testing.T) {
			var b bytes.Buffer
			a := app{stderr: &b}
			got := a.checkWorkers(strings.Fields(tt.cmd), 2)
			if got != tt.tool || !strings.Contains(b.String(), tt.warning) || (tt.warning == "" && b.Len() > 0) || strings.Contains(b.String(), "secret") {
				t.Fatalf("tool %q, warning %q", got, b.String())
			}
		})
	}
}

type recordedClient struct {
	*scripted
	events   []protocol.RunEvent
	writeErr error
}

func (c *recordedClient) RecordRun(e protocol.RunEvent) error {
	c.events = append(c.events, e)
	return c.writeErr
}

func TestRunChecksActualGrantAndStillExecutes(t *testing.T) {
	c := &recordedClient{scripted: &scripted{onAcquire: granted}}
	h := runHarness(t, c)
	// The test child will exit normally for an unknown command like "test".
	fake := filepath.Join(t.TempDir(), "go.exe")
	data, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake, data, 0700); err != nil {
		t.Fatal(err)
	}
	for i, flag := range []string{"-p=__SLOTS__", "-p=4", "-parallel=1"} {
		code := h.run("run", "--task", "cpu_heavy", "--count", "4", "--allow-partial", "--", fake, "test", flag, "./...")
		if code != 0 || (h.err.String() != "") != (i != 0) {
			t.Fatalf("%s: %d %q", flag, code, h.err.String())
		}
	}
	if len(c.events) != 6 || c.events[0].Tool != "go test" || c.events[0].GrantedCount != 1 {
		t.Fatal(c.events)
	}
	c.writeErr = errors.New("offline")
	if code := h.run(runArgs("--task cpu_heavy", "exit", "9")...); code != 9 || !strings.Contains(h.err.String(), "offline") || len(c.released) != 4 {
		t.Fatal(code, h.err, c.released)
	}
}

func TestWorkerHints(t *testing.T) {
	for rule, want := range map[string]string{
		"playwright": "npx playwright test --workers=__SLOTS__", "npm build": "underlying tool", "make": "-j__SLOTS__",
		"go test": "go test -p __SLOTS__", "gradle": "--max-workers=__SLOTS__", "cargo build": "cargo build -j __SLOTS__",
	} {
		if s := denial(rule); !strings.Contains(s, want) || strings.Contains(s, "mem_heavy") {
			t.Errorf("%s: %q", rule, s)
		}
	}
}
