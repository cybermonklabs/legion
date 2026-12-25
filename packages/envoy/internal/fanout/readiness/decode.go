package fanoutready

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
)

// Decode reads the body and stored time of readiness's subject-form direct-get answer.
// It returns a reason for missing, malformed or stale state, a different service or an invalid
// partition count. It does not judge owner_phases; Read alone decides ownership from that list.
func Decode(answer *nats.Msg, now time.Time) (listenerwire.Health, string) {
	refused := func(format string, args ...any) (listenerwire.Health, string) {
		return listenerwire.Health{}, fmt.Sprintf(format, args...)
	}
	if answer == nil {
		return refused("fan-out's readiness entry has no answer")
	}
	subject := "$KV." + Bucket + "." + Key
	if status := answer.Header.Get("Status"); status != "" {
		return refused("the read of fan-out's readiness entry %s answered status %s: %s", subject, status, answer.Header.Get("Description"))
	}
	for _, header := range [...]struct{ name, want string }{
		{nats.JSStream, "KV_" + Bucket},
		{nats.JSSubject, subject},
		{nats.JSSequence, ""},
		{nats.JSTimeStamp, ""},
	} {
		values := answer.Header.Values(header.name)
		if len(values) != 1 || values[0] == "" || header.want != "" && values[0] != header.want {
			return refused("fan-out's readiness entry answered invalid %s: %q", header.name, values)
		}
	}
	sequence, err := strconv.ParseUint(answer.Header.Get(nats.JSSequence), 10, 64)
	if err != nil || sequence == 0 {
		return refused("fan-out's readiness entry answered invalid sequence %q", answer.Header.Get(nats.JSSequence))
	}
	stored, err := time.Parse(time.RFC3339Nano, answer.Header.Get(nats.JSTimeStamp))
	if err != nil {
		return refused("fan-out's readiness entry answered invalid stored time: %v", err)
	}
	return DecodeStored(answer.Data, stored, sequence, now)
}

// DecodeStored checks a stored readiness record's health body, service, partition count and
// freshness without judging owner_phases. Callers supply the server-stored time and sequence from
// their read; Decode calls it after checking direct-get headers.
func DecodeStored(data []byte, stored time.Time, sequence uint64, now time.Time) (listenerwire.Health, string) {
	refused := func(format string, args ...any) (listenerwire.Health, string) {
		return listenerwire.Health{}, fmt.Sprintf(format, args...)
	}
	if age := now.Sub(stored); age > Freshness {
		return refused("fan-out's readiness entry was stored at %s, %s before %s, older than %s", stored.UTC().Format(time.RFC3339), age, now.UTC().Format(time.RFC3339), Freshness)
	}
	var body listenerwire.Health
	if err := json.Unmarshal(data, &body); err != nil {
		return refused("fan-out's readiness entry at %d does not decode as a health body: %v", sequence, err)
	}
	if body.Service != listenerwire.FanoutReadinessService {
		return refused("fan-out's readiness entry at %d names the service %q, not %s", sequence, body.Service, listenerwire.FanoutReadinessService)
	}
	if body.Partitions < 1 {
		return refused("fan-out's readiness entry at %d carries no partition count", sequence)
	}
	if body.Partitions > listenerwire.FanoutMaxPartitions {
		return refused("fan-out's readiness entry at %d carries %d partitions, above the %d fan-out runs", sequence, body.Partitions, listenerwire.FanoutMaxPartitions)
	}
	return body, ""
}
