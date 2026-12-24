package tests

import (
	"bufio"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// As the command of "pacer run", this binary counts the signals it gets.
func init() {
	if os.Getenv("E2E_CHILD_COUNT") == "" {
		return
	}
	c := make(chan os.Signal, 10)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	fmt.Println("ready")
	<-c
	n := 1
	for quiet := time.After(time.Second); ; {
		select {
		case <-c:
			n++
		case <-quiet:
			fmt.Println("signals", n)
			os.Exit(0)
		}
	}
}

// openPTY returns both ends of a new terminal.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no terminals here:", err)
	}
	t.Cleanup(func() { master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { slave.Close() })
	return master, slave
}

// The terminal already sends Ctrl+C to the command. If pacer passed it on as
// well, the command would see two, and many tools then quit without cleaning up.
// Nobody but pacer can pass on a signal that was sent to pacer alone.
func TestCommandOnATerminalGetsEachSignalOnce(t *testing.T) {
	if signal.Ignored(os.Interrupt) {
		t.Skip("SIGINT is ignored here")
	}
	t.Parallel()
	home := fakeDaemon(t, "")
	for name, send := range map[string]func(master *os.File, pacer *os.Process){
		"ctrl-c": func(master *os.File, _ *os.Process) { master.Write([]byte{3}) },
		"kill":   func(_ *os.File, pacer *os.Process) { pacer.Signal(syscall.SIGTERM) },
	} {
		t.Run(name, func(t *testing.T) {
			master, slave := openPTY(t)
			self, _ := os.Executable()
			c := command(home, "run", "--task", "cpu_heavy", "--", self)
			c.Env = append(c.Env, "E2E_CHILD_COUNT=1")
			c.Stdin, c.Stderr = slave, slave
			c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true} // stdin becomes its terminal
			out, err := c.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			killer := time.AfterFunc(10*time.Second, func() { syscall.Kill(-c.Process.Pid, syscall.SIGKILL) })
			defer killer.Stop()
			r := bufio.NewReader(out)
			if line, err := r.ReadString('\n'); line != "ready\n" {
				t.Fatalf("%q %v", line, err)
			}
			send(master, c.Process)
			line, _ := r.ReadString('\n')
			c.Wait()
			if strings.TrimSpace(line) != "signals 1" || c.ProcessState.ExitCode() != 0 {
				t.Errorf("command reported %q, exit %d; want one signal", line, c.ProcessState.ExitCode())
			}
		})
	}
}
