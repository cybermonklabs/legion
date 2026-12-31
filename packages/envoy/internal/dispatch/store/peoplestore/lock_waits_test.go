package peoplestore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each write of a person's people row waits for the row past the role's default statement_timeout
// (lockPersonRow, lockStaleRequestRow, store.ExecLockWait): an owner write holds the person it names
// for share (access.OwnerAllowed) through its whole transaction, and a sign-in, a confirmation, an
// end of a sign-in, a boot's retirement of a refresh token stored in plain text, or Record's or
// RecordRequest's write for a person whose last request is an hour old or more waits behind it.
// RecordRequest's caller ends the wait at 10 s (identityReadTimeout), and the role's default must
// not end it first. The role's default is storetest.LockWaitRoleDefault, on a store of one
// connection opened after it, and each row calls its writer once with no lock held before the timed
// call, so none of the writer's statements is prepared cold under that default
// (storetest.RequireLockWaitsPastTheRolesDefault says why). A holder on a pool of its own takes the
// row for share; the writer, called on the store's API, queues behind it, the holder keeps it
// storetest.LockWaitPastTheDefault longer and commits, and the writer answers nil with its write
// stored.
//
//nolint:paralleltest // every statement of each row runs under the 200 ms role default it gives its database (storetest.SetRoleDefault), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestThePeopleRowWritersWaitPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	holders := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	_, flow := revokingPool(t)
	people := NewPgPeopleStore(storetest.SingleConnection(t, database).Pool, testSigningKey(), flow)
	const subject = "subject-of-the-writes"
	signedIn := func(t *testing.T, email string) {
		t.Helper()
		if err := people.SignInSubject(ctx, email, subject, "signed-in-"+email, ""); err != nil {
			t.Fatalf("sign %s in before the write: %v", email, err)
		}
	}
	holdsToken := func(t *testing.T, email, token string) {
		t.Helper()
		membership, found, err := people.Membership(ctx, email)
		if err != nil || !found || membership.RefreshToken != token {
			t.Fatalf("membership after the write = %#v found=%t err=%v, want the refresh token %q stored", membership, found, err, token)
		}
	}
	holdsNone := func(t *testing.T, email, _ string) {
		t.Helper()
		if stored := storedRefreshToken(t, database, email); stored != nil {
			t.Fatalf("the row holds a refresh token after the write, want it forgotten")
		}
	}
	stale := func(t *testing.T, email string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into people (email, last_request_at) values ($1, now() - interval '2 hours')
			on conflict (email) do update set last_request_at = excluded.last_request_at
		`, email); err != nil {
			t.Fatalf("record a last request two hours old for %s: %v", email, err)
		}
	}
	requestRecorded := func(t *testing.T, email, _ string) {
		t.Helper()
		var fresh bool
		if err := database.Pool.QueryRow(ctx, `select last_request_at > now() - interval '1 hour' from people where email = $1`, email).Scan(&fresh); err != nil || !fresh {
			t.Fatalf("the row's last request is within the hour: %t (%v), want the write's record of it", fresh, err)
		}
	}
	for _, row := range []struct {
		name   string
		ready  func(t *testing.T, email string)
		write  func(ctx context.Context, email, token string) error
		stored func(t *testing.T, email, token string)
	}{
		{name: "a sign-in (SignIn)", write: func(ctx context.Context, email, token string) error {
			return people.SignIn(ctx, email, token, "")
		}, stored: holdsToken},
		{name: "a domain sign-in (SignInSubject)", write: func(ctx context.Context, email, token string) error {
			return people.SignInSubject(ctx, email, subject, token, "")
		}, stored: holdsToken},
		{name: "the end of a judged sign-in (EndJudged)", ready: signedIn, write: func(ctx context.Context, email, _ string) error {
			judged, _, err := people.Membership(ctx, email)
			if err != nil {
				return err
			}
			ended, err := people.EndJudged(ctx, email, judged)
			if err == nil && !ended {
				return errors.New("EndJudged answered that the row holds another sign-in than the one just read")
			}
			return err
		}, stored: holdsNone},
		{name: "a confirmation (ConfirmJudged)", ready: signedIn, write: func(ctx context.Context, email, token string) error {
			judged, _, err := people.Membership(ctx, email)
			if err != nil {
				return err
			}
			confirmed, err := people.ConfirmJudged(ctx, email, judged, token)
			if err == nil && !confirmed {
				return errors.New("ConfirmJudged answered that the row holds another sign-in than the one just read")
			}
			return err
		}, stored: holdsToken},
		{name: "an end of a sign-in (End)", ready: signedIn, write: func(ctx context.Context, email, _ string) error {
			return people.End(ctx, email)
		}, stored: holdsNone},
		{name: "a boot's retirement of a plain refresh token (RetirePlainRefreshTokens)", ready: func(t *testing.T, email string) {
			storePlainRefreshToken(t, database, email, "plain-"+randomDatabaseSuffix(t))
		}, write: func(ctx context.Context, _, _ string) error {
			retired, failed, err := people.RetirePlainRefreshTokens(ctx, nil)
			if err == nil && (retired != 1 || failed != 0) {
				return fmt.Errorf("RetirePlainRefreshTokens retired %d and failed %d, want the one plain token retired", retired, failed)
			}
			return err
		}, stored: holdsNone},
		{name: "a request's record of its person (Record)", ready: stale, write: func(ctx context.Context, email, _ string) error {
			return people.Record(ctx, email)
		}, stored: requestRecorded},
		{name: "a cookie request's record of its last request (RecordRequest)", ready: stale, write: func(ctx context.Context, email, _ string) error {
			return people.RecordRequest(ctx, email)
		}, stored: requestRecorded},
	} {
		t.Run(row.name, func(t *testing.T) {
			email := "writer-" + randomDatabaseSuffix(t) + "@d.example"
			if row.ready != nil {
				row.ready(t, email)
			}
			if err := row.write(ctx, email, "warm-"+randomDatabaseSuffix(t)); err != nil {
				t.Fatalf("the write with no lock held: %v", err)
			}
			if row.ready != nil {
				row.ready(t, email)
			}
			holder, err := holders.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the owner write that holds the person's row: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			var kind *string
			if err := holder.QueryRow(ctx, `select member_kind from people where email = $1 for share`, email).Scan(&kind); err != nil {
				t.Fatalf("hold the person's row for share: %v", err)
			}
			token := "timed-" + randomDatabaseSuffix(t)
			written := make(chan error, 1)
			go func() { written <- row.write(ctx, email, token) }()
			testwait.Until(t, "the write to queue behind the held row", func() (string, bool) {
				select {
				case err := <-written:
					t.Fatalf("the write answered %v before it queued behind the held row", err)
				default:
				}
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("%d backends queued behind the holder", waiting), waiting >= 1
			})
			storetest.HoldPastTheDefault(t)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the person's row go: %v", err)
			}
			if err := testwait.Receive(t, "the write to answer once the row was let go", written); err != nil {
				t.Fatalf("the write answered %v after waiting %s past the role's default of %s, want nil: it waits for the person's row as a lock wait",
					err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
			}
			row.stored(t, email, token)
		})
	}
}

// A write that creates a person's row (SignIn, SignInSubject, and Record, which a dev sign-in and a
// header request call) waits past the role's default statement_timeout behind a first passkey
// sign-in of that address (access.PrepareInvitedMember): that sign-in takes the address's passkey
// lock (store.LockPasskeyAddress) and creates the person's row, which it holds uncommitted through
// its whole transaction, whose link lock waits past the default. The holder, on a pool of its own,
// takes that lock and inserts the row as a restricted member, as that sign-in does; the write,
// called on the store's API, queues behind it, the holder keeps it storetest.LockWaitPastTheDefault
// longer and commits, and the write answers nil with its work stored: a sign-in's refresh token, or
// Record's request, the restricted kind kept. Each row first makes its writes for other addresses
// with no lock held, so the statements each write sends through its lock wait are not prepared cold
// under that default.
//
//nolint:paralleltest // every statement of each row runs under the 200 ms role default it gives its database (storetest.SetRoleDefault), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestTheWritesThatCreateAPersonWaitPastTheRolesDefaultBehindAFirstPasskeySignIn(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	holders := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	_, flow := revokingPool(t)
	people := NewPgPeopleStore(storetest.SingleConnection(t, database).Pool, testSigningKey(), flow)
	holdsToken := func(t *testing.T, email, token string) {
		t.Helper()
		membership, found, err := people.Membership(ctx, email)
		if err != nil || !found || membership.RefreshToken != token {
			t.Fatalf("membership after the sign-in = %#v found=%t err=%v, want the refresh token %q stored", membership, found, err, token)
		}
	}
	keptAndRecorded := func(t *testing.T, email, _ string) {
		t.Helper()
		var kind string
		var fresh bool
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(member_kind::text, ''), coalesce(last_request_at > now() - interval '1 hour', false)
			from people where email = $1
		`, email).Scan(&kind, &fresh); err != nil || kind != "restricted" || !fresh {
			t.Fatalf("the row after the record holds member kind %q and a last request within the hour %t (%v), want the first passkey sign-in's restricted kind kept and the request recorded", kind, fresh, err)
		}
	}
	for _, row := range []struct {
		name   string
		write  func(ctx context.Context, email, token string) error
		warm   func(t *testing.T)
		stored func(t *testing.T, email, token string)
	}{
		{name: "a sign-in (SignIn)", write: func(ctx context.Context, email, token string) error {
			return people.SignIn(ctx, email, token, "")
		}, stored: holdsToken},
		{name: "a domain sign-in (SignInSubject)", write: func(ctx context.Context, email, token string) error {
			return people.SignInSubject(ctx, email, "subject-of-the-sign-in", token, "")
		}, stored: holdsToken},
		{name: "a record of a person (Record)", write: func(ctx context.Context, email, _ string) error {
			return people.Record(ctx, email)
		}, warm: func(t *testing.T) {
			t.Helper()
			email := "warm-" + randomDatabaseSuffix(t) + "@d.example"
			if err := people.Record(ctx, email); err != nil {
				t.Fatalf("the record of another new address with no lock held: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `update people set last_request_at = now() - interval '2 hours' where email = $1`, email); err != nil {
				t.Fatalf("age that address's last request: %v", err)
			}
			if err := people.Record(ctx, email); err != nil {
				t.Fatalf("the record of that address two hours later with no lock held: %v", err)
			}
		}, stored: keptAndRecorded},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.warm != nil {
				row.warm(t)
			} else if err := row.write(ctx, "warm-"+randomDatabaseSuffix(t)+"@d.example", "warm-"+randomDatabaseSuffix(t)); err != nil {
				t.Fatalf("the sign-in of another new address with no lock held: %v", err)
			}
			email := "invitee-" + randomDatabaseSuffix(t) + "@d.example"
			holder, err := holders.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the first passkey sign-in that holds the address: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if err := store.LockPasskeyAddress(ctx, holder, email); err != nil {
				t.Fatalf("take the address's passkey lock: %v", err)
			}
			if _, err := holder.Exec(ctx, `insert into people (email, member_kind) values ($1, 'restricted')`, email); err != nil {
				t.Fatalf("create the invited person's row: %v", err)
			}
			token := "timed-" + randomDatabaseSuffix(t)
			written := make(chan error, 1)
			go func() { written <- row.write(ctx, email, token) }()
			testwait.Until(t, "the write to queue behind the first passkey sign-in", func() (string, bool) {
				select {
				case err := <-written:
					t.Fatalf("the write answered %v before it queued behind the first passkey sign-in", err)
				default:
				}
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("%d backends queued behind the holder", waiting), waiting >= 1
			})
			storetest.HoldPastTheDefault(t)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit the first passkey sign-in: %v", err)
			}
			if err := testwait.Receive(t, "the write to answer once the first passkey sign-in committed", written); err != nil {
				t.Fatalf("the write answered %v after waiting %s past the role's default of %s behind a first passkey sign-in of its address, want nil: it waits for the address's passkey lock (store.LockPasskeyAddress) as a lock wait before it creates the person's row",
					err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
			}
			row.stored(t, email, token)
		})
	}
}

// Record reads whether its person has a row before it creates one (createPerson), so a sign-in can
// create the row and commit it between that read and the create, and a membership change can then
// hold it: a change of the person's member kind updates the row and, in the same transaction, waits
// for the sessions' owners lock (access.SetMemberKind). The create then finds a row that another
// transaction holds, and waits for it past the role's default statement_timeout, as a write of a
// stored person does. The holder, on a pool of its own, changes the committed row's member kind as
// that change does; createPerson, called as Record calls it once its read found no row, queues
// behind it, the holder keeps it storetest.LockWaitPastTheDefault longer and commits, and
// createPerson answers nil with the request recorded and the changed kind kept. It first creates a
// new address's row and then records that row two hours later, with no lock held, so none of
// createPerson's statements is prepared cold under that default.
//
//nolint:paralleltest // every statement runs under the 200 ms role default it gives its database (storetest.SetRoleDefault), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestACreateOfAPersonWaitsPastTheRolesDefaultForTheRowAMembershipChangeHolds(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	holders := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	people := NewPgPeopleStore(storetest.SingleConnection(t, database).Pool, testSigningKey(), nil)
	warm := "warm-" + randomDatabaseSuffix(t) + "@d.example"
	if err := people.createPerson(ctx, warm); err != nil {
		t.Fatalf("the create of another new address with no lock held: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update people set last_request_at = now() - interval '2 hours' where email = $1`, warm); err != nil {
		t.Fatalf("age that address's last request: %v", err)
	}
	if err := people.createPerson(ctx, warm); err != nil {
		t.Fatalf("the create of that address, stored two hours before, with no lock held: %v", err)
	}
	email := "changed-" + randomDatabaseSuffix(t) + "@d.example"
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'restricted')`, email); err != nil {
		t.Fatalf("commit the row a sign-in creates after the record's read: %v", err)
	}
	holder, err := holders.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the membership change that holds the person's row: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `update people set member_kind = 'full' where email = $1`, email); err != nil {
		t.Fatalf("change the person's member kind: %v", err)
	}
	created := make(chan error, 1)
	go func() { created <- people.createPerson(ctx, email) }()
	testwait.Until(t, "the create to queue behind the membership change", func() (string, bool) {
		select {
		case err := <-created:
			t.Fatalf("the create answered %v before it queued behind the membership change", err)
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d backends queued behind the holder", waiting), waiting >= 1
	})
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the membership change: %v", err)
	}
	if err := testwait.Receive(t, "the create to answer once the membership change committed", created); err != nil {
		t.Fatalf("the create answered %v after waiting %s past the role's default of %s behind a membership change of a row committed since the record's read, want nil: it waits for that row as a lock wait",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	var kind string
	var fresh bool
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(member_kind::text, ''), coalesce(last_request_at > now() - interval '1 hour', false)
		from people where email = $1
	`, email).Scan(&kind, &fresh); err != nil || kind != "full" || !fresh {
		t.Fatalf("the row after the create holds member kind %q and a last request within the hour %t (%v), want the membership change's full kind kept and the request recorded", kind, fresh, err)
	}
}
