package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
)

const (
	stateFile = "daemon.json"
	lockName  = "daemon.lock"
	logFile   = "pacer.log"
)

// HistoryFile holds one protocol.Event per line.
const HistoryFile = "history.jsonl"

// HookFile holds one protocol.HookEvent per line, written by pacer hook.
const HookFile = "hook.jsonl"

// RunsFile holds observations from top-level pacer run commands.
const RunsFile = "runs.jsonl"

// state is the content of daemon.json: how to reach the daemon.
type state struct {
	PID        int    `json:"pid"`
	Port       int    `json:"port"`
	Token      string `json:"token"`
	Version    string `json:"version"`
	APIVersion int    `json:"api_version"`
}

func (s state) url(path string) string { return fmt.Sprintf("http://127.0.0.1:%d%s", s.Port, path) }

func readState(dir string) (state, error) {
	var s state
	b, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// writeState replaces daemon.json in one step, so readers never see half of it.
func writeState(dir string, s state) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, stateFile+".*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // fails harmlessly after the rename
	_, err = f.Write(b)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return retryBriefly(func() error { return os.Rename(f.Name(), filepath.Join(dir, stateFile)) })
}

func removeState(dir string) error {
	err := retryBriefly(func() error { return os.Remove(filepath.Join(dir, stateFile)) })
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// retryBriefly covers Windows, which refuses to replace or remove a file while
// a client is reading it.
func retryBriefly(f func() error) (err error) {
	for range 50 {
		if err = f(); err == nil || errors.Is(err, fs.ErrNotExist) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return err
}

// acquireLock returns a nil release if another process holds the lock. The
// operating system drops the lock when its holder dies, however it dies.
func acquireLock(dir string) (release func(), err error) {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := tryLock(f, true)
	if !ok {
		f.Close()
		return nil, err
	}
	return func() { unlock(f); f.Close() }, nil
}

// locked reports whether a daemon holds the lock. It creates nothing
// and only reads, as a sandbox may forbid more. Its
// own lock is shared, so clients never take each other for a daemon. A daemon
// starting at that instant gives up, and clients start another.
func locked(dir string) bool {
	f, err := os.Open(filepath.Join(dir, lockName))
	if err != nil {
		return false
	}
	defer f.Close()
	ok, err := tryLock(f, false)
	if ok {
		unlock(f)
	}
	return !ok && err == nil
}

// AppendLine appends v as one line of JSON. It opens the file each time, so that
// the user may delete it, and writes once, so that processes do not mix lines.
// ponytail: the file never shrinks, at about 0.5 KB per use; rotate if that matters.
func AppendLine(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

func appendHistory(dir string, e protocol.Event) {
	if err := AppendLine(filepath.Join(dir, HistoryFile), e); err != nil {
		slog.Warn("could not record a usage event", "error", err)
	}
}

// fingerprint changes when one of the files is edited, replaced, created or removed.
func fingerprint(paths ...string) string {
	var s strings.Builder
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil {
			fmt.Fprintf(&s, "%d bytes at %d;", info.Size(), info.ModTime().UnixNano())
		} else {
			s.WriteString("none;")
		}
	}
	return s.String()
}
