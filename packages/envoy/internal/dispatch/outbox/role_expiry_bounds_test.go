package outbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestTheExpiryThatRecordsAnEventUndeliveredSettlesItsEarlierOwedKeeps(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-bound-two-copies"
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	event := expiredOnce(t, rig, outbox, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the copy kept again", role, len(lane))
	}
	taken := envelopeOf(t, lane[1])
	taken.DedupeKey = "agent.takeover.fedcba9876543210fedcba9876543210"
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), taken, "takeover-copy"); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	lane = keptLane(t, rig.client, role)
	expire(t, rig.client, role, lane[1])
	expire(t, rig.client, role, lane[2])

	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	if after := keptLane(t, rig.client, role); len(after) != 3 {
		t.Fatalf("role %s's kept lane holds %d copies, want the 3 it held when the event ended undelivered", role, len(after))
	}
	for _, row := range expiryRows(t, rig.database, event.ID, role) {
		if !row.settled {
			t.Fatalf("the expiry of attempt %d is still owed a keep after the event ended undelivered: %+v", row.attempt, row)
		}
	}
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v, want one", comments)
	}
}

func TestAnOutboxTheHoldDoesNotNameWritesNothingOfTheExpiries(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-not-the-holder"
	deps := rig.withIssueMessages(t, rig.deps())
	holder := holding(t, deps)
	other := New(deps)
	event := expiredOnce(t, rig, holder, role)

	other.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the process the hold does not name recorded %+v, want nothing", rows)
	}
	if cursor := expiryCursor(t, rig.database); cursor != 0 {
		t.Fatalf("the expiry cursor is %d after the other process's pass, want 0", cursor)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies after the other process's pass, want 1", role, len(lane))
	}

	holder.passKeptExpiries(ctx, unfenced{})
	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies after the holder's pass, want the copy kept again", role, len(lane))
	}
	expire(t, rig.client, role, keptLane(t, rig.client, role)[1])
	holder.passKeptExpiries(ctx, unfenced{})
	expire(t, rig.client, role, keptLane(t, rig.client, role)[2])

	other.passKeptExpiries(ctx, unfenced{})
	if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
		t.Fatalf("the process the hold does not name wrote %+v, want no comment", comments)
	}
	holder.passKeptExpiries(ctx, unfenced{})
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v after the holder's pass, want one", comments)
	}
}

// incompressibleRole is a role's name of length bytes that Postgres stores no shorter, so an index
// entry that holds it takes them all.
func incompressibleRole(t *testing.T, length int) string {
	t.Helper()
	raw := make([]byte, (length+1)/2)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)[:length]
}

// A notice's rows key its role's name, and PostgreSQL refuses a row whose key is longer than a
// btree entry holds (SQLSTATE 54000). The outbox writes a notice's rows in a savepoint, so such a
// refusal passes the notice over and does not fail the transaction that moves the notices' cursor,
// which would stop every role's notices behind it. A name whose rows PostgreSQL takes has each of
// its keeps handled, the last with its comment: names of 2,600 and 2,601 bytes of random text,
// whose key a probe first finds taken. The longest name whose subject published_destinations takes
// is handled the same way where the probe finds its key taken, and passed over where the probe
// finds it refused: nothing recorded and nothing kept again. A kept delivery's record holds the
// whole role or its digest, so the notice of a delivery to a name of 2,640 bytes settles its
// attempt failed. Either way the next role's notice is handled.
func TestANoticeOfALongRoleIsHandledWhereItsRowsFitAndHoldsNoOtherBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bytes int
		// fits says the case requires PostgreSQL to take the key of the name's rows.
		fits bool
	}{
		{"a name of 2600 bytes", 2600, true},
		{"a name of 2601 bytes", 2601, true},
		{"a name whose subject is the longest published_destinations takes", model.MaxRecordedSubjectBytes - len(subjectnamestest.RoleTopic("")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := incompressibleRole(t, tc.bytes)
			rig.claimRegisteredAt(t, role, "ses_long_role_gone", roleresolution.GoneHorizon+time.Minute)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			refused := roleCopyExpiryKeyRefused(t, rig.database, event.ID, role)
			if tc.fits && refused {
				t.Fatalf("control: PostgreSQL refuses the key of an expiry record of a name of %d bytes, want it taken", len(role))
			}
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			if !refused {
				expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps)
				if comments := undeliveredComments(t, rig.database); len(comments) != 1 {
					t.Errorf("the role's last expiry wrote %d comments, want one", len(comments))
				}
			} else {
				expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
				passExpiries(t, outbox)
				if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
					t.Errorf("the notice recorded the expiries %+v, want it passed over", rows)
				}
				if lane := keptLane(t, rig.client, role); len(lane) != 1 {
					t.Errorf("the role's lane holds %d copies, want the one that expired and none kept again", len(lane))
				}
			}
			requireNextNoticeHandled(t, rig, outbox)
		})
	}

	for _, kind := range keptDeliveryKinds {
		t.Run("a "+kind.post+" to a name of 2640 bytes", func(t *testing.T) {
			rig := newRoleRig(t)
			role := incompressibleRole(t, 2640)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, queued)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			expire(t, rig.client, role, kept)
			passExpiries(t, outbox)
			if got, want := roleAttempts(t, rig.database, post), expiredAttempt(queued, role); !slices.Equal(got, []roleAttempt{want}) {
				t.Errorf("the attempts read %+v, want %+v, settled failed by the notice", got, want)
			}
			if recorded := keptRecordRoles(t, rig.database, false)[queued.envelope]; recorded != role && recorded != roleDigest(role) {
				t.Errorf("the record of the copy holds the role %.40q, want the whole role or its digest", recorded)
			}
			requireNextNoticeHandled(t, rig, outbox)
		})
	}
}

// roleCopyExpiryKeyRefused says whether PostgreSQL refuses the key of an outbox_role_copy_expiries
// row of event eventID's copy kept for role for an index entry longer than a btree entry holds
// (SQLSTATE 54000). It writes the row in a transaction that it rolls back.
func roleCopyExpiryKeyRefused(t *testing.T, database *store.Store, eventID int64, role string) bool {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe of the key of an expiry record: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
		values ($1, $2, 1, 1, 'probe', now(), now())
	`, eventID, role)
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == pgerrcode.ProgramLimitExceeded {
		return true
	}
	if err != nil {
		t.Fatalf("probe the key of an expiry record of a name of %d bytes: %v", len(role), err)
	}
	return false
}

// requireNextNoticeHandled keeps a mention for a role of an ordinary name, expires its copy and
// holds the next pass to settling it.
func requireNextNoticeHandled(t *testing.T, rig *roleRig, outbox *Outbox) {
	t.Helper()
	const role = "the-next-role"
	var issue string
	if err := rig.database.Pool.QueryRow(t.Context(), `select key from issues limit 1`).Scan(&issue); err != nil {
		t.Fatalf("read the rig's issue: %v", err)
	}
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment,
		ID: seedComment(t, rig.database, issue, model.Actor{Kind: "user", ID: "alice"}, "For the next role.", nil)}
	kept := keepDelivery(t, rig, role, post)
	seedRoleAttempts(t, rig.database, post, role, roleAttempt{
		attempt: 1, delivery: "aside", session: keptDeliveryKinds[0].unpinned, envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull,
	})
	expire(t, rig.client, role, kept)
	passExpiries(t, outbox)
	if attempts := roleAttempts(t, rig.database, post); len(attempts) != 1 || attempts[0].state != model.DeliveryStateFailed {
		t.Errorf("the next role's attempts read %+v, want the one its notice settled failed", attempts)
	}
}
