// Package fanoutready reads fan-out's readiness entry, the key readiness of the bucket envoy_fanout,
// which fan-out's owner of partition 0 puts every five minutes while every partition has an owner,
// and answers whether fan-out owns its partitions.
package fanoutready

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// Bucket is fan-out's bucket, whose stream is KV_<Bucket>.
	Bucket = "envoy_fanout"
	// Key is the readiness entry's key in Bucket.
	Key = "readiness"
	// Freshness is how long before a read an entry may have been stored and still count: two of
	// partition 0's five-minute puts, so one missed put does not read as not owned, plus the bound on
	// the skew between the reader's clock and the server's that stored it.
	Freshness = 10*time.Minute + contracts.ClockSkewBound
	// maxPartitions is the largest partition count fan-out runs: an entry that carries more names a
	// layout no fan-out runs, so its list proves no ownership.
	maxPartitions = 256
)

// Ownership is a read's answer: whether fan-out owns its partitions, and where it does not, why.
type Ownership struct {
	Owned  bool
	Reason string
}

// Read reads only Key through its subject-form direct get. Any replica may answer, so an older
// answer must meet the same freshness and ownership checks as every other entry. An entry is owned
// only while its stored time is within Freshness and its health body names fan-out and lists each
// partition once, with every listed owner, the router included, active. Missing, refused or
// malformed answers are not owned with a reason. A connection failure is returned as an error.
func Read(ctx context.Context, conn *bus.Client, now time.Time) (Ownership, error) {
	subject := "$KV." + Bucket + "." + Key
	answer, err := bus.RequestConfirmedOnConn(ctx, conn.Connection(), "$JS.API.DIRECT.GET.KV_"+Bucket+"."+subject, nil)
	switch {
	case errors.Is(err, bus.ErrPublishDenied), errors.Is(err, nats.ErrPermissionViolation), errors.Is(err, nats.ErrNoResponders):
		return notOwned("the read of fan-out's readiness entry %s was refused: %v", subject, err)
	case err != nil:
		return Ownership{}, err
	}
	if status := answer.Header.Get("Status"); status != "" {
		return notOwned("the read of fan-out's readiness entry %s answered status %s: %s", subject, status, answer.Header.Get("Description"))
	}
	for _, header := range [...]struct{ name, want string }{
		{nats.JSStream, "KV_" + Bucket},
		{nats.JSSubject, subject},
		{nats.JSSequence, ""},
		{nats.JSTimeStamp, ""},
	} {
		values := answer.Header.Values(header.name)
		if len(values) != 1 || values[0] == "" || header.want != "" && values[0] != header.want {
			return notOwned("fan-out's readiness entry answered invalid %s: %q", header.name, values)
		}
	}
	sequence, err := strconv.ParseUint(answer.Header.Get(nats.JSSequence), 10, 64)
	if err != nil || sequence == 0 {
		return notOwned("fan-out's readiness entry answered invalid sequence %q", answer.Header.Get(nats.JSSequence))
	}
	stored, err := time.Parse(time.RFC3339Nano, answer.Header.Get(nats.JSTimeStamp))
	if err != nil {
		return notOwned("fan-out's readiness entry answered invalid stored time: %v", err)
	}
	entry := bus.SubjectMessage{Data: answer.Data, Sequence: sequence, Time: stored}
	if age := now.Sub(entry.Time); age > Freshness {
		return notOwned("fan-out's readiness entry was stored at %s, %s before %s, older than %s", entry.Time.UTC().Format(time.RFC3339), age, now.UTC().Format(time.RFC3339), Freshness)
	}
	var body listenerwire.Health
	if err := json.Unmarshal(entry.Data, &body); err != nil {
		return notOwned("fan-out's readiness entry at %d does not decode as a health body: %v", entry.Sequence, err)
	}
	if body.Service != listenerwire.FanoutReadinessService {
		return notOwned("fan-out's readiness entry at %d names the service %q, not %s", entry.Sequence, body.Service, listenerwire.FanoutReadinessService)
	}
	if body.Partitions < 1 {
		return notOwned("fan-out's readiness entry at %d carries no partition count", entry.Sequence)
	}
	if body.Partitions > maxPartitions {
		return notOwned("fan-out's readiness entry at %d carries %d partitions, above the %d fan-out runs", entry.Sequence, body.Partitions, maxPartitions)
	}
	if len(body.OwnerPhases) == 0 {
		return notOwned("fan-out's readiness entry at %d lists no slot's owner phase", entry.Sequence)
	}
	listed := make(map[string]bool, len(body.OwnerPhases))
	partitions := 0
	for _, slot := range body.OwnerPhases {
		isPartition := partitionSlot(slot.Slot, body.Partitions)
		if !isPartition && slot.Slot != listenerwire.FanoutRouterSlot {
			return notOwned("fan-out's readiness entry at %d lists the slot %q, neither a partition of 0 to %d nor %s", entry.Sequence, slot.Slot, body.Partitions-1, listenerwire.FanoutRouterSlot)
		}
		if listed[slot.Slot] {
			return notOwned("fan-out's readiness entry at %d lists the slot %s twice", entry.Sequence, slot.Slot)
		}
		listed[slot.Slot] = true
		if isPartition {
			partitions++
		}
		if slot.Phase != listenerwire.FanoutReadinessActive {
			return notOwned("fan-out's readiness entry at %d lists the slot %s's owner in phase %q, not %s", entry.Sequence, slot.Slot, slot.Phase, listenerwire.FanoutReadinessActive)
		}
	}
	if partitions < body.Partitions {
		for p := 0; ; p++ {
			if !listed[strconv.Itoa(p)] {
				return notOwned("fan-out's readiness entry at %d lists no owner phase of partition %d of %d", entry.Sequence, p, body.Partitions)
			}
		}
	}
	return Ownership{Owned: true}, nil
}

// partitionSlot reports whether token is the decimal form of a partition of 0 to partitions-1,
// written with no sign and no leading zero.
func partitionSlot(token string, partitions int) bool {
	partition, err := strconv.Atoi(token)
	return err == nil && partition >= 0 && partition < partitions && strconv.Itoa(partition) == token
}

func notOwned(format string, args ...any) (Ownership, error) {
	return Ownership{Reason: fmt.Sprintf(format, args...)}, nil
}
