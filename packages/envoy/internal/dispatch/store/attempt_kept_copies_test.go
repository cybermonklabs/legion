package store

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const keptEnvelope = "00000000000000000000000000000e0f"

const olderKeepsEnd = `
	insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed, cause, delivery_mode, keep_for)
	values ('` + keptEnvelope + `', $2, 'comment', $1, $3, nullif($4::text, ''), nullif($5::text, ''), nullif($6::text, ''))
	on conflict (envelope_id, role, post_kind, post_id) do update
	set forward_unconfirmed = kept_delivery_expiries.forward_unconfirmed or excluded.forward_unconfirmed,
		cause = coalesce(kept_delivery_expiries.cause, excluded.cause),
		delivery_mode = case when kept_delivery_expiries.cause is null then excluded.delivery_mode else kept_delivery_expiries.delivery_mode end,
		keep_for = coalesce(kept_delivery_expiries.keep_for, excluded.keep_for)`

const newerKeepsEnd = `
	update comment_deliveries
	set send_ended_envelopes = coalesce(send_ended_envelopes, '{}') || jsonb_build_object('` + keptEnvelope + `',
		kept_copy_ended(send_ended_envelopes -> '` + keptEnvelope + `', $3, nullif($4::text, ''), nullif($5::text, ''), nullif($6::text, '')))
	where comment_id = $1 and target = 'role:' || $2`

const olderKeepsForward = `
	insert into kept_delivery_forwards (envelope_id, role, post_kind, post_id, session_id) values ('` + keptEnvelope + `', $2, 'comment', $1, $3)
	on conflict (envelope_id, role, post_kind, post_id) do nothing`

const newerKeepsForward = `
	update comment_deliveries
	set send_ended_envelopes = coalesce(send_ended_envelopes, '{}') || jsonb_build_object('` + keptEnvelope + `',
		kept_copy_forwarded(send_ended_envelopes -> '` + keptEnvelope + `', $3))
	where comment_id = $1 and target = 'role:' || $2`

type keptNotice struct {
	Session, Cause, Mode, KeepFor string
	Unconfirmed                   bool
}

type keptRole struct{ name, heldAs string }

func keptRoles(t *testing.T) map[string]keptRole {
	t.Helper()
	random := make([]byte, 1325)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	long := hex.EncodeToString(random)
	digest := sha256.Sum256([]byte(long))
	return map[string]keptRole{"a role": {"crew", "crew"}, "a role too long for the key": {long, "role-digest." + hex.EncodeToString(digest[:])}}
}

func (w oneRowWorld) keepNotice(t *testing.T, older bool, comment string, role keptRole, notice keptNotice) {
	t.Helper()
	end, forward, to, by := newerKeepsEnd, newerKeepsForward, role.name, "this build"
	if older {
		end, forward, to, by = olderKeepsEnd, olderKeepsForward, role.heldAs, "the build before"
	}
	if notice.Session != "" {
		oneRowExec(t, w.database.Pool, by+" records the forward", forward, comment, to, notice.Session)
		return
	}
	oneRowExec(t, w.database.Pool, by+" records the end", end, comment, to, notice.Unconfirmed, notice.Cause, notice.Mode, notice.KeepFor)
}

type keptEntry struct {
	Unconfirmed *bool  `json:"forward_unconfirmed"`
	Cause       string `json:"cause"`
	Mode        string `json:"delivery_mode"`
	KeepFor     string `json:"keep_for"`
	Session     string `json:"session_id"`
}

type keptRows struct{ Ends, Forwards []string }

func (e keptEntry) rows(role string) (rows keptRows) {
	if e.Unconfirmed != nil {
		rows.Ends = []string{fmt.Sprintf("%s %t %s %s %s", role, *e.Unconfirmed, cmp.Or(e.Cause, "-"), cmp.Or(e.Mode, "-"), cmp.Or(e.KeepFor, "-"))}
	}
	if e.Session != "" {
		rows.Forwards = []string{role + " " + e.Session}
	}
	return rows
}

func textsOf(t *testing.T, q Queryer, statement, comment string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), statement, comment)
	if err != nil {
		t.Fatal(err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return texts
}

func requireOnEachAttempt(t *testing.T, q Queryer, when, comment string, want keptEntry) {
	t.Helper()
	held := textsOf(t, q, `select coalesce((send_ended_envelopes -> '`+keptEnvelope+`')::text, '{}') from comment_deliveries where comment_id = $1 order by attempt`, comment)
	if len(held) != 2 {
		t.Fatalf("%s: the post has the attempts %q, want two", when, held)
	}
	for n, entry := range held {
		var got keptEntry
		if err := json.Unmarshal([]byte(entry), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			stated, _ := json.Marshal(want)
			t.Errorf("%s: attempt %d says %s of the copy, want %s", when, n+1, entry, stated)
		}
	}
}

func requireKeptCopy(t *testing.T, q Queryer, when, comment string, role keptRole, want keptEntry) {
	t.Helper()
	requireOnEachAttempt(t, q, when, comment, want)
	got := keptRows{
		Ends: textsOf(t, q, `select concat_ws(' ', role, forward_unconfirmed::text, coalesce(cause, '-'), coalesce(delivery_mode, '-'), coalesce(keep_for, '-'))
			from kept_delivery_expiries where post_id = $1 and envelope_id = '`+keptEnvelope+`'`, comment),
		Forwards: textsOf(t, q, `select role || ' ' || session_id from kept_delivery_forwards where post_id = $1 and envelope_id = '`+keptEnvelope+`'`, comment),
	}
	if rows := want.rows(role.heldAs); !slices.Equal(got.Ends, rows.Ends) || !slices.Equal(got.Forwards, rows.Forwards) {
		t.Errorf("%s: the old tables hold %q, want %q", when, got, rows)
	}
}

func twoAttemptsOf(t *testing.T, q interface {
	Queryer
	oneRowWriter
}, role keptRole) (comment string) {
	t.Helper()
	comment = attemptWithoutKey(t, q, "role:"+role.name)
	oneRowExec(t, q, "write the second attempt", `insert into comment_deliveries (comment_id, target, attempt, delivery, state)
		values ($1, $2, 2, 'aside', 'queued')`, comment, "role:"+role.name)
	return comment
}

func TestAttemptInOneRowKeepsWhatTheListenerSaidOfACopy(t *testing.T) {
	t.Parallel()
	w := openOneRow(t)
	pool := w.database.Pool
	ended := keptNotice{Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s"}
	confirmed, unconfirmed := false, true
	cases := []struct {
		name    string
		notices []keptNotice
		want    keptEntry
	}{
		{"an end", []keptNotice{ended}, keptEntry{Unconfirmed: &confirmed, Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s"}},
		{"an end, and the same one with other words", []keptNotice{ended, {Unconfirmed: true, Cause: "expired", Mode: "aside", KeepFor: "3h0m0s"}},
			keptEntry{Unconfirmed: &unconfirmed, Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s"}},
		{"an end without a cause, and the same one with it", []keptNotice{{Unconfirmed: true}, ended},
			keptEntry{Unconfirmed: &unconfirmed, Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s"}},
		{"a forward", []keptNotice{{Session: "ses_first"}}, keptEntry{Session: "ses_first"}},
		{"a forward, and the same one to another session", []keptNotice{{Session: "ses_first"}, {Session: "ses_second"}}, keptEntry{Session: "ses_first"}},
		{"an end, and then a forward", []keptNotice{ended, {Session: "ses_first"}},
			keptEntry{Unconfirmed: &confirmed, Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s", Session: "ses_first"}},
		{"a forward, and then an end", []keptNotice{{Session: "ses_first"}, ended},
			keptEntry{Unconfirmed: &confirmed, Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s", Session: "ses_first"}},
	}
	for of, role := range keptRoles(t) {
		for _, tc := range cases {
			t.Run(tc.name+" of "+of, func(t *testing.T) {
				for _, writers := range []struct {
					name  string
					older [2]bool
				}{
					{"from the build before", [2]bool{true, true}},
					{"from this build", [2]bool{false, false}},
					{"from the build before and then from this one", [2]bool{true, false}},
					{"from this build and then from the one before", [2]bool{false, true}},
				} {
					for _, stored := range []bool{true, false} {
						when := fmt.Sprintf("%s, with the envelope stored before it %t", writers.name, stored)
						comment := twoAttemptsOf(t, pool, role)
						store := func() {
							oneRowExec(t, pool, "store the envelope", `update comment_deliveries set envelope_id = $2, state = 'queued' where comment_id = $1`, comment, keptEnvelope)
						}
						if stored {
							store()
						}
						for n, notice := range tc.notices {
							w.keepNotice(t, writers.older[n], comment, role, notice)
						}
						if !stored {
							store()
						}
						requireKeptCopy(t, pool, when, comment, role, tc.want)
					}
				}
			})
		}
	}
}

func TestAttemptInOneRowLeavesTheKeptCopiesOfAnotherRoleAndPost(t *testing.T) {
	t.Parallel()
	w := openOneRow(t)
	crew, deck := keptRole{"crew", "crew"}, keptRole{"deck", "deck"}
	for name, older := range map[string]bool{"the build before": true, "this build": false} {
		t.Run(name, func(t *testing.T) {
			comment, other := twoAttemptsOf(t, w.database.Pool, crew), twoAttemptsOf(t, w.database.Pool, crew)
			oneRowExec(t, w.database.Pool, "address the post to a second role", `insert into comment_deliveries (comment_id, target, attempt, delivery, state)
				values ($1, 'role:deck', 1, 'aside', 'queued')`, comment)
			w.keepNotice(t, older, comment, deck, keptNotice{Unconfirmed: true, Cause: "expired"})
			w.keepNotice(t, older, comment, deck, keptNotice{Session: "ses_deck"})
			requireKeptCopy(t, w.database.Pool, "the other post", other, crew, keptEntry{})
			var of string
			if err := w.database.Pool.QueryRow(t.Context(), `select string_agg(target || ' ' || attempt, ', ') from comment_deliveries
				where comment_id = $1 and send_ended_envelopes is not null`, comment).Scan(&of); err != nil {
				t.Fatal(err)
			}
			if of != "role:deck 1" {
				t.Errorf("the copy for role:deck stands on the attempts %s", of)
			}
		})
	}
}

// TestAttemptInOneRowOutlivesThePruneOfAKeptCopy: the build before prunes its two tables without the lock of an attempt, so a
// trigger that took a delete along would wait for attempts in the order of the pruned rows.
func TestAttemptInOneRowOutlivesThePruneOfAKeptCopy(t *testing.T) {
	t.Parallel()
	w := openOneRow(t)
	pool, crew, confirmed := w.database.Pool, keptRole{"crew", "crew"}, false
	comment := twoAttemptsOf(t, pool, crew)
	w.keepNotice(t, true, comment, crew, keptNotice{Cause: "expired", KeepFor: "2h0m0s"})
	w.keepNotice(t, true, comment, crew, keptNotice{Session: "ses_first"})
	holder, _ := w.begin(t)
	oneRowExec(t, holder, "hold the attempts", `select from comment_deliveries where comment_id = $1 for update`, comment)
	prune, _ := w.begin(t)
	oneRowExec(t, prune, "wait for no lock", `set local lock_timeout = '1s'`)
	for _, table := range []string{"kept_delivery_expiries", "kept_delivery_forwards"} {
		if pruned := oneRowExec(t, prune, "prune "+table, `delete from `+table+` where post_id = $1`, comment); pruned != 1 {
			t.Errorf("the prune deleted %d rows of %s, want 1", pruned, table)
		}
	}
	oneRowCommit(t, prune)
	oneRowCommit(t, holder)
	requireOnEachAttempt(t, pool, "after the prune", comment, keptEntry{Unconfirmed: &confirmed, Cause: "expired", KeepFor: "2h0m0s", Session: "ses_first"})
}

func TestAttemptSendsCopyTakesWhatTheListenerSaidOfACopy(t *testing.T) {
	t.Parallel()
	w := openOneRow(t)
	pool := w.database.Pool
	roles := keptRoles(t)
	crew, long := roles["a role"], roles["a role too long for the key"]
	confirmed, unconfirmed := false, true
	type stored struct {
		when, comment string
		want          keptEntry
	}
	var rows []stored
	w.beforeTheColumns(t, func(tx pgx.Tx) {
		end := func(comment, role, kind, age string, notice keptNotice) {
			t.Helper()
			oneRowExec(t, tx, "store the end", `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, recorded_at, forward_unconfirmed, cause, delivery_mode, keep_for)
				values ($1, $2, $3, $4, now() - $5::interval, $6, nullif($7, ''), nullif($8, ''), nullif($9, ''))`,
				keptEnvelope, role, kind, comment, age, notice.Unconfirmed, notice.Cause, notice.Mode, notice.KeepFor)
		}
		forward := func(comment, role, kind, age, session string) {
			t.Helper()
			oneRowExec(t, tx, "store the forward", `insert into kept_delivery_forwards (envelope_id, role, post_kind, post_id, recorded_at, session_id)
				values ($1, $2, $3, $4, now() - $5::interval, $6)`, keptEnvelope, role, kind, comment, age, session)
		}
		for _, role := range []keptRole{crew, long} {
			comment := twoAttemptsOf(t, tx, role)
			end(comment, role.heldAs, "comment", "1 hour", keptNotice{Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s"})
			forward(comment, role.heldAs, "comment", "1 minute", "ses_late")
			rows = append(rows, stored{"an end and a forward of " + role.heldAs, comment,
				keptEntry{Unconfirmed: &confirmed, Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s", Session: "ses_late"}})
		}
		pair := twoAttemptsOf(t, tx, crew)
		end(pair, crew.heldAs, "message", "3 hours", keptNotice{Unconfirmed: true, KeepFor: "2h0m0s"})
		end(pair, crew.heldAs, "comment", "2 hours", keptNotice{Cause: "delivery_mode", Mode: "steer", KeepFor: "3h0m0s"})
		forward(pair, crew.heldAs, "message", "3 hours", "ses_first")
		forward(pair, crew.heldAs, "comment", "2 hours", "ses_second")
		rows = append(rows, stored{"two rows of two kinds", pair,
			keptEntry{Unconfirmed: &unconfirmed, Cause: "delivery_mode", Mode: "steer", KeepFor: "2h0m0s", Session: "ses_first"}})
	})
	older := func() []string {
		t.Helper()
		return answersOf(t, pool, `select k.ctid, k.xmin, k::text from kept_delivery_expiries k union all select f.ctid, f.xmin, f::text from kept_delivery_forwards f order by 3`)
	}
	before := older()
	copied, err := CopyAttemptSends(t.Context(), pool)
	requireCopied(t, "the first run", copied, err, AttemptSends{Ended: 6, Forwarded: 6})
	for _, row := range rows {
		requireOnEachAttempt(t, pool, row.when, row.comment, row.want)
	}
	if after := older(); !slices.Equal(after, before) {
		t.Errorf("the copy changed the old rows from %q to %q", before, after)
	}
	copied, err = CopyAttemptSends(t.Context(), pool)
	requireCopied(t, "a second run", copied, err, AttemptSends{})
}
