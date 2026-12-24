package daemon

import (
	"context"
	"errors"

	"github.com/erictheng93/pacer/internal/protocol"
)

var errTODO = errors.New("not implemented")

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
}

// NewClient performs no I/O.
func NewClient(dir, version string) *Client { return &Client{dir: dir, version: version} }

func (c *Client) Budget(ctx context.Context, taskType string) (protocol.Budget, error) {
	return protocol.Budget{}, errTODO
}

func (c *Client) Acquire(ctx context.Context, r protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	return protocol.AcquireResponse{}, errTODO
}

func (c *Client) Renew(ctx context.Context, id string, ttl *int) (protocol.RenewResponse, error) {
	return protocol.RenewResponse{}, errTODO
}

func (c *Client) Release(ctx context.Context, id string) (protocol.ReleaseResponse, error) {
	return protocol.ReleaseResponse{}, errTODO
}

func (c *Client) List(ctx context.Context) (protocol.LeaseList, error) {
	return protocol.LeaseList{}, errTODO
}

func (c *Client) Status(ctx context.Context) (protocol.Status, error) {
	return protocol.Status{}, errTODO
}

// Health starts the daemon if needed, like the other calls.
func (c *Client) Health(ctx context.Context) (protocol.Health, error) {
	return protocol.Health{}, errTODO
}

// Stop never starts a daemon. Stopped is false if none was running. It returns
// once the daemon has released its lock. Refusal because of active leases is a
// *protocol.Error with CodeActiveLeases.
func (c *Client) Stop(ctx context.Context, force bool) (protocol.ShutdownResponse, error) {
	return protocol.ShutdownResponse{}, errTODO
}
