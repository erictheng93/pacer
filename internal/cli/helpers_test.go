package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/broker"
	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

// brokerClient puts a real broker behind the client interface, without the daemon.
type brokerClient struct{ b *broker.Broker }

func (c brokerClient) RecordRun(protocol.RunEvent) error { return nil }

func (c brokerClient) Budget(_ context.Context, t string) (protocol.Budget, error) {
	return c.b.Budget(t)
}
func (c brokerClient) Acquire(_ context.Context, r protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	return c.b.Acquire(r)
}
func (c brokerClient) Renew(_ context.Context, id string, ttl *int) (protocol.RenewResponse, error) {
	return c.b.Renew(id, ttl)
}
func (c brokerClient) Release(_ context.Context, id string) (protocol.ReleaseResponse, error) {
	return c.b.Release(id), nil
}
func (c brokerClient) List(context.Context) (protocol.LeaseList, error) { return c.b.List(), nil }
func (c brokerClient) Status(context.Context) (protocol.Status, error)  { return c.b.Status(), nil }
func (c brokerClient) Health(context.Context) (protocol.Health, error) {
	return protocol.Health{Service: protocol.ServiceName, Version: "1.2.3", APIVersion: protocol.APIVersion, PID: 1}, nil
}
func (c brokerClient) Stop(context.Context, bool) (protocol.ShutdownResponse, error) {
	return protocol.ShutdownResponse{Stopped: true}, nil
}

// failing injects one error into every call.
type failing struct {
	client
	err error
}

func (f failing) Budget(context.Context, string) (protocol.Budget, error) {
	return protocol.Budget{}, f.err
}
func (f failing) Acquire(context.Context, protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	return protocol.AcquireResponse{}, f.err
}
func (f failing) Renew(context.Context, string, *int) (protocol.RenewResponse, error) {
	return protocol.RenewResponse{}, f.err
}
func (f failing) Release(context.Context, string) (protocol.ReleaseResponse, error) {
	return protocol.ReleaseResponse{}, f.err
}
func (f failing) List(context.Context) (protocol.LeaseList, error) {
	return protocol.LeaseList{}, f.err
}
func (f failing) Status(context.Context) (protocol.Status, error) { return protocol.Status{}, f.err }
func (f failing) Health(context.Context) (protocol.Health, error) { return protocol.Health{}, f.err }
func (f failing) Stop(context.Context, bool) (protocol.ShutdownResponse, error) {
	return protocol.ShutdownResponse{}, f.err
}

// newBroker takes about a second to warm up.
func newBroker(t *testing.T) *broker.Broker {
	t.Helper()
	fake := provider.NewFake(provider.Snapshot{LogicalCores: 16, TotalRAMMB: 65536, AvailRAMMB: 60000, DiskFreeMB: 1e6})
	b := broker.New(config.Default(), fake, time.Now)
	if err := b.WarmUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return b
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type harness struct {
	app      *app
	out, err *syncBuffer
	signals  chan chan<- os.Signal // receives the channel pacer listens on
}

func newHarness(t *testing.T, c client) *harness {
	t.Helper()
	t.Setenv("PACER_HOME", filepath.Clean(t.TempDir())) // GOTMPDIR may be spelled with slashes on Windows
	t.Setenv("PACER_LEASE_ID", "")                      // the tests may themselves run under pacer run
	t.Setenv("PACER_TASK_TYPE", "")
	h := &harness{out: &syncBuffer{}, err: &syncBuffer{}, signals: make(chan chan<- os.Signal, 1)}
	h.app = newApp(strings.NewReader(""), h.out, h.err, "1.2.3")
	h.app.newClient = func(string) client {
		if c == nil {
			t.Error("this command must not need the daemon")
		}
		return c
	}
	h.app.notify = func(ch chan<- os.Signal) func() {
		select { // keep only the latest
		case <-h.signals:
		default:
		}
		h.signals <- ch
		return func() {}
	}
	return h
}

func (h *harness) run(args ...string) int {
	h.out.b.Reset()
	h.err.b.Reset()
	return h.app.main(args)
}

// oneObject decodes stdout, which must hold exactly one JSON object.
func oneObject(t *testing.T, s string) map[string]any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		t.Fatalf("stdout is not a JSON object: %v: %q", err, s)
	}
	if _, err := d.Token(); err != io.EOF {
		t.Fatalf("stdout holds more than one value: %q", s)
	}
	return m
}

func errorCode(t *testing.T, s string) string {
	t.Helper()
	e, ok := oneObject(t, s)["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error object in %q", s)
	}
	code, _ := e["code"].(string)
	return code
}
