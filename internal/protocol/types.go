// Package protocol holds the JSON types shared by the daemon, CLI and MCP server.
package protocol

import "time"

const (
	CodeInvalidArgument        = "invalid_argument"
	CodeLeaseNotFound          = "lease_not_found"
	CodeIdempotencyKeyConflict = "idempotency_key_conflict"
	CodeProfileExceedsCapacity = "profile_exceeds_capacity"
	CodeUnauthorized           = "unauthorized"
	CodeForbidden              = "forbidden"
	CodeActiveLeases           = "active_leases"
	CodeInternal               = "internal"
)

// APIVersion increases with every incompatible change to the daemon's HTTP API.
const APIVersion = 1

// ServiceName identifies a pacer daemon in Health.
const ServiceName = "pacer"

type Health struct {
	Service       string `json:"service"`
	Version       string `json:"version"`
	APIVersion    int    `json:"api_version"`
	PID           int    `json:"pid"`
	UptimeSeconds int    `json:"uptime_seconds"`
	// RestartPending: config.json or the executable changed since the daemon
	// started; it restarts once no lease is active.
	RestartPending bool `json:"restart_pending"`
}

type RenewRequest struct {
	TTLSeconds *int `json:"ttl_seconds,omitempty"`
}

type ShutdownRequest struct {
	Force bool `json:"force"`
}

type ShutdownResponse struct {
	Stopped bool `json:"stopped"`
}

// ErrorBody is the JSON body of every failed request.
type ErrorBody struct {
	Error *Error `json:"error"`
}

// Error is a request failure. Running out of slots is a normal result, not an Error.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

type LimitingFactor string

const (
	FactorMetricsUnavailable LimitingFactor = "metrics_unavailable"
	FactorCPUBrake           LimitingFactor = "cpu_brake"
	FactorCapacity           LimitingFactor = "capacity"
	FactorDisk               LimitingFactor = "disk"
	FactorRAM                LimitingFactor = "ram"
	FactorCPU                LimitingFactor = "cpu"
	FactorProfileCap         LimitingFactor = "profile_cap"
)

type Budget struct {
	TaskType               string         `json:"task_type"`
	RecommendedConcurrency int            `json:"recommended_concurrency"`
	MaxSafeConcurrency     int            `json:"max_safe_concurrency"`
	Throttle               bool           `json:"throttle"`
	LimitingFactor         LimitingFactor `json:"limiting_factor"`
	RetryAfterMS           int            `json:"retry_after_ms"`
	ActiveLeasesCount      int            `json:"active_leases_count"`
	Reason                 string         `json:"reason"`
}

// AcquireRequest uses pointers where an omitted field differs from its zero value.
type AcquireRequest struct {
	TaskType       string `json:"task_type"`
	RequestedCount int    `json:"requested_count"`
	Owner          string `json:"owner"`
	TTLSeconds     *int   `json:"ttl_seconds,omitempty"`
	AllowPartial   *bool  `json:"allow_partial,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type AcquireResponse struct {
	LeaseID        *string        `json:"lease_id"`
	TaskType       string         `json:"task_type"`
	Owner          string         `json:"owner"`
	RequestedCount int            `json:"requested_count"`
	GrantedCount   int            `json:"granted_count"`
	Partial        bool           `json:"partial"`
	TTLSeconds     int            `json:"ttl_seconds"`
	ExpiresAt      *time.Time     `json:"expires_at"`
	Throttle       bool           `json:"throttle"`
	LimitingFactor LimitingFactor `json:"limiting_factor"`
	RetryAfterMS   int            `json:"retry_after_ms"`
	Reason         string         `json:"reason"`
}

type RenewResponse struct {
	LeaseID      string    `json:"lease_id"`
	GrantedCount int       `json:"granted_count"`
	TTLSeconds   int       `json:"ttl_seconds"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type ReleaseResponse struct {
	LeaseID  string `json:"lease_id"`
	Released bool   `json:"released"`
}

type LeaseInfo struct {
	LeaseID             string `json:"lease_id"`
	Owner               string `json:"owner"`
	TaskType            string `json:"task_type"`
	GrantedCount        int    `json:"granted_count"`
	AgeSeconds          int    `json:"age_seconds"`
	RemainingTTLSeconds int    `json:"remaining_ttl_seconds"`
}

type LeaseList struct {
	Leases []LeaseInfo `json:"leases"`
}

// Status is filled by the broker, except Version and UptimeSeconds, which the daemon owns.
type Status struct {
	Version               string  `json:"version"`
	UptimeSeconds         int     `json:"uptime_seconds"`
	LogicalCores          float64 `json:"logical_cores"`
	CPUCurrentPct         float64 `json:"cpu_current_pct"`
	CPUEMAPct             float64 `json:"cpu_ema_pct"`
	TotalRAMMB            float64 `json:"total_ram_mb"`
	AvailRAMCurrentMB     float64 `json:"avail_ram_current_mb"`
	AvailRAMEMAMB         float64 `json:"avail_ram_ema_mb"`
	EffectiveReserveRAMMB float64 `json:"effective_reserve_ram_mb"`
	DiskFreeMB            float64 `json:"disk_free_mb"`
	SampleAgeMS           int64   `json:"sample_age_ms"`
	CPUBrakeActive        bool    `json:"cpu_brake_active"`
	ActiveLeasesCount     int     `json:"active_leases_count"`
}

// Events of the usage history.
const (
	EventGranted = "granted"
	EventEnded   = "ended"
	EventGaveUp  = "gave_up" // refused, and did not ask again

	EndReleased      = "released"
	EndExpired       = "expired"
	EndDaemonStopped = "daemon_stopped"
)

// Event is one line of history.jsonl. It never holds the command or a lease ID.
type Event struct {
	Time           time.Time      `json:"time"`
	Event          string         `json:"event"`
	TaskType       string         `json:"task_type"`
	Owner          string         `json:"owner"`
	RequestedCount int            `json:"requested_count"`
	GrantedCount   int            `json:"granted_count"`
	WaitedSeconds  float64        `json:"waited_seconds"`            // granted, gave_up: since the first refusal
	LimitingFactor LimitingFactor `json:"limiting_factor,omitempty"` // of a smaller grant or a refusal
	HeldSeconds    float64        `json:"held_seconds,omitempty"`    // ended
	End            string         `json:"end,omitempty"`             // ended: how
	AvailRAMMB     float64        `json:"avail_ram_mb"`              // now; for ended, the lowest while held
}

// Outcomes of a heavy command that pacer hook saw.
const (
	HookPaced       = "paced"       // attempted pacer run, before permission checks
	HookBlocked     = "blocked"     // denied; the agent was told how to run it
	HookSkipped     = "skipped"     // let through because of PACER_SKIP
	HookUnavailable = "unavailable" // let through because pacer does not work
)

// HookEvent is one line of hook.jsonl. It never holds the command; ToolUseID
// finds it in the agent's own transcript.
type HookEvent struct {
	Time      time.Time `json:"time"`
	Outcome   string    `json:"outcome"`
	Rule      string    `json:"rule"`             // which kind of command, such as "go test"
	Reason    string    `json:"reason,omitempty"` // skipped: the value of PACER_SKIP
	Agent     string    `json:"agent,omitempty"`
	Project   string    `json:"project,omitempty"` // name of the working directory
	SessionID string    `json:"session_id,omitempty"`
	ToolUseID string    `json:"tool_use_id,omitempty"`
}

// RunEvent is independent of both hook attempts and lease grants. The random
// RunID links a start to its measurements without exposing a lease ID or PID.
type RunEvent struct {
	Time         time.Time `json:"time"`
	Event        string    `json:"event"`
	RunID        string    `json:"run_id"`
	TaskType     string    `json:"task_type"`
	Tool         string    `json:"tool"`
	GrantedCount int       `json:"granted_count"`
	Usage        *RunUsage `json:"usage,omitempty"`
}

type RunUsage struct {
	PeakRSSMB  *float64 `json:"peak_rss_mb"` // null if no sample caught the process
	CPUSeconds float64  `json:"cpu_seconds"`
	Samples    int      `json:"samples"`
}
