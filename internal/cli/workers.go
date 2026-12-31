package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The hook suggests a command, but only run knows the argv and actual grant.
// Keep the worker flag in one place. A missing flag is not always a problem:
// make defaults to a single job, for example.
type workerLimit struct {
	hint             string
	flags            []string
	implicitParallel bool
}

var limits = map[string]workerLimit{
	"go":         {"-p __SLOTS__", []string{"-p", "--p"}, true},
	"make":       {"-j__SLOTS__", []string{"-j", "--jobs"}, false},
	"cargo":      {"-j __SLOTS__", []string{"-j", "--jobs"}, true},
	"ninja":      {"-j __SLOTS__", []string{"-j"}, true},
	"cmake":      {"--parallel __SLOTS__", []string{"--parallel", "-j"}, false},
	"gradle":     {"--max-workers=__SLOTS__", []string{"--max-workers"}, true},
	"vitest":     {"--maxWorkers=__SLOTS__", []string{"--maxWorkers"}, true},
	"jest":       {"--maxWorkers=__SLOTS__", []string{"--maxWorkers", "-w"}, true},
	"playwright": {"--workers=__SLOTS__", []string{"--workers", "-j"}, true},
	"turbo":      {"--concurrency=__SLOTS__", []string{"--concurrency"}, true},
	"pytest":     {"-n __SLOTS__ (pytest-xdist only)", []string{"-n", "--numprocesses"}, false},
}

const scriptHint = "Check the package script's underlying tool. If it supports a worker limit, pass __SLOTS__ using that tool's flag. For npm run build, forward supported flags after --. Do not guess a flag."

func packageScript(name string) bool {
	return name == "npm" || name == "pnpm" || name == "yarn" || name == "bun"
}

// installer names a command that installs packages. The hook lets these through,
// so they are no rule of heavy; the run log tells them apart from "other".
func installer(words []string) string {
	if len(words) == 0 {
		return ""
	}
	name := program(words[0])
	switch name {
	case "npm", "pnpm", "yarn", "bun", "composer", "pip", "uv":
		if len(words) == 1 && name == "yarn" ||
			len(words) > 1 && slices.Contains([]string{"install", "i", "ci", "add", "update", "sync"}, words[1]) {
			return name + " install"
		}
	}
	return ""
}

// Only known tool names and subcommands from heavy may enter the run log.
// Even a file's basename or a package script suffix can identify a project.
func (a *app) checkWorkers(argv []string, slots int) string {
	words := unwrap(argv)
	rule := heavy(words)
	if rule == "" {
		return cmp.Or(installer(words), "other")
	}
	name, _, _ := strings.Cut(rule, " ")
	if packageScript(name) {
		a.warn("%s: %d slots granted. %s", rule, slots, scriptHint)
		return rule
	}
	limit, ok := limits[name]
	if !ok {
		return rule
	}
	args := words[1:]
	if i := slices.IndexFunc(args, func(s string) bool {
		return s == "--" || (name == "go" && s == "-args")
	}); i >= 0 {
		args = args[:i]
	}
	n, explicit := limit.workers(args)
	if (name == "jest" && (slices.Contains(args, "--runInBand") || slices.Contains(args, "-i"))) ||
		(name == "playwright" && slices.Contains(args, "--debug")) {
		n, explicit = 1, true
	}
	switch {
	case !explicit && !limit.implicitParallel:
		return rule
	case !explicit || n <= 0:
		a.warn("%s: no verifiable worker limit for %d granted slots. Defaults or automatic settings may exceed the grant. Use %s", rule, slots, limit.hint)
	case n > slots:
		a.warn("%s: %d workers exceed %d granted slots. Use %s", rule, n, slots, limit.hint)
	}
	return rule
}

// Prefer the last explicit setting. Percentages, unlimited jobs and unresolved
// values cannot establish a numeric bound. Never echo arbitrary argument text.
func (l workerLimit) workers(args []string) (int, bool) {
	for i := len(args) - 1; i >= 0; i-- {
		for _, flag := range l.flags {
			value, ok := strings.CutPrefix(args[i], flag)
			if !ok {
				continue
			}
			switch {
			case value == "":
				if i+1 < len(args) {
					value = args[i+1]
				}
			case strings.HasPrefix(value, "="):
				value = value[1:]
			case len(flag) != 2 || flag == "-p" || value[0] < '0' || value[0] > '9':
				continue
			}
			n, _ := strconv.Atoi(value)
			return n, true
		}
	}
	return 0, false
}

func example(rule string) string {
	name, _, _ := strings.Cut(rule, " ")
	if rule == "docker run" {
		return "--count 4 -- docker run --cpus=__SLOTS__ <the rest of the same command>"
	}
	switch name {
	case "vue-tsc":
		return "--count 2 -- <the same vue-tsc command>"
	case "playwright":
		return "--count 4 -- npx playwright test " + limits[name].hint + " ..."
	case "vitest":
		return "--count 4 -- npx vitest run " + limits[name].hint + " ..."
	case "jest":
		return "--count 4 -- npx jest " + limits[name].hint + " ..."
	case "cmake", "gradle", "turbo":
		return "--count 4 -- <the same command> " + limits[name].hint
	case "pytest":
		return "-- <the same pytest command>\nIf using pytest-xdist, pass --count 4 before -- and -n __SLOTS__ to pytest."
	case "docker", "npm", "pnpm", "yarn", "bun":
		return "-- <the same command>"
	}
	if limit, ok := limits[name]; ok {
		return fmt.Sprintf("--count 4 -- %s %s ...", rule, limit.hint)
	}
	return "-- <the same " + rule + " command>"
}
