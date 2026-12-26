package dutytest

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const earlierBuildTakeHold = `insert into duty_holds (name, holder, token, expires_at, token_write)
	values ($1, $2, $3, now() + make_interval(secs => $4), $6)
	on conflict (name) do update
		set holder = excluded.holder, token = excluded.token, expires_at = excluded.expires_at, token_write = excluded.token_write
		where (duty_holds.expires_at <= now() or duty_holds.holder = excluded.holder)
			and (not $5::boolean or duty_holds.token = excluded.token)`

// TakeHoldAsAnEarlierBuild takes name's hold for holder, for ttl on the database's clock and with
// an empty token, with the take statement of a build that writes no build_holder (duty.NameBuild):
// a free, lapsed or holder's own row becomes holder's, and its build_holder stays as it was. It
// fails the test unless the take wrote the row.
func TakeHoldAsAnEarlierBuild(t testing.TB, db duty.Holds, name string, holder uuid.UUID, ttl time.Duration) {
	t.Helper()
	tag, err := db.Exec(t.Context(), earlierBuildTakeHold, name, holder, "", ttl.Seconds(), false, uuid.New())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take hold %q with an earlier build's statement: %d rows, error %v", name, tag.RowsAffected(), err)
	}
}
