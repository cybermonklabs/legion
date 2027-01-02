package presence

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// NewerProcess is the process of the session sid that started last of those that started after own: the
// greatest id among the processes whose id native.OrderedInstanceID takes, is greater than own, and whose
// record was stored at since or later. It is empty where there is none. A record that does not decode counts
// by its time all the same. It reads the keys and the records at the stream's leader, the greatest id first,
// and a record that the leader lists and cannot read is an Outage.
//
// ctx alone does not bound it, for the reason that ReadSession gives.
func NewerProcess(ctx context.Context, js jetstream.JetStream, sid, own string, since time.Time) (string, error) {
	op := "read the newer processes of " + sid
	ctx, cancel := withinDefault(bus.ShareLeaderAsks(ctx), js)
	defer cancel()
	conn := js.Conn()
	before := conn.LastError()
	prefix := apiPrefix(js.Options())
	info := prefix + "STREAM.INFO." + presenceStream
	subjects, _, err := processSubjects(ctx, conn, info, keyPrefix+sid+".*")
	if err != nil {
		return "", failure(op, err, conn, before, info)
	}
	ids := map[string]string{}
	var newer []string
	for _, subject := range subjects {
		if _, id, ok := processOf(subject); ok && id > own && native.OrderedInstanceID(id) {
			ids[subject] = id
			newer = append(newer, subject)
		}
	}
	if len(newer) == 0 {
		return "", nil
	}
	slices.SortFunc(newer, func(a, b string) int { return strings.Compare(ids[b], ids[a]) })
	legacy, err := bus.JetStreamOn(conn, nats.APIPrefix(prefix))
	if err != nil {
		return "", failure(op, err, nil, nil)
	}
	for some := range slices.Chunk(newer, leaderGetsInFlight) {
		messages, err := leaderMessages(ctx, legacy, some)
		if err != nil {
			return "", failure(op, err, conn, before, prefix+"STREAM.MSG.GET."+presenceStream)
		}
		for i, message := range messages {
			if message == nil {
				return "", listedUnread(op, some[i])
			}
			if entry, ok := entryOf(message); ok && !entry.StoredAt.Before(since) {
				return entry.ClientInstanceID, nil
			}
		}
	}
	return "", nil
}
