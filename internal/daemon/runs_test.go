package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
)

func TestRunLogAcceptsOnlyStructuredEvents(t *testing.T) {
	t.Parallel()
	r := serve(t, "")
	c := NewClient(r.dir, "test")
	e := protocol.RunEvent{Time: time.Now().UTC(), RunID: strings.Repeat("a", 32), Event: "started", TaskType: "cpu_heavy", Tool: "go test", GrantedCount: 1}
	body, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		"{}", strings.Replace(string(body), "go test", "go test ./...", 1),
		strings.Replace(string(body), "started", "finished", 1),
		strings.Replace(string(body), "cpu_heavy", "unknown", 1),
		strings.Replace(string(body), "{", `{"argv":[] ,`, 1),
	} {
		if code, _ := r.do(t, "POST", "/v1/runs", invalid); code != 400 {
			t.Fatalf("invalid event: %s returned %d", invalid, code)
		}
	}
	if err := c.RecordRun(e); err != nil {
		t.Fatal(err)
	}
	e.Event = "finished"
	e.Usage = &protocol.RunUsage{CPUSeconds: 0.02}
	if err := c.RecordRun(e); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(r.dir, RunsFile))
	if err != nil || strings.Count(string(data), "\n") != 2 || !strings.Contains(string(data), `"peak_rss_mb":null`) {
		t.Fatal(string(data), err)
	}
}
