package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/protocol"
)

// hookTimeout covers a cold start of the daemon.
const hookTimeout = 8 * time.Second

// hook reads a PreToolUse event of a coding agent and denies heavy commands that
// bypass pacer. It prints nothing otherwise: an explicit "allow" would skip the
// agent's permission prompt. Every failure lets the command through, and none
// may exit with 2, which agents take for a denial.
func (a *app) hook(args []string) int {
	f := newFlags("hook")
	agent := f.String("agent", "", "")
	if _, exit, ok := a.parseFlags(f, args); !ok {
		return min(exit, exitInternal)
	}
	var in struct {
		SessionID string `json:"session_id"`
		ToolUseID string `json:"tool_use_id"`
		CWD       string `json:"cwd"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`

		// Antigravity has names of its own.
		ConversationID string `json:"conversationId"`
		ToolCall       *struct {
			ID   string `json:"id"`
			Args struct {
				CommandLine string `json:"CommandLine"`
			} `json:"args"`
		} `json:"toolCall"`
	}
	b, err := io.ReadAll(a.stdin)
	if err != nil || json.Unmarshal(bytes.TrimPrefix(b, []byte("\ufeff")), &in) != nil {
		return exitOK // such as a tool whose command is not text
	}
	pass := func() int { return exitOK }
	deny := func(reason string) any {
		return map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}}
	}
	if in.ToolCall != nil {
		in.SessionID, in.ToolUseID, in.ToolInput.Command = in.ConversationID, in.ToolCall.ID, in.ToolCall.Args.CommandLine
		pass = func() int { return a.emit(struct{}{}, exitOK) } // it takes no output for an error
		deny = func(reason string) any { return map[string]string{"decision": "deny", "reason": reason} }
	}
	outcome, rule, reason := inspectCommand(in.ToolInput.Command)
	if outcome == "" {
		return pass()
	}
	dir, err := config.Dir()
	if err != nil {
		return pass()
	}
	if outcome == protocol.HookBlocked {
		// Also starts the daemon, which the command could not do in a sandbox.
		ctx, cancel := context.WithTimeout(context.Background(), hookTimeout)
		defer cancel()
		if _, err := a.newClient(dir).Status(ctx); err != nil {
			a.warn("hook: let %q through: %v", rule, err)
			outcome = protocol.HookUnavailable
		}
	}
	e := protocol.HookEvent{Time: time.Now().UTC(), Outcome: outcome, Rule: rule, Reason: reason,
		Agent: *agent, SessionID: in.SessionID, ToolUseID: in.ToolUseID}
	if project := cmp.Or(os.Getenv("CLAUDE_PROJECT_DIR"), in.CWD); project != "" {
		e.Project = filepath.Base(project)
	}
	if err := daemon.AppendLine(filepath.Join(dir, daemon.HookFile), e); err != nil {
		a.warn("hook: could not record: %v", err)
	}
	if outcome != protocol.HookBlocked {
		return pass()
	}
	return a.emit(deny(denial(rule)), exitOK)
}

func denial(rule string) string {
	program, _, _ := strings.Cut(rule, " ")
	hint := example(rule)
	if packageScript(program) {
		hint += "\n" + scriptHint
	}
	return fmt.Sprintf("pacer limits heavy commands to what this computer can take. Run this %q through it:\n"+
		"  pacer run --task cpu_heavy %s\n"+
		"Wrap only the heavy part; keep cd, pipes, redirects and VAR=value before or after it. "+
		"--count is the most workers you want. Write __SLOTS__ literally where the command takes their number: pacer replaces it with the slots it gets, which may be fewer. "+
		"With a fixed number instead, the command waits until all of them are free. "+
		"Exit code 124 means no slots were free: try again later, do not bypass pacer.\n"+
		"If this is not a build, test, type check or lint, prefix the command with PACER_SKIP=wrong-match "+
		"(PowerShell: $env:PACER_SKIP='wrong-match'; ...). It is recorded.", rule, hint)
}

var (
	skipVariable = regexp.MustCompile(`(?:^|\s)(?:\$env:)?PACER_SKIP\s*=\s*([\w-]{0,40})`)
	assignment   = regexp.MustCompile(`^\w+=`)
	duration     = regexp.MustCompile(`^[\d.]+[smhd]?$`)
	heavyScript  = regexp.MustCompile(`^(build|test|type-?check)([:-].*)?$`)
	shellCommand = regexp.MustCompile(`^-[a-z]*c$`)
	heavyTarget  = regexp.MustCompile(`^(all|build|test|check|-j.*|--jobs.*)$`)
)

// inspectCommand classifies a shell command line. outcome is empty if nothing
// in it is heavy.
//
// ponytail: this splits the command roughly instead of parsing two shells. It
// does not look into script files, functions, powershell -Command or $(...)
// within quotes.
func inspectCommand(command string) (outcome, rule, reason string) {
	for _, words := range expand(splitCommands(command)) {
		if m := skipVariable.FindStringSubmatch(strings.Join(words, " ")); m != nil {
			outcome, reason = protocol.HookSkipped, m[1]
		}
		words = unwrap(words)
		if len(words) > 1 && program(words[0]) == "pacer" && words[1] == "run" {
			if rule == "" {
				rule = "other"
				if i := slices.Index(words, "--"); i >= 0 {
					rule = cmp.Or(anyHeavy(words[i+1:]), rule)
				}
			}
			if outcome == "" {
				outcome = protocol.HookPaced
			}
			continue
		}
		if r := heavy(words); r != "" {
			if outcome != protocol.HookSkipped {
				return protocol.HookBlocked, r, ""
			}
			rule = r
		}
	}
	if rule == "" {
		return "", "", "" // PACER_SKIP on a command that is not heavy
	}
	return outcome, rule, reason
}

// expand adds the commands that bash -c and the like run.
func expand(commands [][]string) [][]string {
	var all [][]string
	for _, words := range commands {
		all = append(all, words)
		words = unwrap(words)
		if len(words) == 0 || !isShell(program(words[0])) {
			continue
		}
		if i := slices.IndexFunc(words, shellCommand.MatchString); i > 0 && i+1 < len(words) {
			all = append(all, expand(splitCommands(words[i+1]))...)
		}
	}
	return all
}

// anyHeavy names the first rule that a command, or one within it, matches.
func anyHeavy(words []string) string {
	for _, words := range expand([][]string{words}) {
		if r := heavy(unwrap(words)); r != "" {
			return r
		}
	}
	return ""
}

func isShell(name string) bool {
	return name == "bash" || name == "sh" || name == "zsh"
}

func program(word string) string {
	name := strings.ToLower(path.Base(strings.ReplaceAll(word, `\`, "/")))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

// dropFlags removes leading flags, and the values of those in withValue.
func dropFlags(words []string, withValue ...string) []string {
	for len(words) > 0 && strings.HasPrefix(words[0], "-") {
		n := 1
		if slices.Contains(withValue, words[0]) {
			n = min(2, len(words))
		}
		words = words[n:]
	}
	return words
}

// unwrap removes what only surrounds the program that does the work.
func unwrap(words []string) []string {
	for len(words) > 0 {
		rest := words[1:]
		switch name := program(words[0]); name {
		case "bash", "sh", "zsh":
			script := dropFlags(rest)
			if slices.ContainsFunc(rest[:len(rest)-len(script)], shellCommand.MatchString) {
				return words
			}
			words = script[min(1, len(script)):] // the script may run its arguments
		case "if", "then", "else", "elif", "do", "while", "until", "!", "{", "time", "nohup", "exec", "command", "env", "nice":
			words = dropFlags(rest, "-n")
		case "timeout":
			words = dropFlags(rest, "-k", "-s", "--kill-after", "--signal")
			if len(words) > 0 && duration.MatchString(words[0]) {
				words = words[1:]
			}
		case "npx", "bunx", "pnpx":
			words = dropFlags(rest, "-p", "--package")
		case "npm", "pnpm", "yarn", "bun":
			rest = dropFlags(rest, "-C", "--dir", "-F", "--filter", "--cwd", "--prefix", "-w", "--workspace")
			if len(rest) == 0 || !slices.Contains([]string{"exec", "x", "dlx"}, rest[0]) {
				return append([]string{name}, rest...)
			}
			words = dropFlags(rest[1:])
		case "uv", "poetry", "pipenv":
			if len(rest) == 0 || rest[0] != "run" {
				return words
			}
			words = dropFlags(rest[1:], "--with", "--extra", "--group", "-p", "--python")
		case "python", "python3", "py":
			i := slices.Index(rest, "-m")
			if i < 0 || i+1 == len(rest) || len(dropFlags(rest[:i])) > 0 {
				return words
			}
			words = rest[i+1:]
		case "php", "node":
			rest = dropFlags(rest, "-d", "-c", "-r", "-e", "-p", "--require", "--import")
			if len(rest) == 0 {
				return nil
			}
			if name == "node" {
				if !strings.Contains(rest[0], "node_modules") {
					return words
				}
				rest = append([]string{strings.TrimSuffix(rest[0], path.Ext(rest[0]))}, rest[1:]...)
			}
			words = rest
		default:
			if !assignment.MatchString(words[0]) && !strings.HasSuffix(words[0], ".sh") {
				return words
			}
			words = rest
		}
	}
	return nil
}

// heavy names the rule that a command matches, or returns "".
func heavy(words []string) string {
	if len(words) == 0 || slices.Contains(words, "--help") || slices.Contains(words, "--version") {
		return ""
	}
	name, args := program(words[0]), words[1:]
	sub := func(names ...string) string {
		if len(args) > 0 && slices.Contains(names, args[0]) {
			return name + " " + args[0]
		}
		return ""
	}
	switch name {
	case "go":
		args = dropFlags(args, "-C")
		return sub("build", "test", "vet", "install")
	case "cargo":
		if len(args) > 0 && strings.HasPrefix(args[0], "+") {
			args = args[1:]
		}
		return sub("build", "test", "check", "clippy", "bench", "install", "nextest")
	case "npm", "pnpm", "yarn", "bun":
		if len(args) > 0 && (args[0] == "run" || args[0] == "run-script") {
			args = dropFlags(args[1:])
		}
		if len(args) > 0 {
			if args[0] == "t" {
				return name + " test"
			}
			if m := heavyScript.FindStringSubmatch(args[0]); m != nil {
				return name + " " + m[1]
			}
		}
	case "tsc", "vue-tsc", "vitest", "jest", "pytest", "webpack", "ninja", "mvn", "gradle",
		"phpunit", "pest", "paratest", "phpstan", "eslint":
		return name
	case "mvnw", "gradlew":
		return strings.TrimSuffix(name, "w")
	case "playwright":
		if sub("test") != "" {
			return name
		}
	case "artisan":
		return sub("test")
	case "next", "vite":
		return sub("build", "test")
	case "turbo":
		if sub("run") != "" {
			args = args[1:]
		}
		for _, arg := range args {
			if m := heavyScript.FindStringSubmatch(arg); m != nil {
				return name + " " + m[1]
			}
		}
	case "dotnet":
		return sub("build", "test", "publish")
	case "make":
		if len(args) == 0 || slices.ContainsFunc(args, heavyTarget.MatchString) {
			return name
		}
	case "cmake":
		if slices.Contains(args, "--build") {
			return name
		}
	case "docker":
		if len(args) > 0 && (args[0] == "compose" || args[0] == "buildx") {
			args = dropFlags(args[1:], "-f", "--file", "-p", "--project-name", "--env-file", "--profile")
		}
		if r := sub("run", "exec"); r != "" {
			for i := 2; i < len(args); i++ {
				// The command follows an image or a container, never a flag.
				if !strings.HasPrefix(args[i-1], "-") && anyHeavy(args[i:]) != "" {
					return r
				}
			}
		}
		return sub("build")
	case "wsl":
		if anyHeavy(dropFlags(args, "-d", "--distribution", "-u", "--user", "--cd")) != "" {
			return name
		}
	}
	return ""
}

var (
	heredoc    = regexp.MustCompile(`(?:^|[^<])<<-?\s*(['"]?)(\w+)['"]?`)
	hereString = regexp.MustCompile(`@(['"])\s*$`)
)

// dropDocuments removes the bodies of heredocs and of PowerShell here-strings.
func dropDocuments(command string) string {
	var kept []string
	var ends []string // of the documents that are open, in order
	for line := range strings.SplitSeq(command, "\n") {
		if len(ends) > 0 {
			rest, isHere := strings.CutPrefix(line, ends[0])
			switch {
			case strings.HasSuffix(ends[0], "@") && isHere:
				ends = ends[1:]
				kept = append(kept, rest)
			case strings.TrimSpace(line) == ends[0]:
				ends = ends[1:]
			}
			continue
		}
		if m := hereString.FindStringSubmatchIndex(line); m != nil {
			ends = append(ends, line[m[2]:m[3]]+"@")
			line = line[:m[0]] + "text"
		}
		for _, m := range heredoc.FindAllStringSubmatch(line, -1) {
			ends = append(ends, m[2])
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// splitCommands returns the words of each simple command.
func splitCommands(command string) [][]string {
	var commands [][]string
	var words []string
	var word strings.Builder
	inWord := false
	endWord := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			commands = append(commands, words)
			words = nil
		}
	}
	var quote rune // the open quotation mark, if any
	comment := false
	text := []rune(dropDocuments(command))
	for i := 0; i < len(text); i++ {
		c := text[i]
		// Windows paths hold backslashes too, so only these count as escaped.
		escapes := c == '\\' && quote != '\'' && i+1 < len(text) && strings.ContainsRune("\"'\\$`;&|()<># \n", text[i+1])
		switch {
		case comment:
			if c == '\n' {
				comment = false
				endCommand()
			}
		case escapes:
			i++
			if text[i] != '\n' {
				word.WriteRune(text[i])
				inWord = true
			}
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word.WriteRune(c)
			}
		case c == '"' || c == '\'':
			quote, inWord = c, true
		case c == '#' && !inWord:
			comment = true
		case strings.ContainsRune(";&|()\n", c):
			endCommand()
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		default:
			word.WriteRune(c)
			inWord = true
		}
	}
	endCommand()
	return commands
}
