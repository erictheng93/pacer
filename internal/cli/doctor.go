package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/erictheng93/pacer/internal/config"
)

const (
	statusOK   = "ok"
	statusWarn = "warn"
	statusFail = "fail"
)

type check struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

type report struct {
	OK         bool           `json:"ok"` // no check failed
	StateDir   string         `json:"state_dir"`
	ConfigPath string         `json:"config_path"`
	Config     *config.Config `json:"config"` // null when the file is invalid
	// Set only when the machine is too small for the configured RAM reserve.
	EffectiveReserveRAMMB float64 `json:"effective_reserve_ram_mb,omitempty"`
	Checks                []check `json:"checks"`
}

func (a *app) doctor(args []string) int {
	if _, exit, ok := a.parse(newFlags("doctor"), args); !ok {
		return exit
	}
	c, dir, err := a.connect()
	if err != nil {
		return a.failErr(err)
	}
	r := report{OK: true, StateDir: dir, ConfigPath: filepath.Join(dir, "config.json")}

	cfg, err := config.Load(r.ConfigPath)
	if err != nil {
		r.add("config", statusFail, err.Error())
	} else {
		r.Config = &cfg
		r.add("config", statusOK, "valid")
	}

	// Health starts the daemon, which shows whether a sandbox forbids that.
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if h, err := c.Health(ctx); err != nil {
		r.add("daemon", statusFail, err.Error()+" (in a sandbox, run any pacer command outside it first)")
	} else {
		status, message := statusOK, fmt.Sprintf("version %s, pid %d, up %d s", h.Version, h.PID, h.UptimeSeconds)
		if h.RestartPending {
			status = statusWarn
			message += "; the config or executable has changed but is not in effect yet: the daemon restarts once no lease is active, or run \"pacer stop --force\""
		} else if h.Version != a.version {
			status = statusWarn
			message += fmt.Sprintf("; this is version %s: run \"pacer stop\" to switch the daemon to it", a.version)
		}
		r.add("daemon", status, message)
		if s, err := c.Status(ctx); err != nil {
			r.add("status", statusFail, err.Error())
		} else if r.Config != nil && s.TotalRAMMB > 0 && s.EffectiveReserveRAMMB < cfg.Reserve.RAMMB {
			r.EffectiveReserveRAMMB = s.EffectiveReserveRAMMB
		}
	}

	// After Health, which creates the state directory.
	home, err := os.UserHomeDir()
	if err != nil {
		r.add("permissions", statusWarn, err.Error())
	} else {
		r.Checks = append(r.Checks, checkPermissions(runtime.GOOS, dir, home))
	}
	if runtime.GOOS == "linux" {
		r.Checks = append(r.Checks, checkContainer("/"))
	}

	exit := exitOK
	if !r.OK {
		exit = exitInternal
	}
	return a.output(r, exit, func() {
		a.printf("state dir: %s\n", r.StateDir)
		if r.Config != nil {
			b, _ := json.MarshalIndent(r.Config, "", "  ")
			a.printf("config (%s, with defaults):\n%s\n", r.ConfigPath, b)
		}
		if r.EffectiveReserveRAMMB > 0 {
			a.printf("effective_reserve_ram_mb: %.0f (lower than configured on this machine)\n", r.EffectiveReserveRAMMB)
		}
		for _, c := range r.Checks {
			a.printf("[%s] %s: %s\n", c.Status, c.Name, c.Message)
		}
	})
}

func (r *report) add(name, status, message string) {
	r.Checks = append(r.Checks, check{name, status, message})
	r.OK = r.OK && status != statusFail
}

// checkPermissions warns when other users may be able to read the token.
func checkPermissions(goos, dir, home string) check {
	warn := func(format string, args ...any) check {
		return check{"permissions", statusWarn, fmt.Sprintf(format, args...)}
	}
	if goos == "windows" {
		// Chmod means nothing there; only the home directory's ACL protects files.
		rel, err := filepath.Rel(home, dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return warn("%s is outside the user's home; other users may be able to read it", dir)
		}
		return check{"permissions", statusOK, "state directory is inside the user's home"}
	}
	for _, path := range []string{dir, filepath.Join(dir, "daemon.json")} {
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return warn("%v", err)
		}
		if mode := info.Mode().Perm(); mode&0o077 != 0 {
			return warn("%s has mode %04o; group and others should have no access", path, mode)
		}
	}
	return check{"permissions", statusOK, "private to this user"}
}

// checkContainer warns when resource limits exist that the provider cannot read.
func checkContainer(root string) check {
	if !inContainer(root) {
		return check{"container", statusOK, "not in a container"}
	}
	if _, err := os.Stat(filepath.Join(root, "sys/fs/cgroup/cgroup.controllers")); err != nil {
		return check{"container", statusWarn, "running in a container without cgroup v2; metrics may reflect the host"}
	}
	return check{"container", statusOK, "running in a container; its cgroup v2 CPU and memory limits are respected"}
}

// inContainer looks for the usual marks under root.
func inContainer(root string) bool {
	for _, mark := range []string{".dockerenv", "run/.containerenv"} {
		if _, err := os.Stat(filepath.Join(root, mark)); err == nil {
			return true
		}
	}
	b, _ := os.ReadFile(filepath.Join(root, "proc/1/cgroup"))
	for _, mark := range []string{"docker", "kubepods", "containerd", "lxc", "libpod"} {
		if strings.Contains(string(b), mark) {
			return true
		}
	}
	return false
}
