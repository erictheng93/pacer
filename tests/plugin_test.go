package tests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return m
}

// Every agent has a manifest of its own, so they can drift apart.
func TestPluginManifestsAgree(t *testing.T) {
	version := readJSON(t, "plugins/pacer/.claude-plugin/plugin.json")["version"]
	for _, agent := range []string{"claude", "codex", "kimi", "antigravity"} {
		m := readJSON(t, "plugins/pacer/."+agent+"-plugin/plugin.json")
		if m["name"] != "pacer" || m["version"] != version || version == nil {
			t.Errorf("%s: name %v, version %v, want %v", agent, m["name"], m["version"], version)
		}
	}
}

// Runs each plugin's own command line. An agent takes exit code 2 for a denial,
// so a command that pacer rejects would block everything.
func TestPluginHookCommandsWork(t *testing.T) {
	home := fakeDaemon(t, "")
	preToolUse := func(m map[string]any) map[string]any {
		group := m["PreToolUse"].([]any)[0].(map[string]any)
		return group["hooks"].([]any)[0].(map[string]any)
	}
	claude := preToolUse(readJSON(t, "plugins/pacer/hooks/hooks.json")["hooks"].(map[string]any))
	if claude["command"] != "pacer" {
		t.Errorf("claude: %v", claude)
	}
	claudeArgs := []string{}
	for _, a := range claude["args"].([]any) {
		claudeArgs = append(claudeArgs, a.(string))
	}
	line := func(command any) []string {
		words := strings.Fields(command.(string))
		if words[0] != "pacer" {
			t.Errorf("%v does not run pacer", command)
		}
		return words[1:]
	}
	const usual = `{"tool_input":{"command":"go test ./..."}}`
	for agent, c := range map[string]struct {
		args  []string
		input string
	}{
		"claude-code": {claudeArgs, usual},
		"codex":       {line(preToolUse(readJSON(t, "plugins/pacer/hooks/codex.json")["hooks"].(map[string]any))["command"]), usual},
		"kimi":        {line(readJSON(t, "plugins/pacer/.kimi-plugin/plugin.json")["hooks"].([]any)[0].(map[string]any)["command"]), usual},
		"antigravity": {line(preToolUse(readJSON(t, "plugins/pacer/hooks.json")["pacer"].(map[string]any))["command"]),
			`{"toolCall":{"args":{"CommandLine":"go test ./..."}}}`},
	} {
		cmd := command(home, c.args...)
		cmd.Stdin = strings.NewReader(c.input)
		out, err := cmd.Output()
		if err != nil || !strings.Contains(string(out), `"deny"`) {
			t.Errorf("%s: %v: %s", agent, err, out)
		}
		log, _ := os.ReadFile(filepath.Join(home, "hook.jsonl"))
		if !strings.Contains(string(log), `"agent":"`+agent+`"`) {
			t.Errorf("%s is not named in the log: %s", agent, log)
		}
	}
}
