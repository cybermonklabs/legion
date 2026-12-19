package topology

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// ByteLimitRaise is what RaiseByteLimit did with a stream's byte limit.
type ByteLimitRaise int

const (
	// ByteLimitLeft is a byte limit left as the hub holds it, one Apply would not change to the
	// row's because that would lower it, or the limit of a stream the hub lacks.
	ByteLimitLeft ByteLimitRaise = iota
	// ByteLimitAtRow is a byte limit the hub already holds at the row's.
	ByteLimitAtRow
	// ByteLimitRaised is a byte limit raised to the row's.
	ByteLimitRaised
)

// RaiseByteLimit raises, through conn, the byte limit of store's stream on the hub to its row's,
// and changes nothing else. It reads the raw configuration nats-server returns for the stream and
// compares its max_bytes as Check does; where that differs and Apply would set it, it sends Apply's
// update with max_bytes alone set: the raw configuration with every other key as the hub holds it,
// so a key an operator set, such as a duplicate window, stays as it is. It never sends a byte limit
// lower than the one it read. nats-server has no compare-and-set on an update, so a raiser of a
// lower row whose read comes before a higher raise and whose update comes after it lowers the limit
// to its own row's, and the server deletes the oldest messages past it. The Change names the limit
// the hub held and the row's, or for ByteLimitAtRow the limit the hub holds twice, and is empty for
// a stream the hub lacks. A read or an update that fails returns its error, which names both values
// for the update; the server's answer is an *APIError, as for a raise its file store cannot
// reserve. The read is bounded by requestTimeout within ctx (readConfig), and the update by ctx
// alone, as Apply's are.
func RaiseByteLimit(ctx context.Context, conn Requester, store topology.Store) (Change, ByteLimitRaise, error) {
	name := store.Name()
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return Change{}, ByteLimitLeft, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found {
		return Change{}, ByteLimitLeft, nil
	}
	compared, err := compareStream(store, held)
	if err != nil {
		return Change{}, ByteLimitLeft, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	at := slices.IndexFunc(compared.fields, func(f field[nats.StreamConfig]) bool { return f.name == "max_bytes" })
	if at < 0 {
		limit := show(compared.deployed.MaxBytes)
		return Change{Stream: name, Field: "max_bytes", From: limit, To: limit}, ByteLimitAtRow, nil
	}
	maxBytes := compared.fields[at]
	if maxBytes.refused != "" {
		return Change{Stream: name, Field: "max_bytes", From: maxBytes.deployed, To: maxBytes.declared}, ByteLimitLeft, nil
	}
	compared.fields, compared.keys = fields[nats.StreamConfig]{maxBytes}, nil
	update, changes, _, err := updated(compared, name, "")
	if err == nil {
		var body []byte
		if body, err = json.Marshal(update.held); err == nil {
			err = request(ctx, conn, streamUpdateSubject(name), body, nil)
		}
	}
	if err != nil {
		return Change{}, ByteLimitLeft, fmt.Errorf("raise max_bytes of %s from %s to %s: %w", named(name, ""), maxBytes.deployed, maxBytes.declared, err)
	}
	return changes[0], ByteLimitRaised, nil
}
