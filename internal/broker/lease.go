package broker

import (
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
)

type lease struct {
	id        string
	owner     string
	taskType  string
	count     int
	ttl       int // seconds; renewals reuse it
	createdAt time.Time
	expiresAt time.Time

	key    string // idempotency key, may be empty
	params params
	resp   protocol.AcquireResponse

	lowestRAM float64 // least available RAM in MB while held
}

// params are the normalized request fields that must match for a repeated
// idempotency key to return the same lease.
type params struct {
	taskType     string
	count        int
	owner        string
	ttl          int
	allowPartial bool
}

func newLeaseID() string {
	b := make([]byte, 16)
	rand.Read(b) // never fails since Go 1.24
	return hex.EncodeToString(b)
}
