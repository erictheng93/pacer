package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/erictheng93/pacer/internal/broker"
	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

// brokerAPI puts a real broker behind API, standing in for the daemon client.
type brokerAPI struct{ b *broker.Broker }

func (a brokerAPI) Budget(_ context.Context, t string) (protocol.Budget, error) {
	return a.b.Budget(t)
}
func (a brokerAPI) Acquire(_ context.Context, r protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	return a.b.Acquire(r)
}
func (a brokerAPI) Renew(_ context.Context, id string, ttl *int) (protocol.RenewResponse, error) {
	return a.b.Renew(id, ttl)
}
func (a brokerAPI) Release(_ context.Context, id string) (protocol.ReleaseResponse, error) {
	return a.b.Release(id), nil
}

// failingAPI fails every call, as a client with no daemon would.
type failingAPI struct{ err error }

func (a failingAPI) Budget(context.Context, string) (protocol.Budget, error) {
	return protocol.Budget{}, a.err
}
func (a failingAPI) Acquire(context.Context, protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	return protocol.AcquireResponse{}, a.err
}
func (a failingAPI) Renew(context.Context, string, *int) (protocol.RenewResponse, error) {
	return protocol.RenewResponse{}, a.err
}
func (a failingAPI) Release(context.Context, string) (protocol.ReleaseResponse, error) {
	return protocol.ReleaseResponse{}, a.err
}

func newBrokerAPI(t *testing.T, cfg config.Config) brokerAPI {
	t.Helper()
	b := broker.New(cfg, provider.NewFake(provider.Snapshot{
		LogicalCores: 10, CPUPercent: 10, TotalRAMMB: 16384, AvailRAMMB: 12000, DiskFreeMB: 100000,
	}), time.Now)
	if err := b.WarmUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	return brokerAPI{b}
}

func connect(t *testing.T, api API, cfg config.Config) *mcp.ClientSession {
	t.Helper()
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	ss, err := newServer(api, cfg, "1.2.3").Connect(t.Context(), serverEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), clientEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error: %v", tool, err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("%s: got %d content blocks", tool, len(res.Content))
	}
	return res, res.Content[0].(*mcp.TextContent).Text
}

// ok calls a tool that must succeed, checks that the text and structured output
// agree, and decodes it into out.
func ok(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, out any) map[string]any {
	t.Helper()
	res, text := call(t, cs, tool, args)
	if res.IsError {
		t.Fatalf("%s: tool error: %s", tool, text)
	}
	var fromText map[string]any
	if err := json.Unmarshal([]byte(text), &fromText); err != nil {
		t.Fatalf("%s: text is not JSON: %v", tool, err)
	}
	structured, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := json.Marshal(fromText); string(structured) != string(want) {
		t.Fatalf("%s: structured %s != text %s", tool, structured, want)
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		t.Fatal(err)
	}
	return fromText
}

func wantError(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, code string) string {
	t.Helper()
	res, text := call(t, cs, tool, args)
	if !res.IsError {
		t.Fatalf("%s: want isError, got %s", tool, text)
	}
	var body protocol.ErrorBody
	if err := json.Unmarshal([]byte(text), &body); err != nil || body.Error == nil {
		t.Fatalf("%s: not a protocol error body: %q", tool, text)
	}
	if body.Error.Code != code {
		t.Fatalf("%s: code %q, want %q", tool, body.Error.Code, code)
	}
	return body.Error.Message
}

// schema is the part of a JSON schema the tests look at.
type schema struct {
	Type                 any               `json:"type"`
	Description          string            `json:"description"`
	Properties           map[string]schema `json:"properties"`
	Required             []string          `json:"required"`
	Enum                 []string          `json:"enum"`
	Minimum              *int              `json:"minimum"`
	Maximum              *int              `json:"maximum"`
	MinLength            *int              `json:"minLength"`
	MaxLength            *int              `json:"maxLength"`
	AdditionalProperties any               `json:"additionalProperties"`
}

func decodeSchema(t *testing.T, v any) (s schema) {
	t.Helper()
	b, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func bounds(min, max *int) string {
	f := func(p *int) any {
		if p == nil {
			return "-"
		}
		return *p
	}
	return fmt.Sprint(f(min), "..", f(max))
}

func TestToolsAndSchemas(t *testing.T) {
	cfg := config.Default()
	cfg.MaxLeaseTTLSeconds = 900
	cfg.Profiles["gpu_job"] = config.Profile{CPUCores: 2, RAMMB: 100, Description: "custom GPU work"}
	cs := connect(t, failingAPI{}, cfg)

	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]schema{}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		in[tool.Name] = decodeSchema(t, tool.InputSchema)
		if tool.Description == "" || tool.OutputSchema == nil {
			t.Errorf("%s: missing description or output schema", tool.Name)
		}
		if got := in[tool.Name].AdditionalProperties; got != false {
			t.Errorf("%s: additionalProperties = %v, want false", tool.Name, got)
		}
	}
	slices.Sort(names)
	if want := []string{"acquire_lease", "get_concurrency_budget", "release_lease", "renew_lease"}; !slices.Equal(names, want) {
		t.Fatalf("tools = %v", names)
	}

	required := map[string][]string{
		"get_concurrency_budget": {"task_type"},
		"acquire_lease":          {"owner", "requested_count", "task_type"},
		"renew_lease":            {"lease_id"},
		"release_lease":          {"lease_id"},
	}
	for name, want := range required {
		got := slices.Sorted(slices.Values(in[name].Required))
		if !slices.Equal(got, want) {
			t.Errorf("%s: required = %v, want %v", name, got, want)
		}
	}

	for _, name := range []string{"get_concurrency_budget", "acquire_lease"} {
		tt := in[name].Properties["task_type"]
		if !slices.Equal(tt.Enum, cfg.ProfileNames()) {
			t.Errorf("%s: enum = %v", name, tt.Enum)
		}
		for n, p := range cfg.Profiles {
			if !strings.Contains(tt.Description, n+": "+p.Description) {
				t.Errorf("%s: description lacks %s: %q", name, n, tt.Description)
			}
		}
	}

	a := in["acquire_lease"].Properties
	if got := bounds(a["requested_count"].Minimum, a["requested_count"].Maximum); got != "1..256" {
		t.Errorf("requested_count %s", got)
	}
	for _, p := range []schema{a["ttl_seconds"], in["renew_lease"].Properties["ttl_seconds"]} {
		if got := bounds(p.Minimum, p.Maximum); got != "10..900" {
			t.Errorf("ttl_seconds %s", got)
		}
	}
	for _, f := range []string{"owner", "idempotency_key"} {
		if got := bounds(a[f].MinLength, a[f].MaxLength); got != "1..128" {
			t.Errorf("%s length %s", f, got)
		}
	}
}

func TestLeaseFlow(t *testing.T) {
	cfg := config.Default()
	cs := connect(t, newBrokerAPI(t, cfg), cfg)

	var budget protocol.Budget
	ok(t, cs, "get_concurrency_budget", map[string]any{"task_type": "cpu_heavy"}, &budget)
	if budget.MaxSafeConcurrency < 2 || budget.Throttle {
		t.Fatalf("budget = %+v", budget)
	}

	var got protocol.AcquireResponse
	ok(t, cs, "acquire_lease", map[string]any{"task_type": "cpu_heavy", "requested_count": 2, "owner": "a", "ttl_seconds": 30}, &got)
	if got.LeaseID == nil || got.ExpiresAt == nil || got.GrantedCount != 2 || got.Partial || got.TTLSeconds != 30 {
		t.Fatalf("acquire = %+v", got)
	}

	var renewed protocol.RenewResponse
	ok(t, cs, "renew_lease", map[string]any{"lease_id": *got.LeaseID, "ttl_seconds": 120}, &renewed)
	if renewed.TTLSeconds != 120 || renewed.GrantedCount != 2 || !renewed.ExpiresAt.After(*got.ExpiresAt) {
		t.Fatalf("renew = %+v", renewed)
	}
	ok(t, cs, "renew_lease", map[string]any{"lease_id": *got.LeaseID}, &renewed)
	if renewed.TTLSeconds != 120 {
		t.Fatalf("renew without ttl = %+v", renewed)
	}

	var released protocol.ReleaseResponse
	ok(t, cs, "release_lease", map[string]any{"lease_id": *got.LeaseID}, &released)
	if !released.Released {
		t.Fatalf("release = %+v", released)
	}
	ok(t, cs, "release_lease", map[string]any{"lease_id": *got.LeaseID}, &released)
	if released.Released {
		t.Fatalf("second release = %+v", released)
	}
}

func TestPartialAndThrottled(t *testing.T) {
	cfg := config.Default()
	cs := connect(t, newBrokerAPI(t, cfg), cfg)
	args := map[string]any{"task_type": "agent_spawn", "requested_count": 10, "owner": "a"}

	var got protocol.AcquireResponse
	ok(t, cs, "acquire_lease", args, &got)
	if got.GrantedCount != 6 || !got.Partial {
		t.Fatalf("partial = %+v", got)
	}

	args["requested_count"] = 1
	raw := ok(t, cs, "acquire_lease", args, &got)
	if !got.Throttle || got.GrantedCount != 0 || got.RetryAfterMS != 5000 {
		t.Fatalf("throttled = %+v", got)
	}
	for _, f := range []string{"lease_id", "expires_at"} {
		if v, present := raw[f]; !present || v != nil {
			t.Errorf("%s = %v (present %v), want null", f, v, present)
		}
	}

	var budget protocol.Budget
	ok(t, cs, "get_concurrency_budget", map[string]any{"task_type": "agent_spawn"}, &budget)
	if !budget.Throttle {
		t.Fatalf("budget = %+v", budget)
	}
}

func TestAPIErrors(t *testing.T) {
	cfg := config.Default()
	api := newBrokerAPI(t, cfg)
	cs := connect(t, api, cfg)

	wantError(t, cs, "renew_lease", map[string]any{"lease_id": "nope"}, protocol.CodeLeaseNotFound)
	wantError(t, cs, "acquire_lease",
		map[string]any{"task_type": "mem_heavy", "requested_count": 5, "owner": "a", "allow_partial": false},
		protocol.CodeProfileExceedsCapacity)

	args := map[string]any{"task_type": "cpu_heavy", "requested_count": 1, "owner": "a", "idempotency_key": "k"}
	var got protocol.AcquireResponse
	ok(t, cs, "acquire_lease", args, &got)
	args["requested_count"] = 2
	wantError(t, cs, "acquire_lease", args, protocol.CodeIdempotencyKeyConflict)

	// A daemon whose config differs from ours rejects what our schema allows.
	strict := cfg
	strict.MaxLeaseTTLSeconds = 100
	cs = connect(t, newBrokerAPI(t, strict), cfg)
	wantError(t, cs, "renew_lease", map[string]any{"lease_id": "x", "ttl_seconds": 200}, protocol.CodeInvalidArgument)
}

func TestOtherErrors(t *testing.T) {
	calls := map[string]map[string]any{
		"get_concurrency_budget": {"task_type": "cpu_heavy"},
		"acquire_lease":          {"task_type": "cpu_heavy", "requested_count": 1, "owner": "a"},
		"renew_lease":            {"lease_id": "x"},
		"release_lease":          {"lease_id": "x"},
	}
	plain := connect(t, failingAPI{errors.New("daemon unreachable")}, config.Default())
	wrapped := connect(t, failingAPI{fmt.Errorf("post: %w", &protocol.Error{Code: protocol.CodeUnauthorized, Message: "bad token"})}, config.Default())
	for tool, args := range calls {
		if msg := wantError(t, plain, tool, args, protocol.CodeInternal); msg != "daemon unreachable" {
			t.Errorf("%s: message %q", tool, msg)
		}
		if msg := wantError(t, wrapped, tool, args, protocol.CodeUnauthorized); msg != "bad token" {
			t.Errorf("%s: message %q", tool, msg)
		}
	}
}

// Bad arguments are stopped by the schema, so the API must never see them.
func TestRejectedArguments(t *testing.T) {
	cs := connect(t, failingAPI{errors.New("API was called")}, config.Default())
	acquire := func(k string, v any) map[string]any {
		m := map[string]any{"task_type": "cpu_heavy", "requested_count": 1, "owner": "a"}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	for _, c := range []struct {
		tool string
		args map[string]any
		want string // the offending field must be named
	}{
		{"acquire_lease", acquire("extra", 1), "extra"},
		{"acquire_lease", acquire("task_type", nil), "task_type"},
		{"acquire_lease", acquire("requested_count", nil), "requested_count"},
		{"acquire_lease", acquire("owner", nil), "owner"},
		{"acquire_lease", acquire("task_type", "nope"), "task_type"},
		{"acquire_lease", acquire("requested_count", 0), "requested_count"},
		{"acquire_lease", acquire("requested_count", 257), "requested_count"},
		{"acquire_lease", acquire("ttl_seconds", 9), "ttl_seconds"},
		{"acquire_lease", acquire("ttl_seconds", 3601), "ttl_seconds"},
		{"acquire_lease", acquire("owner", strings.Repeat("x", 129)), "owner"},
		{"acquire_lease", acquire("idempotency_key", ""), "idempotency_key"},
		{"get_concurrency_budget", map[string]any{}, "task_type"},
		{"renew_lease", map[string]any{}, "lease_id"},
		{"release_lease", map[string]any{"lease_id": "x", "force": true}, "force"},
	} {
		res, text := call(t, cs, c.tool, c.args)
		if !res.IsError || !strings.Contains(text, c.want) || strings.Contains(text, "API was called") {
			t.Errorf("%s %v: isError %v, %q", c.tool, c.args, res.IsError, text)
		}
	}
}

func TestServeStdioWritesOnlyMCPToStdout(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut }()

	done := make(chan error, 1)
	go func() {
		done <- ServeStdio(t.Context(), failingAPI{errors.New("down")}, config.Default(), "1.2.3")
		outW.Close()
	}()
	io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`+"\n"+
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"+
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"release_lease","arguments":{"lease_id":"x"}}}`+"\n")

	lines := bufio.NewScanner(outR)
	for range 2 {
		if !lines.Scan() {
			t.Fatalf("no reply: %v", lines.Err())
		}
		var msg struct{ JSONRPC string }
		if err := json.Unmarshal(lines.Bytes(), &msg); err != nil || msg.JSONRPC != "2.0" {
			t.Fatalf("not JSON-RPC: %q", lines.Text())
		}
	}
	inW.Close() // the client disconnects
	for lines.Scan() {
		t.Errorf("extra output: %q", lines.Text())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("ServeStdio = %v, want nil on disconnect", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeStdio did not return")
	}
}
