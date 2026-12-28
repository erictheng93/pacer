// Package daemon is the shared local process that owns the broker, and the
// client that finds or starts it.
package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/erictheng93/pacer/internal/broker"
	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

const (
	maxBodyBytes    = 64 << 10
	shutdownTimeout = 2 * time.Second
)

// apiVersion is a variable only so that tests can run a daemon of another version.
var apiVersion = protocol.APIVersion

type Options struct {
	Dir      string // state directory
	Version  string
	Provider provider.MetricsProvider // nil means the real machine
}

// Serve runs the daemon in the foreground until ctx is done, shutdown is
// requested, or it has been idle too long. It returns nil at once if another
// daemon already holds the lock.
func Serve(ctx context.Context, o Options) error {
	if err := makeStateDir(o.Dir); err != nil {
		return err
	}
	release, err := acquireLock(o.Dir)
	if release == nil {
		return err // nil if another daemon is running
	}
	defer release()
	// A daemon that was killed left it behind; its port may belong to another
	// program by now, and clients trust the file while the lock is held.
	if err := removeState(o.Dir); err != nil {
		return err
	}

	// Only the lock holder may empty the log: a loser would wipe the winner's.
	logPath := filepath.Join(o.Dir, logFile)
	if err := os.Truncate(logPath, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("could not truncate the log", "error", err)
	}

	// Taken before reading the config, so that a change right after is noticed.
	configPath := filepath.Join(o.Dir, "config.json")
	sources := []string{configPath}
	if exe, err := os.Executable(); err == nil {
		sources = append(sources, exe)
	}
	loaded := fingerprint(sources...)
	cfg, err := config.Load(configPath)
	if err != nil {
		return &ConfigError{err}
	}
	p := o.Provider
	if p == nil {
		if p, err = provider.NewGopsutil(cfg.DiskPaths); err != nil {
			return err
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	token := randomHex(32)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &server{
		broker: broker.New(cfg, p, time.Now), version: o.Version, host: l.Addr().String(), token: token,
		started: time.Now(), stop: cancel, sources: sources, loaded: loaded, dir: o.Dir,
	}
	s.broker.Record = func(e protocol.Event) { appendHistory(o.Dir, e) }
	if err := s.broker.WarmUp(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	s.lastRequest = time.Now()

	// Deferred calls run in reverse: stop sampling, remove daemon.json, unlock.
	defer func() {
		if err := removeState(o.Dir); err != nil {
			slog.Error("could not remove daemon.json", "error", err)
		}
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() { s.broker.Run(ctx) })
	wg.Go(func() { s.stopWhenIdle(ctx, time.Duration(cfg.IdleShutdownSeconds)*time.Second) })

	// Logged before clients can find the daemon, so whoever reaches it finds the log.
	slog.Info("daemon started", "pid", os.Getpid(), "port", port, "version", o.Version)
	if err := writeState(o.Dir, state{PID: os.Getpid(), Port: port, Token: token, Version: o.Version, APIVersion: apiVersion}); err != nil {
		return err
	}
	hs := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- hs.Serve(l) }()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	sctx, done := context.WithTimeout(context.Background(), shutdownTimeout)
	defer done()
	if err := hs.Shutdown(sctx); err != nil {
		hs.Close()
	}
	s.broker.Close()
	slog.Info("daemon stopped")
	return nil
}

func makeStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700) // it may predate us
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails since Go 1.24
	return hex.EncodeToString(b)
}

type server struct {
	dir     string
	broker  *broker.Broker
	version string
	host    string // the only accepted Host header
	token   string
	started time.Time
	stop    func()

	sources []string // the files this daemon was started from
	loaded  string   // their fingerprint at the time

	// mu makes "no active leases, so close" and "not closing, so grant" single
	// steps, so no lease is granted once a shutdown has been accepted.
	mu          sync.Mutex
	closing     bool
	lastRequest time.Time
}

func (s *server) close(force bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !force && len(s.broker.List().Leases) > 0 {
		return false
	}
	s.closing = true
	return true
}

// outdated reports whether the config or the executable has changed since.
func (s *server) outdated() bool { return fingerprint(s.sources...) != s.loaded }

// stopWhenIdle stops an unused daemon after the idle time (0 = never), and an
// outdated one as soon as no lease is active: the next call starts a fresh one.
func (s *server) stopWhenIdle(ctx context.Context, idle time.Duration) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		reason := ""
		if s.outdated() {
			reason = "config or executable changed"
		}
		s.mu.Lock()
		if reason == "" && idle > 0 && time.Since(s.lastRequest) >= idle {
			reason = "idle"
		}
		leaving := reason != "" && !s.closing && len(s.broker.List().Leases) == 0
		s.closing = s.closing || leaving
		s.mu.Unlock()
		if leaving {
			slog.Info("shutting down", "reason", reason)
			s.stop()
			return
		}
	}
}

// errClosing is sent with status 503: nothing was done, ask the next daemon.
var errClosing = &protocol.Error{Code: protocol.CodeInternal, Message: "daemon is shutting down"}

type handler func(*http.Request) (status int, body any)

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	status, body := s.handle(w.Header(), r)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("could not write a response", "error", err)
	}
	if res, ok := body.(protocol.ShutdownResponse); ok && res.Stopped {
		slog.Info("shutting down", "reason", "requested")
		s.stop() // Shutdown waits for this handler, so the response still arrives
	}
}

func fail(status int, code, message string) (int, any) {
	return status, protocol.ErrorBody{Error: &protocol.Error{Code: code, Message: message}}
}

func (s *server) handle(header http.Header, r *http.Request) (int, any) {
	// A browser page must not reach the daemon, not even through DNS rebinding.
	if _, ok := r.Header["Origin"]; ok || r.Host != s.host {
		return fail(http.StatusForbidden, protocol.CodeForbidden, "request has an Origin or an unexpected Host")
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
		return fail(http.StatusUnauthorized, protocol.CodeUnauthorized, "missing or wrong token")
	}
	s.mu.Lock()
	s.lastRequest = time.Now()
	s.mu.Unlock()

	methods := s.route(r.URL.EscapedPath())
	if methods == nil {
		return fail(http.StatusNotFound, protocol.CodeInvalidArgument, "no such endpoint")
	}
	h, ok := methods[r.Method]
	if !ok {
		for m := range methods {
			header.Add("Allow", m)
		}
		return fail(http.StatusMethodNotAllowed, protocol.CodeInvalidArgument, "method not allowed")
	}
	return h(r)
}

// route returns the handlers of a path by method, or nil for an unknown path.
// http.ServeMux is not used because it answers some requests in plain text.
func (s *server) route(p string) map[string]handler {
	switch p {
	case "/v1/health":
		return map[string]handler{http.MethodGet: s.health}
	case "/v1/status":
		return map[string]handler{http.MethodGet: s.status}
	case "/v1/budget":
		return map[string]handler{http.MethodGet: s.budget}
	case "/v1/runs":
		return map[string]handler{http.MethodPost: s.recordRun}
	case "/v1/leases":
		return map[string]handler{http.MethodGet: s.list, http.MethodPost: s.acquire}
	case "/v1/shutdown":
		return map[string]handler{http.MethodPost: s.shutdown}
	}
	id, ok := strings.CutPrefix(p, "/v1/leases/")
	if !ok || p != path.Clean(p) {
		return nil
	}
	if id, ok := strings.CutSuffix(id, "/renew"); ok && !strings.Contains(id, "/") {
		return map[string]handler{http.MethodPost: func(r *http.Request) (int, any) { return s.renew(r, unescape(id)) }}
	}
	if strings.Contains(id, "/") {
		return nil
	}
	return map[string]handler{http.MethodDelete: func(*http.Request) (int, any) {
		return http.StatusOK, s.broker.Release(unescape(id))
	}}
}

func unescape(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

// decodeBody reads exactly one JSON object with known fields. An empty body
// leaves v unchanged if optional.
func decodeBody(r *http.Request, v any, optional bool) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == io.EOF && optional {
		return nil
	}
	if err == nil {
		if _, err = d.Token(); err == io.EOF {
			return nil
		} else if err == nil {
			err = errors.New("unexpected data after the JSON object")
		}
	}
	return &protocol.Error{Code: protocol.CodeInvalidArgument, Message: fmt.Sprintf("request body: %v", err)}
}

// result turns a broker or decoding outcome into a response.
func result(body any, err error) (int, any) {
	if err == nil {
		return http.StatusOK, body
	}
	var e *protocol.Error
	if !errors.As(err, &e) {
		slog.Error("request failed", "error", err)
		return fail(http.StatusInternalServerError, protocol.CodeInternal, "internal error")
	}
	status, ok := map[string]int{
		protocol.CodeInvalidArgument:        http.StatusBadRequest,
		protocol.CodeLeaseNotFound:          http.StatusNotFound,
		protocol.CodeIdempotencyKeyConflict: http.StatusConflict,
		protocol.CodeProfileExceedsCapacity: http.StatusUnprocessableEntity,
	}[e.Code]
	if !ok {
		status = http.StatusInternalServerError
	}
	return status, protocol.ErrorBody{Error: e}
}

func (s *server) uptime() int { return int(time.Since(s.started).Seconds()) }

func (s *server) health(*http.Request) (int, any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing { // so that clients wait for the next daemon
		return http.StatusServiceUnavailable, protocol.ErrorBody{Error: errClosing}
	}
	return http.StatusOK, protocol.Health{
		Service: protocol.ServiceName, Version: s.version, APIVersion: apiVersion,
		PID: os.Getpid(), UptimeSeconds: s.uptime(), RestartPending: s.outdated(),
	}
}

func (s *server) status(*http.Request) (int, any) {
	st := s.broker.Status()
	st.Version, st.UptimeSeconds = s.version, s.uptime()
	return http.StatusOK, st
}

func (s *server) budget(r *http.Request) (int, any) {
	return result(s.broker.Budget(r.URL.Query().Get("task_type")))
}

func (s *server) list(*http.Request) (int, any) { return http.StatusOK, s.broker.List() }

func (s *server) acquire(r *http.Request) (int, any) {
	var q protocol.AcquireRequest
	if err := decodeBody(r, &q, false); err != nil {
		return result(nil, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return http.StatusServiceUnavailable, protocol.ErrorBody{Error: errClosing}
	}
	return result(s.broker.Acquire(q))
}

func (s *server) renew(r *http.Request, id string) (int, any) {
	var q protocol.RenewRequest
	if err := decodeBody(r, &q, true); err != nil {
		return result(nil, err)
	}
	return result(s.broker.Renew(id, q.TTLSeconds))
}

func (s *server) shutdown(r *http.Request) (int, any) {
	var q protocol.ShutdownRequest
	if err := decodeBody(r, &q, true); err != nil {
		return result(nil, err)
	}
	if !s.close(q.Force) {
		return fail(http.StatusConflict, protocol.CodeActiveLeases, "there are active leases; use force to stop anyway")
	}
	return http.StatusOK, protocol.ShutdownResponse{Stopped: true}
}
