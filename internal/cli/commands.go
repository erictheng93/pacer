// Package cli implements the pacer command line.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/mcpserver"
	"github.com/erictheng93/pacer/internal/protocol"
)

const usage = `Usage:
  pacer budget --task <type> [--json]
  pacer lease acquire --task <type> --count <n> --owner <name>
                      [--ttl <seconds>] [--strict] [--idempotency-key <key>] [--json]
  pacer lease renew   --id <id> [--ttl <seconds>] [--json]
  pacer lease release --id <id> [--json]
  pacer lease list    [--json]
  pacer run --task <type> [--count <n>] [--allow-partial] [--owner <name>]
            [--wait <duration>] -- <command> [args...]
            # __SLOTS__ in args becomes the granted count and allows a partial grant
  pacer status  [--json]
  pacer stats   [--days <n>] [--json]
  pacer doctor  [--json]
  pacer stop    [--force] [--json]
  pacer hook [--agent <name>]   # for the PreToolUse hook of a coding agent
  pacer mcp
  pacer daemon          # internal; started automatically
  pacer version
`

const (
	exitOK          = 0
	exitInternal    = 1
	exitUsage       = 2
	exitThrottled   = 3
	exitUnavailable = 4
	exitNoLease     = 5
	exitCapacity    = 6
)

// callTimeout only guards against a hung daemon; it covers a cold start.
const callTimeout = 30 * time.Second

// client is the part of *daemon.Client the commands use.
type client interface {
	RecordRun(e protocol.RunEvent) error
	Budget(ctx context.Context, taskType string) (protocol.Budget, error)
	Acquire(ctx context.Context, r protocol.AcquireRequest) (protocol.AcquireResponse, error)
	Renew(ctx context.Context, id string, ttl *int) (protocol.RenewResponse, error)
	Release(ctx context.Context, id string) (protocol.ReleaseResponse, error)
	List(ctx context.Context) (protocol.LeaseList, error)
	Status(ctx context.Context) (protocol.Status, error)
	Health(ctx context.Context) (protocol.Health, error)
	Stop(ctx context.Context, force bool) (protocol.ShutdownResponse, error)
}

type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	version        string
	json           bool

	// Replaced by tests.
	newClient func(dir string) client
	notify    func(chan<- os.Signal) (stop func())
	heartbeat time.Duration // 0 means a third of the lease TTL
}

func newApp(stdin io.Reader, stdout, stderr io.Writer, version string) *app {
	return &app{
		stdin: stdin, stdout: stdout, stderr: stderr, version: version,
		newClient: func(dir string) client { return daemon.NewClient(dir, version) },
		notify:    notifySignals,
	}
}

// Main runs one command and returns its exit code. args excludes the program name.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer, version string) int {
	return newApp(stdin, stdout, stderr, version).main(args)
}

func (a *app) main(args []string) int {
	var cmd string
	if len(args) > 0 {
		cmd = args[0]
	}
	// Found before flag parsing so that flag errors are reported as JSON too.
	// run's stdout belongs to its command and mcp's to the protocol.
	a.json = cmd != "run" && cmd != "mcp" && cmd != "hook" && wantsJSON(args)

	switch cmd {
	case "budget":
		return a.budget(args[1:])
	case "lease":
		return a.lease(args[1:])
	case "run":
		return a.run(args[1:])
	case "status":
		return a.status(args[1:])
	case "stats":
		return a.stats(args[1:])
	case "doctor":
		return a.doctor(args[1:])
	case "stop":
		return a.stop(args[1:])
	case "hook":
		return a.hook(args[1:])
	case "mcp":
		return a.mcp(args[1:])
	case "daemon":
		return a.daemon(args[1:])
	case "version":
		return a.printVersion(args[1:])
	case "-h", "-help", "--help", "help":
		return a.help()
	case "", "-json", "--json":
		return a.usageError("missing command; see pacer --help")
	}
	return a.usageError("unknown command %q; see pacer --help", cmd)
}

func wantsJSON(args []string) bool {
	for _, arg := range args {
		name, value, hasValue := strings.Cut(arg, "=")
		if name == "-json" || name == "--json" {
			on, err := strconv.ParseBool(value)
			return !hasValue || err != nil || on
		}
	}
	return false
}

func (a *app) help() int {
	if a.json {
		return a.emit(map[string]string{"usage": usage}, exitOK)
	}
	fmt.Fprint(a.stdout, usage)
	return exitOK
}

// fail reports a failure on stderr and, with --json, as the object on stdout.
func (a *app) fail(exit int, e *protocol.Error, message string) int {
	fmt.Fprintln(a.stderr, "pacer:", message)
	if a.json {
		return a.emit(protocol.ErrorBody{Error: e}, exit)
	}
	return exit
}

func (a *app) usageError(format string, args ...any) int {
	m := fmt.Sprintf(format, args...)
	return a.fail(exitUsage, &protocol.Error{Code: protocol.CodeInvalidArgument, Message: m}, m)
}

// failErr maps a client error to the exit codes of IMPLEMENTATION.md 9.1.
func (a *app) failErr(err error) int {
	var pe *protocol.Error
	var ue *daemon.UnavailableError
	var ce *daemon.ConfigError
	exit, code := exitInternal, protocol.CodeInternal
	switch {
	case errors.As(err, &pe):
		switch pe.Code {
		case protocol.CodeInvalidArgument, protocol.CodeIdempotencyKeyConflict:
			exit = exitUsage
		case protocol.CodeLeaseNotFound:
			exit = exitNoLease
		case protocol.CodeProfileExceedsCapacity:
			exit = exitCapacity
		case protocol.CodeActiveLeases:
			exit = exitUnavailable
		}
		return a.fail(exit, pe, err.Error())
	case errors.As(err, &ce):
		exit, code = exitUsage, protocol.CodeInvalidArgument
	case errors.As(err, &ue):
		exit = exitUnavailable
	}
	return a.fail(exit, &protocol.Error{Code: code, Message: err.Error()}, err.Error())
}

// emit writes the single JSON object of a --json command.
func (a *app) emit(v any, exit int) int {
	if err := json.NewEncoder(a.stdout).Encode(v); err != nil {
		fmt.Fprintln(a.stderr, "pacer:", err)
		return exitInternal
	}
	return exit
}

// output prints v as JSON or through text.
func (a *app) output(v any, exit int, text func()) int {
	if a.json {
		return a.emit(v, exit)
	}
	text()
	return exit
}

func (a *app) printf(format string, args ...any) { fmt.Fprintf(a.stdout, format, args...) }

func newFlags(name string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard) // errors are reported by fail
	return f
}

// parse handles --json, help, stray arguments and required flags. When ok is
// false the command is over and exit is its result.
func (a *app) parse(f *flag.FlagSet, args []string, required ...string) (set map[string]bool, exit int, ok bool) {
	f.Bool("json", false, "") // read by wantsJSON
	return a.parseFlags(f, args, required...)
}

// parseFlags is parse for the commands without --json.
func (a *app) parseFlags(f *flag.FlagSet, args []string, required ...string) (set map[string]bool, exit int, ok bool) {
	switch err := f.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return nil, a.help(), false
	case err != nil:
		return nil, a.usageError("%s: %v", f.Name(), err), false
	case f.NArg() > 0:
		return nil, a.usageError("%s: unexpected argument %q", f.Name(), f.Arg(0)), false
	}
	set = map[string]bool{}
	f.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	for _, name := range required {
		if !set[name] {
			return nil, a.usageError("%s: --%s is required", f.Name(), name), false
		}
	}
	return set, exitOK, true
}

func (a *app) connect() (client, string, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, "", err
	}
	return a.newClient(dir), dir, nil
}

// call connects and runs one client method.
func call[T any](a *app, f func(client, context.Context) (T, error)) (T, error) {
	c, _, err := a.connect()
	if err != nil {
		var zero T
		return zero, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	return f(c, ctx)
}

func (a *app) budget(args []string) int {
	f := newFlags("budget")
	task := f.String("task", "", "")
	if _, exit, ok := a.parse(f, args, "task"); !ok {
		return exit
	}
	b, err := call(a, func(c client, ctx context.Context) (protocol.Budget, error) { return c.Budget(ctx, *task) })
	if err != nil {
		return a.failErr(err)
	}
	exit := exitOK
	if b.Throttle {
		exit = exitThrottled
	}
	return a.output(b, exit, func() {
		a.printf("%s: recommended %d, max safe %d (limited by %s)\n%s\n",
			b.TaskType, b.RecommendedConcurrency, b.MaxSafeConcurrency, b.LimitingFactor, b.Reason)
		if b.Throttle && b.RetryAfterMS > 0 {
			a.printf("retry after %d ms\n", b.RetryAfterMS)
		}
	})
}

func (a *app) lease(args []string) int {
	var sub string
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "acquire":
		return a.acquire(args[1:])
	case "renew":
		return a.renew(args[1:])
	case "release":
		return a.release(args[1:])
	case "list":
		return a.list(args[1:])
	case "-h", "-help", "--help":
		return a.help()
	}
	return a.usageError("lease: want acquire, renew, release or list")
}

func (a *app) acquire(args []string) int {
	f := newFlags("lease acquire")
	var r protocol.AcquireRequest
	f.StringVar(&r.TaskType, "task", "", "")
	f.IntVar(&r.RequestedCount, "count", 0, "")
	f.StringVar(&r.Owner, "owner", "", "")
	f.StringVar(&r.IdempotencyKey, "idempotency-key", "", "")
	ttl := f.Int("ttl", 0, "")
	strict := f.Bool("strict", false, "")
	set, exit, ok := a.parse(f, args, "task", "count", "owner")
	if !ok {
		return exit
	}
	if set["ttl"] {
		r.TTLSeconds = ttl
	}
	if *strict {
		r.AllowPartial = new(false)
	}
	l, err := call(a, func(c client, ctx context.Context) (protocol.AcquireResponse, error) { return c.Acquire(ctx, r) })
	if err != nil {
		return a.failErr(err)
	}
	if l.GrantedCount == 0 {
		return a.output(l, exitThrottled, func() {
			a.printf("not granted (limited by %s): %s\nretry after %d ms\n", l.LimitingFactor, l.Reason, l.RetryAfterMS)
		})
	}
	return a.output(l, exitOK, func() {
		a.printf("lease %s: granted %d of %d %s, ttl %d s\n", deref(l.LeaseID), l.GrantedCount, l.RequestedCount, l.TaskType, l.TTLSeconds)
	})
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (a *app) renew(args []string) int {
	f := newFlags("lease renew")
	id := f.String("id", "", "")
	ttl := f.Int("ttl", 0, "")
	set, exit, ok := a.parse(f, args, "id")
	if !ok {
		return exit
	}
	if !set["ttl"] {
		ttl = nil
	}
	r, err := call(a, func(c client, ctx context.Context) (protocol.RenewResponse, error) { return c.Renew(ctx, *id, ttl) })
	if err != nil {
		return a.failErr(err)
	}
	return a.output(r, exitOK, func() {
		a.printf("lease %s renewed: %d slots, expires %s\n", r.LeaseID, r.GrantedCount, r.ExpiresAt.Local().Format(time.RFC3339))
	})
}

func (a *app) release(args []string) int {
	f := newFlags("lease release")
	id := f.String("id", "", "")
	if _, exit, ok := a.parse(f, args, "id"); !ok {
		return exit
	}
	r, err := call(a, func(c client, ctx context.Context) (protocol.ReleaseResponse, error) { return c.Release(ctx, *id) })
	if err != nil {
		return a.failErr(err)
	}
	return a.output(r, exitOK, func() {
		if r.Released {
			a.printf("lease %s released\n", r.LeaseID)
		} else {
			a.printf("lease %s was not active; nothing released\n", r.LeaseID)
		}
	})
}

func (a *app) list(args []string) int {
	if _, exit, ok := a.parse(newFlags("lease list"), args); !ok {
		return exit
	}
	l, err := call(a, client.List)
	if err != nil {
		return a.failErr(err)
	}
	return a.output(l, exitOK, func() {
		if len(l.Leases) == 0 {
			a.printf("no active leases\n")
			return
		}
		w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "LEASE ID\tTASK\tCOUNT\tOWNER\tAGE\tTTL LEFT")
		for _, i := range l.Leases {
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%ds\t%ds\n", i.LeaseID, i.TaskType, i.GrantedCount, i.Owner, i.AgeSeconds, i.RemainingTTLSeconds)
		}
		w.Flush()
	})
}

func (a *app) status(args []string) int {
	if _, exit, ok := a.parse(newFlags("status"), args); !ok {
		return exit
	}
	s, err := call(a, client.Status)
	if err != nil {
		return a.failErr(err)
	}
	return a.output(s, exitOK, func() {
		brake := "off"
		if s.CPUBrakeActive {
			brake = "ON"
		}
		a.printf("daemon:  %s, up %d s\n", s.Version, s.UptimeSeconds)
		a.printf("cpu:     %.1f%% now, %.1f%% average, %.4g cores, brake %s\n", s.CPUCurrentPct, s.CPUEMAPct, s.LogicalCores, brake)
		a.printf("ram:     %.0f MB free now, %.0f MB average, %.0f MB total, %.0f MB reserved\n",
			s.AvailRAMCurrentMB, s.AvailRAMEMAMB, s.TotalRAMMB, s.EffectiveReserveRAMMB)
		a.printf("disk:    %.0f MB free\n", s.DiskFreeMB)
		a.printf("sample:  %d ms old\n", s.SampleAgeMS)
		a.printf("leases:  %d active\n", s.ActiveLeasesCount)
	})
}

func (a *app) stop(args []string) int {
	f := newFlags("stop")
	force := f.Bool("force", false, "")
	if _, exit, ok := a.parse(f, args); !ok {
		return exit
	}
	r, err := call(a, func(c client, ctx context.Context) (protocol.ShutdownResponse, error) { return c.Stop(ctx, *force) })
	if err != nil {
		return a.failErr(err)
	}
	return a.output(r, exitOK, func() {
		if r.Stopped {
			a.printf("daemon stopped\n")
		} else {
			a.printf("no daemon was running\n")
		}
	})
}

func (a *app) mcp(args []string) int {
	if _, exit, ok := a.parseFlags(newFlags("mcp"), args); !ok {
		return exit
	}
	dir, err := config.Dir()
	if err != nil {
		return a.failErr(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		return a.failErr(&daemon.ConfigError{Err: err})
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := mcpserver.ServeStdio(ctx, a.newClient(dir), cfg, a.version); err != nil && ctx.Err() == nil {
		return a.failErr(err)
	}
	return exitOK
}

func (a *app) daemon(args []string) int {
	if _, exit, ok := a.parseFlags(newFlags("daemon"), args); !ok {
		return exit
	}
	dir, err := config.Dir()
	if err != nil {
		return a.failErr(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := daemon.Serve(ctx, daemon.Options{Dir: dir, Version: a.version}); err != nil && !errors.Is(err, context.Canceled) {
		return a.failErr(err)
	}
	return exitOK
}

func (a *app) printVersion(args []string) int {
	// version has no --json, so it is parsed without it.
	if _, exit, ok := a.parseFlags(newFlags("version"), args); !ok {
		return exit
	}
	a.printf("pacer %s\n", a.version)
	return exitOK
}
