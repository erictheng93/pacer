package cli

import (
	"crypto/rand"
	"encoding/hex"
	"os/exec"
	"time"

	"github.com/erictheng93/pacer/internal/measure"
	"github.com/erictheng93/pacer/internal/protocol"
)

type runLog struct {
	client client
	task   string
	done   chan error
}

// Start only after cmd.Start succeeds. Serialize the two appends in the
// background so a slow log never delays signal forwarding or lease release.
func (l *runLog) observe(cmd *exec.Cmd, tool string, slots int) func() {
	var id [16]byte
	rand.Read(id[:])
	start := protocol.RunEvent{Time: time.Now().UTC(), Event: "started", RunID: hex.EncodeToString(id[:]), TaskType: l.task, Tool: tool, GrantedCount: slots}
	finish := measure.Watch(cmd.Process.Pid)
	end := make(chan protocol.RunEvent, 1)
	l.done = make(chan error, 1)
	go func() {
		if err := l.client.RecordRun(start); err != nil {
			l.done <- err
			return
		}
		l.done <- l.client.RecordRun(<-end)
	}()
	return func() {
		e := start
		e.Time, e.Event = time.Now().UTC(), "finished"
		usage := finish(cmd.ProcessState)
		e.Usage = &usage
		end <- e
	}
}

func (l *runLog) flush(a *app) {
	if l.done != nil {
		if err := <-l.done; err != nil {
			a.warn("could not record run: %v", err)
		}
	}
}
