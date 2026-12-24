// Package mcpserver exposes pacer over the Model Context Protocol. It is the
// only package that may import the MCP SDK.
package mcpserver

import (
	"context"
	"errors"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
)

// API is the part of daemon.Client the tools need.
type API interface {
	Budget(ctx context.Context, taskType string) (protocol.Budget, error)
	Acquire(ctx context.Context, r protocol.AcquireRequest) (protocol.AcquireResponse, error)
	Renew(ctx context.Context, id string, ttl *int) (protocol.RenewResponse, error)
	Release(ctx context.Context, id string) (protocol.ReleaseResponse, error)
}

// ServeStdio serves MCP on stdin and stdout until the client disconnects.
func ServeStdio(ctx context.Context, api API, cfg config.Config, version string) error {
	return errors.New("not implemented")
}
