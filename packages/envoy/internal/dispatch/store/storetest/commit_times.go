package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// CommitTimes holds, by event id, the commit times that an events.LiveDelivery sends on it.
type CommitTimes map[int64]time.Time

// Exec takes the notices of events.CommitStampsChannel in place of the database.
func (c CommitTimes) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	for _, payload := range args[0].([]string) {
		var stamps [][3]int64
		if err := json.Unmarshal([]byte(payload), &stamps); err != nil {
			return pgconn.CommandTag{}, fmt.Errorf("read the commit times %q: %w", payload, err)
		}
		for _, stamp := range stamps {
			c[stamp[1]] = time.UnixMicro(stamp[0]).UTC()
		}
	}
	return pgconn.CommandTag{}, nil
}
