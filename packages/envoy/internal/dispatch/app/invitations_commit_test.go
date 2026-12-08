package app

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type signInRevoker struct {
	calls  int
	revoke func(context.Context, string) error
}

func (r *signInRevoker) Revoke(ctx context.Context, token string) error {
	r.calls++
	if r.revoke != nil {
		return r.revoke(ctx, token)
	}
	return nil
}

// A withdrawal refuses the sign-in without retiring the token the earlier sign-in still holds.
func TestRefusedInvitedSignInKeepsItsExistingPlainToken(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const email = "former@outside.example"
	if _, err := database.Pool.Exec(ctx, `insert into people(email, refresh_token, confirmed_at, sub) values ($1, 'old-plain-token', now(), 'old-subject')`, email); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NewPgSessionStore(database.Pool).EnsureSession(ctx, email); err != nil {
		t.Fatal(err)
	}
	revoker := &signInRevoker{}
	people := store.NewPgPeopleStore(database.Pool, invitationsSigningKey, revoker)
	before := signInRow(t, database.Pool, email)
	err := NewInvitations(database.Pool, access.NoBucket(), people).SignIn(ctx, email, "new-subject", "new-refresh-token")
	if !errors.Is(err, identity.ErrNotInvited) {
		t.Fatalf("SignIn = %v, want ErrNotInvited", err)
	}
	after := signInRow(t, database.Pool, email)
	if after != before {
		t.Errorf("refused sign-in changed the people row: before %q, after %q", before, after)
	}
	if revoker.calls != 0 {
		t.Errorf("refused sign-in revoked the old token %d times, want none", revoker.calls)
	}
}

// A refused bucket rolls back the sign-in and leaves its earlier token usable and unchanged.
func TestBucketRefusedInvitedSignInKeepsItsExistingPlainToken(t *testing.T) {
	r := newInvitationBucketRig(t)
	if _, err := r.database.Pool.Exec(r.ctx, `update people set refresh_token = $1, confirmed_at = now(), sub = 'old-subject' where email = 'erin@example.com'`, "old-plain-token"); err != nil {
		t.Fatal(err)
	}
	r.exec(`insert into project_access (project_key, principal_kind, principal, added_by)
		values ('PRIV', 'person', 'erin@example.com', '{"kind":"user","id":"olga@example.com"}')`)
	if _, err := store.NewPgSessionStore(r.database.Pool).EnsureSession(r.ctx, erin); err != nil {
		t.Fatal(err)
	}
	revoker := &signInRevoker{}
	people := store.NewPgPeopleStore(r.database.Pool, invitationsSigningKey, revoker)
	before, tables := signInRow(t, r.database.Pool, erin), r.tables()
	if err := NewInvitations(r.database.Pool, r.refused, people).SignIn(r.ctx, erin, "new-subject", "new-refresh-token"); !errors.Is(err, access.ErrBucketUnavailable) {
		t.Fatalf("SignIn = %v, want ErrBucketUnavailable", err)
	}
	if after := signInRow(t, r.database.Pool, erin); after != before {
		t.Errorf("bucket-refused sign-in changed the people row: before %q, after %q", before, after)
	}
	if after := r.tables(); after != tables {
		t.Errorf("bucket-refused sign-in changed the access tables: before %q, after %q", tables, after)
	}
	if revoker.calls != 0 {
		t.Errorf("bucket-refused sign-in revoked the old token %d times, want none", revoker.calls)
	}
}

// Retirement sees the committed replacement and takes no issuer request under its row lock.
// A failed retirement is logged, but the committed sign-in still succeeds and keeps its token.
func TestInvitedSignInRetiresItsPlainTokenOnlyAfterCommit(t *testing.T) {
	// Not parallel: logtest.SetDefault captures retirement failures.
	for _, fails := range []bool{false, true} {
		name := "revoked"
		if fails {
			name = "issuer_refuses"
		}
		t.Run(name, func(t *testing.T) {
			ctx := store.WithTransactionTracking(t.Context())
			database := storetest.Open(t)
			const email = "registered@outside.example"
			if _, err := database.Pool.Exec(ctx, `insert into people(email, refresh_token, confirmed_at, sub, registered_at)
				values ($1, 'old-plain-token', now(), 'same-subject', now())`, email); err != nil {
				t.Fatal(err)
			}
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			var sent []string
			revoker := &signInRevoker{revoke: func(ctx context.Context, token string) error {
				sent = append(sent, token)
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					var stored string
					return tx.QueryRow(ctx, `select refresh_token from people where email = $1 for update nowait`, email).Scan(&stored)
				}); err != nil {
					t.Errorf("retirement ran while the sign-in held its row lock: %v", err)
				}
				people := store.NewPgPeopleStore(database.Pool, invitationsSigningKey, nil)
				membership, found, err := people.Membership(ctx, email)
				if err != nil || !found || membership.RefreshToken != "new-refresh-token" || !membership.InvitedSignIn || !membership.Confirmed {
					t.Errorf("at retirement: membership %+v, found %t, error %v; want the committed invited sign-in with its new token", membership, found, err)
				}
				if fails {
					return errors.New("the test issuer refused retirement")
				}
				return nil
			}}
			people := store.NewPgPeopleStore(database.Pool, invitationsSigningKey, revoker)
			invitations := NewInvitations(database.Pool, access.NoBucket(), people)
			if err := invitations.SignIn(ctx, email, "same-subject", "new-refresh-token"); err != nil {
				t.Fatalf("SignIn = %v, want the committed sign-in to succeed", err)
			}
			if got, found, err := people.Membership(ctx, email); err != nil || !found || got.RefreshToken != "new-refresh-token" || !got.Confirmed {
				t.Fatalf("after retirement: membership %+v, found %t, error %v; want the new token kept and confirmed", got, found, err)
			}
			if err := invitations.SignIn(ctx, email, "same-subject", "next-refresh-token"); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(sent, []string{"old-plain-token"}) {
				t.Errorf("issuer received %q, want only the replaced plaintext token and no sealed value", sent)
			}
			out := logs.String()
			if failed := strings.Contains(out, "level=ERROR") && strings.Contains(out, "email="+email); failed != fails {
				t.Errorf("retirement failure logged %t, want %t:\n%s", failed, fails, out)
			}
			for _, token := range []string{"old-plain-token", "new-refresh-token", "next-refresh-token"} {
				if strings.Contains(out, token) {
					t.Error("the retirement log contains a refresh token")
				}
			}
		})
	}
}

// signInWarnings observes a warning at the moment it is logged, not after SignIn returns.
type signInWarnings struct {
	logtest.Recorder
	observe func(context.Context, slog.Record)
}

func (h *signInWarnings) Handle(ctx context.Context, record slog.Record) error {
	if record.Level == slog.LevelWarn {
		h.observe(ctx, record)
	}
	return h.Recorder.Handle(ctx, record)
}

// A deferred constraint refuses the commit after the subject and generation writes succeeded.
// Neither sign-in path may log that it ended sessions until another connection sees the commit.
func TestSubjectChangeWarnsOnlyAfterTheSignInCommits(t *testing.T) {
	// Not parallel: logtest.SetDefault observes the session-revocation warning.
	for _, invited := range []bool{false, true} {
		name := "workspace"
		if invited {
			name = "invited"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			database := storetest.Open(t)
			people := store.NewPgPeopleStore(database.Pool, invitationsSigningKey, nil)
			const email = "account@outside.example"
			if err := people.SignInSubject(ctx, email, "old-subject", "old-refresh-token"); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update people set registered_at = now() where email = $1`, email); err != nil {
				t.Fatal(err)
			}
			sessions := store.NewPgSessionStore(database.Pool)
			generation, err := sessions.EnsureSession(ctx, email)
			if err != nil {
				t.Fatal(err)
			}
			var warnedAt []int64
			handler := &signInWarnings{observe: func(ctx context.Context, record slog.Record) {
				var person string
				record.Attrs(func(attr slog.Attr) bool {
					if attr.Key == "email" {
						person = attr.Value.String()
					}
					return true
				})
				if person != email {
					return
				}
				got, found, err := sessions.CurrentSessionGeneration(ctx, email)
				if err != nil || !found {
					t.Errorf("read generation at the warning: found %t, error %v", found, err)
				}
				warnedAt = append(warnedAt, got)
			}}
			logtest.SetDefault(t, handler)
			if _, err := database.Pool.Exec(ctx, `
				create function refuse_sign_in_commit() returns trigger language plpgsql as $$
				begin raise exception 'the test refuses the sign-in commit'; end $$;
				create constraint trigger refuse_sign_in_commit after insert or update on user_sessions
				deferrable initially deferred for each row execute function refuse_sign_in_commit();
			`); err != nil {
				t.Fatal(err)
			}
			signIn := people.SignInSubject
			if invited {
				signIn = NewInvitations(database.Pool, access.NoBucket(), people).SignIn
			}
			before := signInRow(t, database.Pool, email)
			if err := signIn(ctx, email, "new-subject", "new-refresh-token"); err == nil || !strings.Contains(err.Error(), "the test refuses the sign-in commit") {
				t.Fatalf("SignIn = %v, want the deferred commit failure", err)
			}
			if after := signInRow(t, database.Pool, email); after != before {
				t.Errorf("failed commit changed the row: before %q, after %q", before, after)
			}
			if len(warnedAt) != 0 {
				t.Errorf("failed commit logged %d successful session-revocation warnings at generations %v, want none", len(warnedAt), warnedAt)
			}
			warnedAt = nil
			if _, err := database.Pool.Exec(ctx, `drop trigger refuse_sign_in_commit on user_sessions`); err != nil {
				t.Fatal(err)
			}
			if err := signIn(ctx, email, "new-subject", "new-refresh-token"); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(warnedAt, []int64{generation + 1}) {
				t.Errorf("successful sign-in warned at generations %v, want one warning after generation %d committed", warnedAt, generation+1)
			}
		})
	}
}
