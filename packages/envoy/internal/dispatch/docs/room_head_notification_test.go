package docs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const headPayloadOfTheBuildBefore = `json_build_object('r', $1::text, 'v', $2::bigint, 'p', $3::text)::text`

const announceAsTheBuildBefore = `select ` +
	`pg_notify('` + documentHeadChannel + `', ` + headPayloadOfTheBuildBefore + `), ` +
	`pg_notify('` + documentChangedChannel + `', $1::text)`

func nextHeadPayload(t *testing.T, heard <-chan documentHeadNotification, artifactID, what string) string {
	t.Helper()
	deadline := time.After(roomWait(t))
	for {
		select {
		case got := <-heard:
			if got.channel != documentHeadChannel {
				continue
			}
			var announced documentHead
			if err := json.Unmarshal([]byte(got.payload), &announced); err != nil {
				t.Fatalf("%s: decode the head announcement %q: %v", what, got.payload, err)
			}
			if announced.R == artifactID {
				return got.payload
			}
		case <-deadline:
			t.Fatalf("%s: no head announcement for %s within %v", what, artifactID, roomWait(t))
		}
	}
}

func replayHeadPayload(t *testing.T, database *store.Store, payload string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t),
		`select pg_notify('`+documentHeadChannel+`', $1::text)`, payload); err != nil {
		t.Fatalf("replay the head announcement %q: %v", payload, err)
	}
}
