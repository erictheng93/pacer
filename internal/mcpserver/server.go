// Package mcpserver exposes pacer over the Model Context Protocol. It is the
// only package that may import the MCP SDK.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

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
	return newServer(api, cfg, version).Run(ctx, &mcp.StdioTransport{})
}

type budgetInput struct {
	TaskType string `json:"task_type"`
}

type renewInput struct {
	LeaseID    string `json:"lease_id"`
	TTLSeconds *int   `json:"ttl_seconds,omitempty"`
}

type releaseInput struct {
	LeaseID string `json:"lease_id"`
}

// newServer registers the tools. The SDK validates arguments against the input
// schemas and derives the output schemas from the protocol types.
func newServer(api API, cfg config.Config, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "pacer", Version: version}, nil)

	taskType := taskTypeSchema(cfg)
	ttl := func(desc string) *jsonschema.Schema {
		return &jsonschema.Schema{Type: "integer", Description: desc,
			Minimum: jsonschema.Ptr(10.0), Maximum: jsonschema.Ptr(float64(cfg.MaxLeaseTTLSeconds))}
	}
	text := func(desc string) *jsonschema.Schema {
		return &jsonschema.Schema{Type: "string", Description: desc,
			MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(128)}
	}
	leaseID := &jsonschema.Schema{Type: "string", Description: "lease_id returned by acquire_lease",
		MinLength: jsonschema.Ptr(1)}

	addTool(s, "get_concurrency_budget",
		"Check how many slots of a task type could start now. Use it to size a batch before parallel work. "+
			"It reserves nothing: acquire a lease (acquire_lease or `pacer run`) before you start anything.",
		object(map[string]*jsonschema.Schema{"task_type": taskType}, "task_type"),
		func(ctx context.Context, in budgetInput) (protocol.Budget, error) {
			return api.Budget(ctx, in.TaskType)
		})

	addTool(s, "acquire_lease",
		"Acquire slots before you start sub-agents, parallel builds or heavy tests. "+
			"For anything runnable in a shell, prefer `pacer run --task <type> --count <n> -- <command>` instead. "+
			"Never start more than granted_count. "+
			"If granted_count is 0, wait retry_after_ms and try again; do not start work without a lease. "+
			"If you cannot renew (for example while sub-agents run), set ttl_seconds long enough to cover the whole job. "+
			"Call release_lease when the work is done or has failed.",
		object(map[string]*jsonschema.Schema{
			"task_type": taskType,
			"requested_count": {Type: "integer", Description: "slots wanted",
				Minimum: jsonschema.Ptr(1.0), Maximum: jsonschema.Ptr(256.0)},
			"owner":       text("who holds the lease, such as your agent name"),
			"ttl_seconds": ttl("seconds until the lease expires unless renewed; omit for the configured default"),
			"allow_partial": {Type: "boolean",
				Description: "accept fewer slots than requested (default true); false means all or none"},
			"idempotency_key": text("unique key for this request; retrying with it returns the same lease"),
		}, "task_type", "requested_count", "owner"),
		api.Acquire)

	addTool(s, "renew_lease",
		"Extend a lease before it expires while its work is still running. "+
			"If it fails with lease_not_found, acquire a new lease.",
		object(map[string]*jsonschema.Schema{
			"lease_id":    leaseID,
			"ttl_seconds": ttl("new time to live from now; omit to keep the lease's current one"),
		}, "lease_id"),
		func(ctx context.Context, in renewInput) (protocol.RenewResponse, error) {
			return api.Renew(ctx, in.LeaseID, in.TTLSeconds)
		})

	addTool(s, "release_lease",
		"Release a lease as soon as its work is done or has failed. Safe to repeat.",
		object(map[string]*jsonschema.Schema{"lease_id": leaseID}, "lease_id"),
		func(ctx context.Context, in releaseInput) (protocol.ReleaseResponse, error) {
			return api.Release(ctx, in.LeaseID)
		})

	return s
}

func object(props map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: props, Required: required,
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}} // encodes as false
}

func taskTypeSchema(cfg config.Config) *jsonschema.Schema {
	s := &jsonschema.Schema{Type: "string"}
	lines := []string{"kind of work:"}
	for _, name := range cfg.ProfileNames() {
		s.Enum = append(s.Enum, name)
		lines = append(lines, name+": "+cfg.Profiles[name].Description)
	}
	s.Description = strings.Join(lines, "\n")
	return s
}

// addTool turns every API failure into a tool error carrying the same JSON body
// as the HTTP API, so the model can read the code and react.
func addTool[In, Out any](s *mcp.Server, name, desc string, schema *jsonschema.Schema,
	call func(context.Context, In) (Out, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc, InputSchema: schema},
		func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
			out, err := call(ctx, in)
			if err == nil {
				return nil, out, nil // the SDK adds the structured and text content
			}
			var pe *protocol.Error
			if !errors.As(err, &pe) {
				pe = &protocol.Error{Code: protocol.CodeInternal, Message: err.Error()}
			}
			body, err := json.Marshal(protocol.ErrorBody{Error: pe})
			if err != nil {
				return nil, out, err
			}
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, out, nil
		})
}
