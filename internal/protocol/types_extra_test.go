package protocol

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// specJSON returns the nth JSON block of a section of IMPLEMENTATION.md.
func specJSON(t *testing.T, heading string, n int) []byte {
	t.Helper()
	b, err := os.ReadFile("../../IMPLEMENTATION.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n### "+heading)
	rest, _, _ = strings.Cut(rest, "\n### ")
	blocks := strings.Split(rest, "```json\n")
	if !ok || len(blocks) <= n+1 {
		t.Fatalf("no JSON block %d under %q", n, heading)
	}
	block, _, _ := strings.Cut(blocks[n+1], "```")
	return []byte(block)
}

// The types are used on both ends, so a renamed field would go unnoticed
// everywhere else. The spec's own examples must survive a round trip.
func TestTypesMatchSpecExamples(t *testing.T) {
	for _, c := range []struct {
		heading string
		block   int
		v       any
	}{
		{"7.1 ", 0, new(Budget)},
		{"7.2 ", 0, new(AcquireRequest)},
		{"7.2 ", 1, new(AcquireResponse)},
		{"7.4 ", 0, new(ErrorBody)},
	} {
		raw := specJSON(t, c.heading, c.block)
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(c.v); err != nil {
			t.Errorf("%s %T: %v", c.heading, c.v, err)
			continue
		}
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		var got, want map[string]any
		json.Unmarshal(b, &got)
		json.Unmarshal(raw, &want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%T\n got %v\nwant %v", c.v, got, want)
		}
	}
}

// Sections 7 and 7.3 list these fields in prose. All are always present.
func TestFieldNamesMatchSpec(t *testing.T) {
	for _, c := range []struct {
		v    any
		want string
	}{
		{Health{}, "service version api_version pid uptime_seconds restart_pending"},
		{RenewResponse{}, "lease_id granted_count ttl_seconds expires_at"},
		{ReleaseResponse{}, "lease_id released"},
		{LeaseList{}, "leases"},
		{LeaseInfo{}, "lease_id owner task_type granted_count age_seconds remaining_ttl_seconds"},
		{Status{}, "version uptime_seconds logical_cores cpu_current_pct cpu_ema_pct total_ram_mb avail_ram_current_mb " +
			"avail_ram_ema_mb effective_reserve_ram_mb disk_free_mb sample_age_ms cpu_brake_active active_leases_count"},
		{ShutdownRequest{}, "force"},
		{RenewRequest{TTLSeconds: new(1)}, "ttl_seconds"},
	} {
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		json.Unmarshal(b, &m)
		got, want := slices.Sorted(maps.Keys(m)), strings.Fields(c.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%T\n got %v\nwant %v", c.v, got, want)
		}
	}
}
