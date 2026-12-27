package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const pullRequestIncompleteStampVersion = 20261226211207

// TestThePullRequestIncompleteStampMigration: after 20261226211207 and 20261226211209, this
// build's incomplete write stamps a row with its read and the release before's write, which names
// no stamp, clears a stamp where it changes the completeness, the event time, the head or the
// state, so no stamp stands beside an attribution another read wrote; an update of checked_at alone
// keeps it. The flip of a complete row of an at-risk source with no marker writes the stamp of the
// judgement it makes, with no id, on insert and on update, and caps the row's rule at 18, the
// release before's own; so does the release before's upsert of the credit a row this build proved
// holds, which names title and takes the marker. The trigger function still does all the
// whole-read function of 20261226211205 did: an update of the release before that changes the
// issue, the source, the completeness or the title clears the marker, and one that moves the head
// or the base clears the marker, the three key columns and attribution_history_decided; a row this
// build proved at rule 20 that such an update leaves complete with no marker reads incomplete at
// rule 18. The down file of 20261226211209 restores 20261226211207's function, under which a write
// that changes the issue takes the marker and stamps the judgement, and one that changes the title
// or checked_at alone keeps it; 20261226211207's down file then restores 20261226211205's, under
// which a write that changes the issue takes the marker, and one that changes the title or
// checked_at alone keeps it.
func TestThePullRequestIncompleteStampMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, pullRequestIncompleteStampVersion-1)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("store rows before the migration", `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('ACME-2', 'ACME', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			event_at, checked_at, attribution_rule, attribution_complete)
		values ('acme/widgets', 1, 'h1', 'main', 'open', 'ACME-1', 'title_body', now(), null, 14, false)`)
	if err := store.migrate(ctx, migrationsThrough(t, pullRequestHeadsWholeReadFactsVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", pullRequestHeadsWholeReadFactsVersion, err)
	}

	type stamp struct {
		complete, marked bool
		rule             int
		by, cause        *string
		at               *time.Time
	}
	read := func(number int) stamp {
		t.Helper()
		var got stamp
		if err := store.Pool.QueryRow(ctx, `
			select attribution_complete, attribution_whole_read_at is not null, attribution_rule,
				attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.complete, &got.marked, &got.rule, &got.by, &got.cause, &got.at); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		return got
	}
	text := func(value *string) string {
		if value == nil {
			return "<null>"
		}
		return *value
	}
	if got := read(1); got.by != nil || got.cause != nil || got.at != nil {
		t.Errorf("#1, stored incomplete before the migration, holds the stamp %s, %s, %v; want none: no read of this build left it",
			text(got.by), text(got.cause), got.at)
	}

	const releaseBeforeUpsert = `
		insert into pull_request_heads as stored (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at,
			head_before_sha, attribution_complete, facts_at)
		values ('acme/widgets', $1, $2, '', 'main', 'open', $3, $4, '', '', $5, null, 18, '', null, null, $6, null)
		on conflict (repo, number) do update set
			(head_sha, state, issue_key, event_at, checked_at, attribution_rule, attribution_complete) =
			(excluded.head_sha, excluded.state,
				case when excluded.attribution_complete then excluded.issue_key else stored.issue_key end,
				excluded.event_at, excluded.checked_at, excluded.attribution_rule, excluded.attribution_complete),
			facts_at = excluded.checked_at, title = excluded.title,
			attribution_source = case when excluded.attribution_complete then excluded.attribution_source else stored.attribution_source end`
	const thisBuildsIncompleteWrite = `
		insert into pull_request_heads as stored (repo, number, head_sha, base_ref, state, issue_key,
			attribution_source, event_at, checked_at, attribution_rule, attribution_complete,
			attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at)
		values ('acme/widgets', $1, $2, 'main', 'open', null, 'none', $3, null, 20, false, $4, $5, $6)
		on conflict (repo, number) do update set
			(head_sha, event_at, checked_at, attribution_complete, attribution_whole_read_at,
				attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at) =
			(excluded.head_sha, excluded.event_at, null, false, null,
				excluded.attribution_incomplete_by, excluded.attribution_incomplete_cause, excluded.attribution_incomplete_at)`
	const thisBuildsProvingWrite = `
		insert into pull_request_heads as stored (repo, number, head_sha, base_ref, state, issue_key,
			attribution_source, event_at, checked_at, attribution_rule, attribution_complete,
			attribution_whole_read_at, attribution_commit_trailer_keys, attribution_commit_keys,
			attribution_commit_keys_head, attribution_history_decided)
		values ('acme/widgets', $1, $2, $3, 'open', 'ACME-1', 'commit_message', $4, $4, 20, true, clock_timestamp(),
			'{ACME-1}', '{ACME-1}', $2, true)
		on conflict (repo, number) do update set
			(head_sha, base_ref, issue_key, attribution_source, event_at, checked_at, attribution_complete,
				attribution_whole_read_at, attribution_commit_trailer_keys, attribution_commit_keys,
				attribution_commit_keys_head, attribution_history_decided,
				attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at) =
			(excluded.head_sha, excluded.base_ref, excluded.issue_key, excluded.attribution_source, excluded.event_at,
				excluded.checked_at, true, greatest(clock_timestamp(), stored.attribution_whole_read_at + interval '1 microsecond'),
				excluded.attribution_commit_trailer_keys, excluded.attribution_commit_keys,
				excluded.attribution_commit_keys_head, true, null, null, null)`
	start := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	readAt := start.Add(time.Minute)
	stamped := func(t *testing.T, number int, why, by, cause string, at time.Time) {
		t.Helper()
		got := read(number)
		if got.complete || text(got.by) != by || text(got.cause) != cause || got.at == nil || !got.at.Equal(at) {
			t.Errorf("#%d after %s = complete %v, stamp %s, %s, %v; want incomplete, stamped %s, %s, %v",
				number, why, got.complete, text(got.by), text(got.cause), got.at, by, cause, at)
		}
	}
	unstamped := func(t *testing.T, number int, why string) {
		t.Helper()
		if got := read(number); got.by != nil || got.cause != nil || got.at != nil {
			t.Errorf("#%d after %s holds the stamp %s, %s, %v; want none", number, why, text(got.by), text(got.cause), got.at)
		}
	}

	t.Run("this build's incomplete write stamps the row, and the release before's write clears it", func(t *testing.T) {
		exec("this build's incomplete write", thisBuildsIncompleteWrite, 10, "h10", start, "read-a", "status 502", readAt)
		stamped(t, 10, "this build's incomplete write", "read-a", "status 502", readAt)
		exec("the release before stamps the row read", `
			update pull_request_heads set checked_at = $2, attribution_rule = 18 where repo = 'acme/widgets' and number = $1`,
			10, start.Add(2*time.Minute))
		stamped(t, 10, "the release before's stamp of checked_at alone", "read-a", "status 502", readAt)
		exec("the release before's incomplete write of a newer event", releaseBeforeUpsert, 10, "h10", nil, "none", start.Add(3*time.Minute), false)
		unstamped(t, 10, "the release before's incomplete write of a newer event")

		exec("this build's incomplete write again", thisBuildsIncompleteWrite, 11, "h11", start, "read-b", "status 500", readAt)
		exec("the release before moves the head", `
			update pull_request_heads set head_sha = 'h11b' where repo = 'acme/widgets' and number = $1`, 11)
		unstamped(t, 11, "the release before's move of the head")

		exec("this build's incomplete write of a third row", thisBuildsIncompleteWrite, 12, "h12", start, "read-c", "status 500", readAt)
		exec("the release before closes it", `
			update pull_request_heads set state = 'closed' where repo = 'acme/widgets' and number = $1`, 12)
		unstamped(t, 12, "the release before's close")

		exec("this build's incomplete write of a fourth row", thisBuildsIncompleteWrite, 13, "h13", start, "read-d", "status 500", readAt)
		exec("the release before completes it from a branch", releaseBeforeUpsert, 13, "h13", "ACME-1", "branch", start.Add(time.Minute), true)
		if got := read(13); !got.complete || got.by != nil || got.cause != nil || got.at != nil {
			t.Errorf("#13 after the release before's complete write of a branch credit = complete %v, stamp %s, %s, %v; want complete with no stamp",
				got.complete, text(got.by), text(got.cause), got.at)
		}
	})

	t.Run("this build's incomplete write over a stamped row writes its own stamp", func(t *testing.T) {
		exec("the first incomplete write", thisBuildsIncompleteWrite, 20, "h20", start, "read-a", "status 502", readAt)
		later := readAt.Add(time.Minute)
		exec("the second incomplete write", thisBuildsIncompleteWrite, 20, "h20", start.Add(time.Minute), "read-b", "status 500", later)
		stamped(t, 20, "the second incomplete write", "read-b", "status 500", later)
		exec("this build's proving write", thisBuildsProvingWrite, 20, "h20", "main", start.Add(2*time.Minute))
		if got := read(20); !got.complete || !got.marked {
			t.Errorf("#20 after this build's proving write = %+v, want it complete with its marker", got)
		}
		unstamped(t, 20, "this build's proving write")
	})

	t.Run("the flip of an unproven row writes the stamp of its judgement", func(t *testing.T) {
		exec("the release before inserts a complete row of an at-risk source", releaseBeforeUpsert, 30, "h30", "ACME-1", "title_body", start, true)
		got := read(30)
		if got.complete || got.by != nil || text(got.cause) != "judged before the whole commit-history read" || got.at == nil || got.rule != 18 {
			t.Errorf("#30 after the release before's complete insert = complete %v, rule %d, stamp %s, %s, %v; want incomplete at rule 18, "+
				"stamped with no id, %q, at the write", got.complete, got.rule, text(got.by), text(got.cause), got.at,
				"judged before the whole commit-history read")
		}
		exec("this build proves #31", thisBuildsProvingWrite, 31, "h31", "main", start)
		exec("the release before writes another credit over it", releaseBeforeUpsert, 31, "h31", "ACME-2", "commit_message", start.Add(time.Minute), true)
		got = read(31)
		if got.complete || got.marked || got.by != nil || text(got.cause) != "judged before the whole commit-history read" || got.at == nil || got.rule != 18 {
			t.Errorf("#31 after the release before's complete update = complete %v, marked %v, rule %d, stamp %s, %s, %v; want incomplete "+
				"with no marker at rule 18, stamped with no id, %q", got.complete, got.marked, got.rule, text(got.by), text(got.cause), got.at,
				"judged before the whole commit-history read")
		}
		exec("the release before writes a branch credit", releaseBeforeUpsert, 32, "h32", "ACME-1", "branch", start, true)
		if got := read(32); !got.complete || got.cause != nil {
			t.Errorf("#32 after the release before's branch credit = %+v, want it complete with no stamp: no history could change it", got)
		}
		exec("this build proves #33", thisBuildsProvingWrite, 33, "h33", "main", start)
		exec("the release before writes the credit #33 holds", releaseBeforeUpsert, 33, "h33", "ACME-1", "commit_message", start.Add(time.Minute), true)
		got = read(33)
		if got.complete || got.marked || got.by != nil || text(got.cause) != "judged before the whole commit-history read" || got.at == nil || got.rule != 18 {
			t.Errorf("#33 after the release before's upsert of the credit it holds = complete %v, marked %v, rule %d, stamp %s, %s, %v; "+
				"want incomplete with no marker at rule 18, stamped with no id, %q: the row holds no body the read behind that write met",
				got.complete, got.marked, got.rule, text(got.by), text(got.cause), got.at, "judged before the whole commit-history read")
		}
	})

	t.Run("the replaced trigger function keeps the marker's and the keys' rules", func(t *testing.T) {
		type keys struct {
			trailers, mentions []string
			head               *string
			decided            *bool
		}
		readKeys := func(number int) keys {
			t.Helper()
			var got keys
			if err := store.Pool.QueryRow(ctx, `
				select attribution_commit_trailer_keys, attribution_commit_keys, attribution_commit_keys_head, attribution_history_decided
				from pull_request_heads where repo = 'acme/widgets' and number = $1
			`, number).Scan(&got.trailers, &got.mentions, &got.head, &got.decided); err != nil {
				t.Fatalf("read the keys of #%d: %v", number, err)
			}
			return got
		}
		held := func(got keys, head string) bool {
			return slices.Equal(got.trailers, []string{"ACME-1"}) && slices.Equal(got.mentions, []string{"ACME-1"}) &&
				got.head != nil && *got.head == head && got.decided != nil && *got.decided
		}
		cleared := func(got keys) bool {
			return got.trailers == nil && got.mentions == nil && got.head == nil && got.decided == nil
		}
		for _, change := range []struct {
			number       int
			name, update string
			capped       bool
		}{
			{40, "the issue", `update pull_request_heads set issue_key = 'ACME-2' where repo = 'acme/widgets' and number = $1`, true},
			{41, "the source", `update pull_request_heads set attribution_source = 'title_body' where repo = 'acme/widgets' and number = $1`, true},
			{42, "the completeness", `update pull_request_heads set attribution_complete = false where repo = 'acme/widgets' and number = $1`, false},
			{43, "the title", `update pull_request_heads set title = 'the work' where repo = 'acme/widgets' and number = $1`, true},
		} {
			number := change.number
			exec("this build proves the row", thisBuildsProvingWrite, number, "k1", "main", start)
			exec("the release before changes "+change.name, change.update, number)
			got := read(number)
			if got.marked {
				t.Errorf("#%d after the release before changed %s holds its marker, want it cleared", number, change.name)
			}
			if change.capped && (got.complete || got.rule != 18) {
				t.Errorf("#%d after the release before changed %s = complete %v at rule %d, want incomplete at rule 18", number, change.name, got.complete, got.rule)
			}
			if got := readKeys(number); !held(got, "k1") {
				t.Errorf("#%d after the release before changed %s at the same head and base = %+v, want its keys kept", number, change.name, got)
			}
		}
		for _, change := range []struct {
			number       int
			name, update string
		}{
			{50, "the head", `update pull_request_heads set head_sha = 'k2' where repo = 'acme/widgets' and number = $1`},
			{51, "the base", `update pull_request_heads set base_ref = 'release' where repo = 'acme/widgets' and number = $1`},
		} {
			number := change.number
			exec("this build proves the row", thisBuildsProvingWrite, number, "k1", "main", start)
			exec("the release before moves "+change.name, change.update, number)
			if got := read(number); got.marked || got.complete || got.rule != 18 {
				t.Errorf("#%d after the release before moved %s = %+v, want it unproven at rule 18", number, change.name, got)
			}
			if got := readKeys(number); !cleared(got) {
				t.Errorf("#%d after the release before moved %s = %+v, want the three key columns and attribution_history_decided cleared",
					number, change.name, got)
			}
		}
	})

	t.Run("the functions the down files restore keep their rules", func(t *testing.T) {
		runDown := func(version int) {
			t.Helper()
			var down string
			for _, migration := range shippedMigrations(t) {
				if migration.Version == version {
					down = migration.Down
				}
			}
			if down == "" {
				t.Fatalf("the set holds no down file of %d", version)
			}
			for _, statement := range pgmigrate.Statements(down) {
				exec("run the down file", statement)
			}
		}
		runDown(pullRequestHeadsWholeReadFactsVersion)
		readProof := func(number int) (complete, marked bool, rule int) {
			t.Helper()
			if err := store.Pool.QueryRow(ctx, `
				select attribution_complete, attribution_whole_read_at is not null, attribution_rule
				from pull_request_heads where repo = 'acme/widgets' and number = $1
			`, number).Scan(&complete, &marked, &rule); err != nil {
				t.Fatalf("read #%d: %v", number, err)
			}
			return complete, marked, rule
		}
		prove := func(number int) {
			t.Helper()
			exec("this build proves the row", `
				insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
					event_at, checked_at, attribution_rule, attribution_complete, attribution_whole_read_at)
				values ('acme/widgets', $1, 'k1', 'main', 'open', 'ACME-1', 'commit_message', now(), now(), 20, true, clock_timestamp())`,
				number)
		}

		prove(60)
		exec("the release before changes the issue after 20261226211209's down file", `
			update pull_request_heads set issue_key = 'ACME-2' where repo = 'acme/widgets' and number = $1`, 60)
		if got := read(60); got.complete || got.marked || got.rule != 18 || got.by != nil ||
			text(got.cause) != "judged before the whole commit-history read" || got.at == nil {
			t.Errorf("#60 after 20261226211209's down file and an issue change = complete %v, marked %v, rule %d, stamp %s, %s, %v; "+
				"want incomplete with no marker at rule 18 stamped %q",
				got.complete, got.marked, got.rule, text(got.by), text(got.cause), got.at, "judged before the whole commit-history read")
		}
		for _, kept := range []struct {
			number      int
			name, write string
		}{
			{61, "the title", `update pull_request_heads set title = 'the work' where repo = 'acme/widgets' and number = $1`},
			{62, "checked_at alone", `update pull_request_heads set checked_at = now() where repo = 'acme/widgets' and number = $1`},
		} {
			prove(kept.number)
			exec("the release before changes "+kept.name+" after 20261226211209's down file", kept.write, kept.number)
			if got := read(kept.number); !got.complete || !got.marked || got.rule != 20 || got.cause != nil {
				t.Errorf("#%d after 20261226211209's down file and changing %s = complete %v, marked %v, rule %d, cause %s; "+
					"want complete with its marker at rule 20 and no stamp",
					kept.number, kept.name, got.complete, got.marked, got.rule, text(got.cause))
			}
		}

		runDown(pullRequestIncompleteStampVersion)
		for _, change := range []struct {
			number      int
			name, write string
			kept        bool
		}{
			{63, "the issue", `update pull_request_heads set issue_key = 'ACME-2' where repo = 'acme/widgets' and number = $1`, false},
			{64, "checked_at alone", `update pull_request_heads set checked_at = now() where repo = 'acme/widgets' and number = $1`, true},
			{65, "the title", `update pull_request_heads set title = 'the work' where repo = 'acme/widgets' and number = $1`, true},
		} {
			prove(change.number)
			exec("the release before changes "+change.name, change.write, change.number)
			complete, marked, rule := readProof(change.number)
			if change.kept && (!complete || !marked || rule != 20) {
				t.Errorf("#%d after the release before changed %s = complete %v, marked %v, rule %d; want it complete with its marker at rule 20",
					change.number, change.name, complete, marked, rule)
			}
			if !change.kept && (complete || marked || rule != 18) {
				t.Errorf("#%d after the release before changed %s = complete %v, marked %v, rule %d; want it incomplete with no marker at rule 18",
					change.number, change.name, complete, marked, rule)
			}
		}
	})
}
