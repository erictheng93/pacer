package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
)

const (
	healthTimeout  = 500 * time.Millisecond
	requestTimeout = 10 * time.Second
	startTimeout   = 5 * time.Second
	stopTimeout    = 10 * time.Second
	pollInterval   = 50 * time.Millisecond
	respawnEvery   = 500 * time.Millisecond
	lostRetries    = 2
)

// httpClient never uses a proxy: the token must not leave the machine. Without
// keep-alives, a request cannot fail just because an idle connection went stale.
var httpClient = &http.Client{
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// UnavailableError means no usable daemon could be reached or started, or its
// version is incompatible. The CLI exits with code 4.
type UnavailableError struct {
	Message string
	Err     error // may be nil
}

func (e *UnavailableError) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

func (e *UnavailableError) Unwrap() error { return e.Err }

// ConfigError means config.json is invalid. The CLI exits with code 2.
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

// Client talks to the daemon in one state directory. Each call connects on
// demand and starts the daemon if needed, so a Client outlives daemon restarts.
// Failures are *protocol.Error, *UnavailableError or *ConfigError.
// It is safe for concurrent use.
type Client struct {
	dir     string
	version string
	api     int // protocol.APIVersion, except in tests
}

// NewClient performs no I/O.
func NewClient(dir, version string) *Client {
	return &Client{dir: dir, version: version, api: protocol.APIVersion}
}

func (c *Client) Budget(ctx context.Context, taskType string) (protocol.Budget, error) {
	return call[protocol.Budget](ctx, c, http.MethodGet, "/v1/budget?task_type="+url.QueryEscape(taskType), nil)
}

func (c *Client) Acquire(ctx context.Context, r protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	// With a key, repeating a request whose response was lost returns the same
	// lease instead of taking a second one.
	if r.IdempotencyKey == "" {
		r.IdempotencyKey = randomHex(16)
	}
	return call[protocol.AcquireResponse](ctx, c, http.MethodPost, "/v1/leases", r)
}

func (c *Client) Renew(ctx context.Context, id string, ttl *int) (protocol.RenewResponse, error) {
	return call[protocol.RenewResponse](ctx, c, http.MethodPost, "/v1/leases/"+url.PathEscape(id)+"/renew",
		protocol.RenewRequest{TTLSeconds: ttl})
}

func (c *Client) Release(ctx context.Context, id string) (protocol.ReleaseResponse, error) {
	return call[protocol.ReleaseResponse](ctx, c, http.MethodDelete, "/v1/leases/"+url.PathEscape(id), nil)
}

func (c *Client) List(ctx context.Context) (protocol.LeaseList, error) {
	return call[protocol.LeaseList](ctx, c, http.MethodGet, "/v1/leases", nil)
}

func (c *Client) Status(ctx context.Context) (protocol.Status, error) {
	return call[protocol.Status](ctx, c, http.MethodGet, "/v1/status", nil)
}

// Health starts the daemon if needed, like the other calls.
func (c *Client) Health(ctx context.Context) (protocol.Health, error) {
	return call[protocol.Health](ctx, c, http.MethodGet, "/v1/health", nil)
}

// Stop never starts a daemon. Stopped is false if none was running. It returns
// once the daemon has released its lock. Refusal because of active leases is a
// *protocol.Error with CodeActiveLeases.
func (c *Client) Stop(ctx context.Context, force bool) (protocol.ShutdownResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	var res protocol.ShutdownResponse
	// The lock, not daemon.json, says whether a daemon is running. One that is
	// still warming up has no address yet, so keep looking.
	for locked(c.dir) {
		res.Stopped = true
		if st, _, ok := c.probe(ctx); ok {
			status, data, err := c.shutdown(ctx, st, force)
			if err == nil && status == http.StatusConflict {
				return protocol.ShutdownResponse{}, responseError(status, data)
			}
			if err == nil && status == http.StatusOK {
				return res, c.waitGone(ctx, st)
			}
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return protocol.ShutdownResponse{}, &UnavailableError{"the daemon holds its lock but did not stop", err}
		}
	}
	return res, nil
}

func (c *Client) shutdown(ctx context.Context, st state, force bool) (int, []byte, error) {
	body, err := json.Marshal(protocol.ShutdownRequest{Force: force})
	if err != nil {
		return 0, nil, err
	}
	return send(ctx, st, http.MethodPost, "/v1/shutdown", body, requestTimeout)
}

// waitGone waits until the daemon described by st has released the lock, or a
// successor has already replaced it.
func (c *Client) waitGone(ctx context.Context, st state) error {
	for locked(c.dir) {
		if now, err := readState(c.dir); err == nil && now.Token != st.Token {
			return nil
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return &UnavailableError{"the daemon did not release its lock", err}
		}
	}
	return nil
}

// call sends one request and repeats it if the daemon changed or went away.
// Every request made this way is safe to repeat: reads and renewals by nature,
// release because it is idempotent, acquire because it carries a key.
func call[T any](ctx context.Context, c *Client, method, path string, in any) (T, error) {
	var out, zero T
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return zero, err
		}
	}
	lost, reread := 0, false
	for {
		st, err := c.connect(ctx)
		if err != nil {
			return zero, err
		}
		status, data, err := send(ctx, st, method, path, body, requestTimeout)
		switch {
		case err != nil || status == http.StatusServiceUnavailable:
			if lost++; lost <= lostRetries && ctx.Err() == nil {
				continue
			}
			if err == nil {
				err = responseError(status, data)
			}
			return zero, &UnavailableError{"lost contact with the daemon", err}
		case status == http.StatusUnauthorized && !reread:
			reread = true // the daemon restarted; connect reads daemon.json again
		case status != http.StatusOK:
			return zero, responseError(status, data)
		default:
			if err := json.Unmarshal(data, &out); err != nil {
				return zero, &UnavailableError{"unreadable response from the daemon", err}
			}
			return out, nil
		}
	}
}

func responseError(status int, data []byte) error {
	var b protocol.ErrorBody
	if json.Unmarshal(data, &b) != nil || b.Error == nil {
		return &UnavailableError{Message: fmt.Sprintf("unexpected HTTP %d from the daemon", status)}
	}
	return b.Error
}

func send(ctx context.Context, st state, method, path string, body []byte, timeout time.Duration) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, st.url(path), bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+st.Token)
	res, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	return res.StatusCode, data, err
}

// probe reports the daemon named by daemon.json, if a pacer daemon answers
// there. Another program may have taken over a dead daemon's port, so nothing is
// sent, least of all the token, unless a live daemon holds the lock. Only this
// user can reach the lock file, and its holder removes a stale daemon.json.
func (c *Client) probe(ctx context.Context) (state, protocol.Health, bool) {
	var h protocol.Health
	if !locked(c.dir) {
		return state{}, h, false
	}
	st, err := readState(c.dir)
	if err != nil {
		return st, h, false
	}
	status, data, err := send(ctx, st, http.MethodGet, "/v1/health", nil, healthTimeout)
	ok := err == nil && status == http.StatusOK && json.Unmarshal(data, &h) == nil && h.Service == protocol.ServiceName
	return st, h, ok
}

// connect returns the address of a running daemon of our API version, starting
// or replacing one if necessary.
func (c *Client) connect(ctx context.Context) (state, error) {
	st, h, ok := c.probe(ctx)
	var err error
	if !ok {
		if st, h, err = c.start(ctx); err != nil {
			return st, err
		}
	}
	if h.APIVersion < c.api {
		// The daemon refuses atomically if it has leases. Any other failure
		// means someone else is already replacing it.
		status, _, err := c.shutdown(ctx, st, false)
		if err == nil && status == http.StatusConflict {
			return st, c.mismatch(h, "is older and still has active leases; retry when they end, or run \"pacer stop --force\"")
		}
		if err == nil && status == http.StatusOK {
			if err := c.waitGone(ctx, st); err != nil {
				return st, err
			}
		}
		if st, h, err = c.start(ctx); err != nil {
			return st, err
		}
	}
	switch {
	case h.APIVersion > c.api:
		return st, c.mismatch(h, "is newer than this pacer, which is older; upgrade it")
	case h.APIVersion < c.api:
		return st, c.mismatch(h, "is older and a newer one could not be started")
	}
	return st, nil
}

func (c *Client) mismatch(h protocol.Health, what string) error {
	return &UnavailableError{Message: fmt.Sprintf("the running daemon (version %s, API %d; this is version %s, API %d) %s",
		h.Version, h.APIVersion, c.version, c.api, what)}
}

// start spawns a daemon and waits for one, ours or another's, to answer.
func (c *Client) start(ctx context.Context) (state, protocol.Health, error) {
	var none protocol.Health
	// Checked here because the daemon could only report it to its log.
	if _, err := config.Load(filepath.Join(c.dir, "config.json")); err != nil {
		return state{}, none, &ConfigError{err}
	}
	deadline := time.Now().Add(startTimeout)
	var spawned time.Time
	for {
		// A held lock means a daemon is starting or stopping. Spawning again
		// later covers one that gave up because it met that lock.
		if time.Since(spawned) >= respawnEvery && !locked(c.dir) {
			if err := c.spawn(); err != nil {
				return state{}, none, &UnavailableError{"cannot start the daemon; if a sandbox forbids background processes, run any pacer command outside it first", err}
			}
			spawned = time.Now()
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return state{}, none, &UnavailableError{"gave up waiting for the daemon", err}
		}
		if st, h, ok := c.probe(ctx); ok {
			return st, h, nil
		}
		if time.Now().After(deadline) {
			return state{}, none, &UnavailableError{Message: fmt.Sprintf(
				"the daemon did not answer within %v; see %s; if a sandbox forbids background processes or localhost, run any pacer command outside it first",
				startTimeout, filepath.Join(c.dir, logFile))}
		}
	}
}

// spawn starts "pacer daemon" in the background. It does not wait for it.
func (c *Client) spawn() error {
	dir, err := filepath.Abs(c.dir)
	if err != nil {
		return err
	}
	if err := makeStateDir(dir); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Append only: the daemon that wins the lock truncates it.
	log, err := os.OpenFile(filepath.Join(dir, logFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	return startDetached(func() *exec.Cmd {
		cmd := exec.Command(exe, "daemon")
		cmd.Dir = dir // not the caller's project directory
		cmd.Env = append(os.Environ(), "PACER_HOME="+dir)
		cmd.Stdout, cmd.Stderr = log, log
		return cmd
	})
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
