package docs

import (
	"fmt"
	"testing"
	"time"

	ygsync "github.com/reearth/ygo/sync"
)

// INFRA-9179 R1, R3 (the decision is recorded on LINUX-3245): a refusal another process committed
// reaches this process's room only through the store, and the room's instance loaded before it, so
// it does not know the refused suffix. A page's later frame of the refused client is then guarded,
// and its append cuts it under the document's lock (cutRefusedGuards). The cut tells the instance
// the suffix it read (AppendGuardedUpdate) before the sender is refused: the page's first connection
// gets the refused-update close and no 1, and its next connection's resend is refused at once with
// the refusal message (refuseRefusedSuffixes), so the page parks the row. With the refusal committed
// before the room loads, the load reads it, and both connections are refused at once with the
// message. Review probe E1.
func TestALaterFrameOfASuffixAnotherProcessRefusedIsRefused(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprintf("refusal committed before the room loads=%t", before), func(t *testing.T) {
			t.Parallel()
			f := makeGuardedHistory(t, true)
			database, room, service, url := openRoomRefusedElsewhere(t, f, before)
			for attempt := 1; attempt <= 2; attempt++ {
				page := dialWritableStatusFramePage(t, url, room)
				page.handshake()
				answered := len(page.statuses)
				page.sendSync(ygsync.EncodeUpdate(f.later))
				ended := page.readUntilEndWithin(20 * time.Second)
				requireNoOneFor(t, page, answered, ended, fmt.Sprintf("connection %d's frame of the refused suffix", attempt))
				if before || attempt == 2 {
					requireRefusalMessage(t, page, f.client, f.clock)
				}
			}
			waitForLandedAppends(t, service, room)
			for _, row := range storedRows(t, database, room) {
				requireGuardedClient(t, row.update, f.client, f.clock, false)
			}
		})
	}
}
