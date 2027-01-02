package docs

import (
	"fmt"
	"testing"
	"time"

	ygsync "github.com/reearth/ygo/sync"
)

func TestALaterFrameOfASuffixAnotherProcessRefusedIsRefused(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprintf("refusal committed before the room loads=%t", before), func(t *testing.T) {
			t.Parallel()
			f := makeGuardedHistory(t, true)
			database, room, service, url := openRoomRefusedElsewhere(t, f, before, nil)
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
