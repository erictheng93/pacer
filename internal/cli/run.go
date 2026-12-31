package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
)

// Exit codes of pacer run for failures before the command starts.
const (
	runTimedOut    = 124
	runFailed      = 125
	runCannotStart = 126
	runNotFound    = 127
)

// slotsPlaceholder in the command's arguments becomes the granted count. Unlike
// braces or percent signs, no shell gives these characters a meaning.
const slotsPlaceholder = "__SLOTS__"

// maxRetryDelay is shorter than the daemon's hint, which is meant for agents:
// here asking again is cheap, and freed slots should not sit idle.
const maxRetryDelay = time.Second

const (
	releaseTimeout = 5 * time.Second
	renewTimeout   = 10 * time.Second
)

func notifySignals(c chan<- os.Signal) func() {
	for _, s := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		// A shell that started pacer with a signal ignored means the command to
		// ignore it too; Notify would undo that.
		if !signal.Ignored(s) {
			signal.Notify(c, s)
		}
	}
	return func() { signal.Stop(c) }
}

func (a *app) runError(exit int, format string, args ...any) int {
	a.warn(format, args...)
	return exit
}

func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.stderr, "pacer: "+format+"\n", args...)
}

func (a *app) run(args []string) int {
	var argv []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, argv = args[:i], args[i+1:]
	}
	f := newFlags("run")
	task := f.String("task", "", "")
	count := f.Int("count", 1, "")
	allowPartial := f.Bool("allow-partial", false, "")
	owner := f.String("owner", "run-"+strconv.Itoa(os.Getpid()), "")
	wait := f.Duration("wait", time.Minute, "")
	// parseFlags reports usage errors as 2; before the command starts run says 125.
	set, exit, ok := a.parseFlags(f, args, "task")
	if !ok {
		if exit == exitUsage {
			return runFailed
		}
		return exit
	}
	if *wait < 0 {
		return a.runError(runFailed, "run: --wait must not be negative")
	}
	if len(argv) == 0 {
		return a.runError(runFailed, "run: missing command; put it after --")
	}

	// Found before acquiring, so that a bad command never holds slots.
	path, err := exec.LookPath(argv[0])
	if err != nil {
		exit := runCannotStart
		if (errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)) && !unrunnable(argv[0]) {
			exit = runNotFound
		}
		return a.runError(exit, "run: %v", err)
	}
	if slices.ContainsFunc(argv[1:], func(s string) bool { return strings.Contains(s, slotsPlaceholder) }) && !set["allow-partial"] {
		*allowPartial = true // the command adapts to what it gets
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Args[0] = argv[0]
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.stdin, a.stdout, a.stderr

	signals := make(chan os.Signal, 4)
	defer a.notify(signals)()

	// A run inside a run would wait for slots its parent holds. An agent_spawn
	// lease pays for the agent itself, not for the commands it runs.
	if os.Getenv("PACER_LEASE_ID") != "" && os.Getenv("PACER_TASK_TYPE") != "agent_spawn" {
		if outer, err := strconv.Atoi(os.Getenv("PACER_GRANTED_COUNT")); err == nil && *count > outer {
			a.warn("the outer pacer run holds %d slots, not %d; no more are acquired", outer, *count)
			*count = outer
		}
		fillSlots(cmd, *count)
		return a.execute(cmd, signals, nil, *count)
	}

	c, _, err := a.connect()
	if err != nil {
		return a.runError(runFailed, "%v", err)
	}
	request := protocol.AcquireRequest{TaskType: *task, RequestedCount: *count, Owner: *owner, AllowPartial: allowPartial}
	lease, exit := a.waitForLease(c, request, *wait, signals)
	if lease == nil {
		return exit
	}

	// Exec keeps the last of duplicate variables, so appending replaces.
	cmd.Env = append(os.Environ(),
		"PACER_LEASE_ID="+*lease.LeaseID,
		"PACER_GRANTED_COUNT="+strconv.Itoa(lease.GrantedCount),
		"PACER_TASK_TYPE="+lease.TaskType)

	fillSlots(cmd, lease.GrantedCount)

	stop, stopped := make(chan struct{}), make(chan string)
	go func() { stopped <- a.keepAlive(c, request, *lease, stop) }()
	log := &runLog{client: c, task: *task}
	defer log.flush(a) // wait for the log only after returning the slots
	// Deferred so that the lease is released however the command ends.
	defer func() {
		close(stop)
		a.releaseLease(c, <-stopped)
	}()
	return a.execute(cmd, signals, log, lease.GrantedCount)
}

func fillSlots(cmd *exec.Cmd, n int) {
	for i := 1; i < len(cmd.Args); i++ {
		cmd.Args[i] = strings.ReplaceAll(cmd.Args[i], slotsPlaceholder, strconv.Itoa(n))
	}
}

// unrunnable reports whether a command that LookPath rejected does exist.
func unrunnable(name string) bool {
	if filepath.Base(name) != name {
		_, err := os.Stat(name)
		return err == nil
	}
	if runtime.GOOS == "windows" {
		return false // without a known extension it is not a command
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func signalExit(s os.Signal) int {
	n, _ := s.(syscall.Signal)
	return 128 + int(n)
}

// waitForLease returns a granted lease, or nil and the exit code.
func (a *app) waitForLease(c client, request protocol.AcquireRequest, wait time.Duration, signals <-chan os.Signal) (*protocol.AcquireResponse, int) {
	deadline := time.Now().Add(wait)
	for waiting := false; ; waiting = true {
		// Not cancelled by a signal: the daemon might grant a lease nobody learns of.
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		lease, err := c.Acquire(ctx, request)
		cancel()
		if err != nil {
			return nil, a.runError(runFailed, "%v", err)
		}
		granted := lease.GrantedCount > 0 && lease.LeaseID != nil
		select {
		case s := <-signals:
			if granted {
				a.releaseLease(c, *lease.LeaseID)
			}
			return nil, signalExit(s)
		default:
		}
		if granted {
			return &lease, exitOK
		}

		left := time.Until(deadline)
		if left <= 0 {
			hint := ""
			if request.RequestedCount > 1 && !*request.AllowPartial {
				hint = fmt.Sprintf("; all %d were required: write %s for the number of workers to take fewer", request.RequestedCount, slotsPlaceholder)
			}
			return nil, a.runError(runTimedOut, "no slots after waiting %v: %s%s", wait, lease.Reason, hint)
		}
		if !waiting {
			a.warn("waiting up to %v for slots: %s", wait, lease.Reason)
		}
		delay := time.Duration(lease.RetryAfterMS) * time.Millisecond
		if delay <= 0 || delay > maxRetryDelay {
			delay = maxRetryDelay
		}
		select {
		case s := <-signals:
			return nil, signalExit(s)
		case <-time.After(min(delay, left)):
		}
	}
}

func (a *app) period(ttlSeconds int) time.Duration {
	if a.heartbeat > 0 {
		return a.heartbeat
	}
	return time.Duration(ttlSeconds) * time.Second / 3
}

// keepAlive renews the lease until stop closes and returns the ID to release.
// Problems are only warnings: the command is never killed.
func (a *app) keepAlive(c client, request protocol.AcquireRequest, lease protocol.AcquireResponse, stop <-chan struct{}) string {
	id := *lease.LeaseID
	// The command already runs with this many, so a smaller grant would not do.
	request.RequestedCount, request.AllowPartial = lease.GrantedCount, new(false)
	ticker := time.NewTicker(a.period(lease.TTLSeconds))
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return id
		case <-ticker.C:
		}
		// Calls are not cancelled by stop, so that a new lease is never lost.
		ctx, cancel := context.WithTimeout(context.Background(), renewTimeout)
		_, err := c.Renew(ctx, id, nil)
		var pe *protocol.Error
		switch {
		case errors.As(err, &pe) && pe.Code == protocol.CodeLeaseNotFound:
			// The daemon restarted or the lease expired. If this fails, the next
			// renewal fails the same way and tries again.
			again, err := c.Acquire(ctx, request)
			switch {
			case err != nil:
				a.warn("lease lost, will retry: %v", err)
			case again.GrantedCount == 0 || again.LeaseID == nil:
				a.warn("lease lost, will retry: %s", strings.TrimSpace(again.Reason))
			default:
				id = *again.LeaseID
				ticker.Reset(a.period(again.TTLSeconds))
				a.warn("lease was lost; acquired a new one")
			}
		case err != nil:
			a.warn("could not renew the lease: %v", err)
		}
		cancel()
	}
}

func (a *app) releaseLease(c client, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	if _, err := c.Release(ctx, id); err != nil {
		a.warn("could not release the lease, it will expire: %v", err)
	}
}

// execute runs cmd to completion and returns its exit code.
func (a *app) execute(cmd *exec.Cmd, signals <-chan os.Signal, log *runLog, slots int) int {
	select {
	case s := <-signals:
		return signalExit(s)
	default:
	}
	tool := a.checkWorkers(cmd.Args, slots)
	if err := cmd.Start(); err != nil {
		return a.runError(runCannotStart, "run: %v", err)
	}
	if log != nil { // nested commands are part of the outer tree
		defer log.observe(cmd, tool, slots)()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case s := <-signals:
			if needsForward(s) {
				cmd.Process.Signal(s) // fails only if it has already exited
			}
		case err := <-done:
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				a.warn("run: %v", err)
			}
			if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return signalExit(status.Signal())
			}
			return cmd.ProcessState.ExitCode()
		}
	}
}
