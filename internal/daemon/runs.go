package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
)

// RecordRun is best effort. A sandbox may be allowed to reach the daemon
// without being able to write its state directory. Never retry an append or
// start a new daemon for logging.
func (c *Client) RecordRun(e protocol.RunEvent) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, _, ok := c.probe(ctx)
	if !ok {
		return errors.New("daemon unavailable")
	}
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	status, data, err := send(ctx, st, http.MethodPost, "/v1/runs", body, requestTimeout)
	if err == nil && status != http.StatusOK {
		return responseError(status, data)
	}
	return err
}

var (
	runIDPattern = regexp.MustCompile("^[a-f0-9]{32}$")
	toolPattern  = regexp.MustCompile("^[a-z][a-z0-9-]{0,23}( [a-z-]{1,16})?$")
)

func (s *server) recordRun(r *http.Request) (int, any) {
	var e protocol.RunEvent
	if err := decodeBody(r, &e, false); err != nil {
		return result(nil, err)
	}
	u := e.Usage
	valid := e.Event == "started" && u == nil ||
		e.Event == "finished" && u != nil && u.CPUSeconds >= 0 && u.Samples >= 0 &&
			(u.PeakRSSMB == nil && u.Samples == 0 || u.PeakRSSMB != nil && *u.PeakRSSMB > 0 && u.Samples > 0)
	if !valid || e.Time.IsZero() || e.GrantedCount < 1 || !runIDPattern.MatchString(e.RunID) || !toolPattern.MatchString(e.Tool) {
		return fail(http.StatusBadRequest, protocol.CodeInvalidArgument, "invalid run event")
	}
	if err := s.broker.CheckTaskType(e.TaskType); err != nil {
		return result(nil, err)
	}
	return result(struct{}{}, AppendLine(filepath.Join(s.dir, RunsFile), e))
}
