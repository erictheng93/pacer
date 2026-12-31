package cli

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/protocol"
)

// hookCounts counts the heavy commands that pacer hook saw.
type hookCounts struct {
	Paced       int `json:"paced"`
	Blocked     int `json:"blocked"`
	Skipped     int `json:"skipped"`
	WrongMatch  int `json:"wrong_match"` // part of Skipped
	Unavailable int `json:"unavailable"`
}

func (c *hookCounts) add(e protocol.HookEvent) {
	switch e.Outcome {
	case protocol.HookPaced:
		c.Paced++
	case protocol.HookBlocked:
		c.Blocked++
	case protocol.HookSkipped:
		c.Skipped++
		if e.Reason == "wrong-match" {
			c.WrongMatch++
		}
	case protocol.HookUnavailable:
		c.Unavailable++
	}
}

// The hook sees attempts before the agent's permission check.
func (c hookCounts) adoption() float64 {
	attempts := c.Paced + c.Skipped - c.WrongMatch + c.Unavailable
	if attempts == 0 {
		return 0
	}
	return math.Round(1000*float64(c.Paced)/float64(attempts)) / 10
}

type hookStats struct {
	hookCounts
	AdoptionPct   float64                `json:"adoption_pct"`
	ByProject     map[string]*hookCounts `json:"by_project"`
	BlockedByRule map[string]int         `json:"blocked_by_rule"`
}

type dayStats struct {
	Date    string `json:"date"`
	Uses    int    `json:"uses"`
	Limited int    `json:"limited"`
	GaveUp  int    `json:"gave_up"`
}

// usageStats is what the runs of a tool used per slot, in the units of a
// profile in the configuration.
type usageStats struct {
	TaskType    string  `json:"task_type"`
	Tool        string  `json:"tool"`
	Runs        int     `json:"runs"`
	MedianRAMMB float64 `json:"median_ram_mb"` // of the peak of each run
	MaxRAMMB    float64 `json:"max_ram_mb"`
	CPUCores    float64 `json:"cpu_cores"` // average
}

type runUsage struct {
	ram                     []float64
	cpuSeconds, slotSeconds float64
}

// stats counts granted leases as uses. Only the first three fields cover all
// time; the others cover the last Days calendar days, today included.
type stats struct {
	TotalUses int        `json:"total_uses"`
	FirstUsed *time.Time `json:"first_used"`
	LastUsed  *time.Time `json:"last_used"`

	Days               int            `json:"days"`
	Uses               int            `json:"uses"`
	RunsStarted        int            `json:"runs_started"`
	Limited            int            `json:"limited"` // reduced, waited or both
	Reduced            int            `json:"reduced"`
	Waited             int            `json:"waited"`
	AverageWaitSeconds float64        `json:"average_wait_seconds"` // of those that waited
	LongestWaitSeconds float64        `json:"longest_wait_seconds"`
	GaveUp             int            `json:"gave_up"`
	GaveUpPct          float64        `json:"gave_up_pct"` // of uses and gave_up together
	Expired            int            `json:"expired"`     // leases nobody released
	HeldHours          float64        `json:"held_hours"`
	LowestAvailRAMMB   *float64       `json:"lowest_avail_ram_mb"` // while a lease was held
	ByDay              []dayStats     `json:"by_day"`              // days with events only
	ByTask             map[string]int `json:"by_task"`
	ByOwner            map[string]int `json:"by_owner"`
	Usage              []usageStats   `json:"usage"`
	Hook               hookStats      `json:"hook"`
	UnreadableLines    int            `json:"unreadable_lines"`
}

var defaultRunOwner = regexp.MustCompile(`^run-\d+$`)

func (s *stats) add(e protocol.Event, from time.Time, days map[string]*dayStats) {
	if e.Event == protocol.EventGranted {
		s.TotalUses++
		if s.FirstUsed == nil || e.Time.Before(*s.FirstUsed) {
			s.FirstUsed = &e.Time
		}
		if s.LastUsed == nil || e.Time.After(*s.LastUsed) {
			s.LastUsed = &e.Time
		}
	}
	if e.Time.Before(from) {
		return
	}
	date := e.Time.Local().Format(time.DateOnly)
	if days[date] == nil && e.Event != protocol.EventEnded {
		days[date] = &dayStats{Date: date}
	}
	switch e.Event {
	case protocol.EventGranted:
		s.Uses++
		days[date].Uses++
		s.ByTask[e.TaskType]++
		owner := e.Owner
		if defaultRunOwner.MatchString(owner) {
			owner = "pacer run"
		}
		s.ByOwner[owner]++
		reduced, waited := e.GrantedCount < e.RequestedCount, e.WaitedSeconds > 0
		if reduced {
			s.Reduced++
		}
		if waited {
			s.Waited++
			s.AverageWaitSeconds += e.WaitedSeconds // a sum until finish
			s.LongestWaitSeconds = max(s.LongestWaitSeconds, e.WaitedSeconds)
		}
		if reduced || waited {
			s.Limited++
			days[date].Limited++
		}
	case protocol.EventGaveUp:
		s.GaveUp++
		days[date].GaveUp++
	case protocol.EventEnded:
		s.HeldHours += e.HeldSeconds / 3600
		if e.End == protocol.EndExpired {
			s.Expired++
		}
		if s.LowestAvailRAMMB == nil || e.AvailRAMMB < *s.LowestAvailRAMMB {
			s.LowestAvailRAMMB = &e.AvailRAMMB
		}
	}
}

// eachLine decodes every line of a file that may not exist and returns how many
// were unreadable, such as one cut short by a crash.
func eachLine[T any](path string, f func(T)) (unreadable int, err error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		var v T
		if json.Unmarshal(lines.Bytes(), &v) != nil {
			unreadable++
			continue
		}
		f(v)
	}
	return unreadable, lines.Err()
}

func readStats(dir string, days int, now time.Time) (stats, error) {
	s := stats{Days: days, ByDay: []dayStats{}, Usage: []usageStats{}, ByTask: map[string]int{}, ByOwner: map[string]int{},
		Hook: hookStats{ByProject: map[string]*hookCounts{}, BlockedByRule: map[string]int{}}}
	y, m, d := now.Date()
	from := time.Date(y, m, d-days+1, 0, 0, 0, 0, now.Location())
	byDay := map[string]*dayStats{}
	bad, err := eachLine(filepath.Join(dir, daemon.HistoryFile), func(e protocol.Event) {
		if e.Time.IsZero() {
			s.UnreadableLines++
			return
		}
		s.add(e, from, byDay)
	})
	if err != nil {
		return s, err
	}
	badHook, err := eachLine(filepath.Join(dir, daemon.HookFile), func(e protocol.HookEvent) {
		if e.Time.Before(from) {
			return
		}
		s.Hook.add(e)
		if s.Hook.ByProject[e.Project] == nil {
			s.Hook.ByProject[e.Project] = &hookCounts{}
		}
		s.Hook.ByProject[e.Project].add(e)
		if e.Outcome == protocol.HookBlocked {
			s.Hook.BlockedByRule[e.Rule]++
		}
	})
	if err != nil {
		return s, err
	}
	started := map[string]time.Time{}
	usage := map[[2]string]*runUsage{}
	badRuns, err := eachLine(filepath.Join(dir, daemon.RunsFile), func(e protocol.RunEvent) {
		if e.Time.Before(from) {
			return
		}
		if e.Event == "started" {
			s.RunsStarted++
			started[e.RunID] = e.Time
			return
		}
		start, ok := started[e.RunID]
		seconds := e.Time.Sub(start).Seconds()
		if !ok || seconds <= 0 || e.GrantedCount < 1 || e.Usage == nil || e.Usage.PeakRSSMB == nil {
			return
		}
		key := [2]string{e.TaskType, e.Tool}
		if usage[key] == nil {
			usage[key] = &runUsage{}
		}
		u, slots := usage[key], float64(e.GrantedCount)
		u.ram = append(u.ram, *e.Usage.PeakRSSMB/slots)
		u.cpuSeconds += e.Usage.CPUSeconds
		u.slotSeconds += seconds * slots
	})
	if err != nil {
		return s, err
	}
	s.UnreadableLines += bad + badHook + badRuns
	s.Hook.AdoptionPct = s.Hook.adoption()
	for _, date := range slices.Sorted(maps.Keys(byDay)) {
		s.ByDay = append(s.ByDay, *byDay[date])
	}
	round := func(x float64) float64 { return math.Round(x*100) / 100 }
	for key, u := range usage {
		slices.Sort(u.ram)
		s.Usage = append(s.Usage, usageStats{TaskType: key[0], Tool: key[1], Runs: len(u.ram),
			MedianRAMMB: math.Round(u.ram[len(u.ram)/2]), MaxRAMMB: math.Round(u.ram[len(u.ram)-1]), CPUCores: round(u.cpuSeconds / u.slotSeconds)})
	}
	slices.SortFunc(s.Usage, func(x, y usageStats) int {
		return cmp.Or(strings.Compare(x.TaskType, y.TaskType), strings.Compare(x.Tool, y.Tool))
	})
	if s.Waited > 0 {
		s.AverageWaitSeconds = round(s.AverageWaitSeconds / float64(s.Waited))
	}
	if n := s.Uses + s.GaveUp; n > 0 {
		s.GaveUpPct = round(100 * float64(s.GaveUp) / float64(n))
	}
	s.HeldHours = round(s.HeldHours)
	return s, nil
}

func (a *app) stats(args []string) int {
	f := newFlags("stats")
	days := f.Int("days", 30, "")
	if _, exit, ok := a.parse(f, args); !ok {
		return exit
	}
	if *days < 1 || *days > 36500 {
		return a.usageError("stats: --days must be between 1 and 36500")
	}
	dir, err := config.Dir()
	if err != nil {
		return a.failErr(err)
	}
	// Read directly, so that it works without a daemon and in a sandbox.
	s, err := readStats(dir, *days, time.Now())
	if err != nil {
		return a.failErr(err)
	}
	return a.output(s, exitOK, func() { a.printStats(s) })
}

func (a *app) printStats(s stats) {
	if s.UnreadableLines > 0 {
		a.warn("skipped %d unreadable lines of the history", s.UnreadableLines)
	}
	if s.TotalUses == 0 {
		a.printf("no uses recorded yet\n")
	} else {
		at := func(t *time.Time) string { return t.Local().Format("2006-01-02 15:04") }
		a.printf("all time: %d uses, first %s, last %s\n", s.TotalUses, at(s.FirstUsed), at(s.LastUsed))
	}
	a.printUses(s)
	a.printf("pacer run, last %d days: %d recorded command starts (each lease grant counts as a use)\n", s.Days, s.RunsStarted)
	a.printUsage(s.Usage)
	a.printHook(s.Hook, s.Days)
}

func (a *app) printUsage(usage []usageStats) {
	if len(usage) == 0 {
		return
	}
	a.printf("\nmeasured per slot (without work in Docker, WSL or a Gradle daemon):\n")
	w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TASK\tTOOL\tRUNS\tPEAK RAM, MEDIAN\tHIGHEST\tCPU CORES")
	for _, u := range usage {
		fmt.Fprintf(w, "%s\t%s\t%d\t%.0f MB\t%.0f MB\t%.2f\n", u.TaskType, u.Tool, u.Runs, u.MedianRAMMB, u.MaxRAMMB, u.CPUCores)
	}
	w.Flush()
}

func (a *app) printHook(h hookStats, days int) {
	if len(h.ByProject) == 0 {
		return
	}
	a.printf("\nhook, last %d days: %d pacer run attempts, %.1f%% of eligible attempts (before permission checks)\n", days, h.Paced, h.AdoptionPct)
	a.printf("  blocked: %d (%s)\n", h.Blocked, ranking(h.BlockedByRule))
	a.printf("  skipped: %d (%d as a wrong match)\n", h.Skipped, h.WrongMatch)
	a.printf("  let through because pacer was unavailable: %d\n\n", h.Unavailable)
	w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PROJECT\tADOPTION\tPACED ATTEMPTS\tBLOCKED\tSKIPPED\tUNAVAILABLE")
	for _, name := range slices.Sorted(maps.Keys(h.ByProject)) {
		c := h.ByProject[name]
		fmt.Fprintf(w, "%s\t%.1f%%\t%d\t%d\t%d\t%d\n", name, c.adoption(), c.Paced, c.Blocked, c.Skipped, c.Unavailable)
	}
	w.Flush()
}

func (a *app) printUses(s stats) {
	if s.Uses+s.GaveUp == 0 {
		return
	}
	a.printf("last %d days: %d uses, slots held for %.1f hours in total\n", s.Days, s.Uses, s.HeldHours)
	a.printf("  limited:         %d (%d got fewer slots, %d waited; average wait %.1f s, longest %.1f s)\n",
		s.Limited, s.Reduced, s.Waited, s.AverageWaitSeconds, s.LongestWaitSeconds)
	a.printf("  gave up waiting: %d (%.1f%% of requests)\n", s.GaveUp, s.GaveUpPct)
	a.printf("  never released:  %d (expired instead)\n", s.Expired)
	if s.LowestAvailRAMMB != nil {
		a.printf("  lowest free RAM: %.0f MB while slots were held\n", *s.LowestAvailRAMMB)
	}
	a.printf("by task:  %s\nby owner: %s\n\n", ranking(s.ByTask), ranking(s.ByOwner))
	w := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "DATE\tUSES\tLIMITED\tGAVE UP")
	for _, d := range s.ByDay {
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\n", d.Date, d.Uses, d.Limited, d.GaveUp)
	}
	w.Flush()
}

// ranking lists the counts, highest first.
func ranking(counts map[string]int) string {
	names := slices.Sorted(maps.Keys(counts))
	slices.SortStableFunc(names, func(x, y string) int { return counts[y] - counts[x] })
	for i, name := range names {
		names[i] = fmt.Sprintf("%s %d", name, counts[name])
	}
	return strings.Join(names, ", ")
}
