package topology

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/topology"
)

// RaiseByteLimit raises, through conn, the byte limit of store's stream on the hub to its row's,
// and changes nothing else. It reads the raw configuration nats-server returns for the stream and,
// where the hub holds a byte limit above 0 and below the row's, sends one update: that raw
// configuration with max_bytes alone set to the row's value. Every other key goes back to the hub
// as the hub holds it, so a key an operator set, such as a duplicate window, stays as it is. It
// returns the change naming both values and true when it raised the limit. Where the hub holds no
// byte limit (0 or less, or no max_bytes key, which Check reads as 0), or one at or above the
// row's, or the row declares none, it sends no request but the read and returns false with the
// change naming the limit the hub holds and the row's, so the caller can tell a limit that is
// already the row's from one that differs; where the hub lacks the stream it returns false and no
// change. It never lowers a byte limit, which would delete stored messages. A read or an update
// that fails returns its error, which names both values for the update; the server's answer is an
// *APIError, as for a raise its file store cannot reserve. The read is bounded by requestTimeout
// within ctx (readConfig), and the update by ctx alone, as Apply's are.
func RaiseByteLimit(ctx context.Context, conn Requester, store topology.Store) (Change, bool, error) {
	name := store.Name()
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return Change{}, false, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found {
		return Change{}, false, nil
	}
	var deployed int64
	if value, ok := held["max_bytes"]; ok {
		if err := json.Unmarshal(value, &deployed); err != nil {
			return Change{}, false, fmt.Errorf("read %s: decode its max_bytes %s: %w", named(name, ""), value, err)
		}
	}
	declared := store.Config().MaxBytes
	change := Change{Stream: name, Field: "max_bytes", From: show(deployed), To: show(declared)}
	if declared <= 0 || deployed <= 0 || deployed >= declared {
		return change, false, nil
	}
	held["max_bytes"] = json.RawMessage(strconv.FormatInt(declared, 10))
	body, err := json.Marshal(held)
	if err == nil {
		err = request(ctx, conn, streamUpdateSubject(name), body, nil)
	}
	if err != nil {
		return Change{}, false, fmt.Errorf("raise max_bytes of %s from %d to %d: %w", named(name, ""), deployed, declared, err)
	}
	return change, true, nil
}
