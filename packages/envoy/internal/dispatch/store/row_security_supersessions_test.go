//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	seenResult      = "9e000000-0000-4000-8000-000000000001"
	seenAgain       = "9e000000-0000-4000-8000-000000000002"
	seenAfterHidden = "9e000000-0000-4000-8000-000000000003"
	hiddenResult    = "9e000000-0000-4000-8000-000000000004"
	hiddenAfterSeen = "9e000000-0000-4000-8000-000000000005"

	// The catalog's seed stores its first result with the id before this one.
	secondSeededResult = "00000000-0000-4000-8000-000000000002"

	insertSupersededResults = `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		select result.id::uuid, document.issue_key, document.issue_key, document.id, 'c-one', 1, 'sum', 'tester', repeat('1', 40), 'pass', '{"kind":"user","id":"carol"}'
		from (values ('` + seenResult + `', 'KEYCASE-1'), ('` + seenAgain + `', 'KEYCASE-1'), ('` + seenAfterHidden + `', 'KEYCASE-1'),
			('` + hiddenResult + `', 'KEYCASE-2'), ('` + hiddenAfterSeen + `', 'KEYCASE-2')) result(id, issue)
		join artifacts document on document.issue_key = result.issue`
	insertSupersession = `insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
		values ($1, $2, $3, '{}', '{}', '{"kind":"user","id":"carol"}')`
	supersessionKeys = `select coalesce(string_agg(reason || ': ' || coalesce(project_key, '-') || ' ' || coalesce(target_project_keys::text, '-'), '; ' order by reason), '') from check_result_supersessions`
)

// storeSecondResult copies the oldest result of a project under another id, since a result cannot replace itself.
func storeSecondResult(ctx context.Context, conn *pgx.Conn, project, id string) error {
	_, err := conn.Exec(ctx, `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
		select $1::uuid, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at + interval '1 day'
		from check_results where project_key = $2 and id <> $1::uuid order by created_at, id limit 1
		on conflict (id) do nothing`, id, project)
	return err
}

func seedSupersededChecks(t *testing.T, database *Store) {
	t.Helper()
	seedContentProjects(t, database)
	changeRow(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
		('9e000000-0000-4000-8000-0000000000a1', 'KEYCASE-1', 'SEEDA', 'verification', 'verification.md', 'doc', '{"kind":"user","id":"carol"}'),
		('9e000000-0000-4000-8000-0000000000b1', 'KEYCASE-2', 'SEEDB', 'verification', 'verification.md', 'doc', '{"kind":"user","id":"carol"}')`)
}

func supersessionsReadBy(t *testing.T, database *Store, viewer Viewer) (reasons []string) {
	t.Helper()
	readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
		reasons = readNames(t, tx, `select reason from check_result_supersessions`)
	})
	return reasons
}

// TestASupersessionIsReadByWhoeverSeesBothResults: the row stands on the later result and quotes the measurement of the
// earlier one, so it shows something of both. A server of the release before writes it without keys, and the fill gives it
// the same ones.
func TestASupersessionIsReadByWhoeverSeesBothResults(t *testing.T) {
	t.Parallel()
	const (
		bothSeen      = "a both results are seen"
		earlierHidden = "b the earlier result is hidden"
		laterHidden   = "c the later result is hidden"
	)
	everything := []string{bothSeen, earlierHidden, laterHidden}
	for _, build := range []struct {
		name            string
		earlier, target bool
		outside         []string
	}{
		{"each row is written with its keys", false, true, []string{bothSeen}},
		{"an earlier build wrote the rows and the fill gives the keys", true, true, []string{bothSeen}},
		{"control: without the earlier result among the targets", false, false, []string{bothSeen, earlierHidden}},
	} {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedSupersededChecks(t, database)
			if !build.target {
				classes := cloneRowSecurityClasses(RowSecurityClasses)
				table := classes["check_result_supersessions"]
				table.Targets = slices.DeleteFunc(slices.Clone(table.Targets), func(edge RowSecurityParent) bool { return strings.Contains(edge.On, "earlier_result_id") })
				classes["check_result_supersessions"] = table
				stamp, err := classes.stampSQL("check_result_supersessions")
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, stamp)
			}
			if build.earlier {
				changeRow(t, database, `alter table check_results disable trigger user; alter table check_result_supersessions disable trigger user`)
			}
			changeRow(t, database, insertSupersededResults)
			changeRow(t, database, insertSupersession, seenAgain, seenResult, bothSeen)
			changeRow(t, database, insertSupersession, seenAfterHidden, hiddenResult, earlierHidden)
			changeRow(t, database, insertSupersession, hiddenAfterSeen, seenResult, laterHidden)
			if build.earlier {
				contentWant(t, database, supersessionKeys, bothSeen+": - -; "+earlierHidden+": - -; "+laterHidden+": - -")
				changeRow(t, database, `alter table check_results enable trigger user; alter table check_result_supersessions enable trigger user`)
				changeRow(t, database, `update key_fill_control set paused = false`)
				fillRowSecurityKeys(t, database)
			}
			if build.target {
				requireRowSecurityExpectedKeys(t, database, []string{"check_results", "check_result_supersessions"})
				contentWant(t, database, supersessionKeys, bothSeen+": SEEDA {SEEDA}; "+earlierHidden+": SEEDA {SEEDA,SEEDB}; "+laterHidden+": SEEDB {SEEDA,SEEDB}")
			}

			outside := Viewer{Person: "dave", Sees: []string{"ALPHA", "BETA", "GAMMA", "SEEDA"}, Open: true}
			if got := supersessionsReadBy(t, database, Viewer{Person: "dave", Sees: []string{"ALPHA", "BETA", "GAMMA", "SEEDA", "SEEDB"}, Open: true}); !slices.Equal(got, everything) {
				t.Errorf("while everything is public a full member reads %q, want %q", got, everything)
			}
			changeRow(t, database, `update projects set visibility = 'private', owner = 'carol' where key = 'SEEDB'`)
			if got := supersessionsReadBy(t, database, outside); !slices.Equal(got, build.outside) {
				t.Errorf("a full member outside the private project reads %q, want %q", got, build.outside)
			}
			if got := supersessionsReadBy(t, database, Viewer{Person: "erin", Sees: []string{"SEEDA"}}); !slices.Equal(got, build.outside) {
				t.Errorf("a limited member of the public project reads %q, want %q", got, build.outside)
			}
			if got := supersessionsReadBy(t, database, Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}}); !slices.Equal(got, everything) {
				t.Errorf("a member of both projects reads %q, want %q", got, everything)
			}
			if got := supersessionsReadBy(t, database, Viewer{}); len(got) != 0 {
				t.Errorf("a request without a reader reads %q", got)
			}
		})
	}
}

// TestASupersessionFollowsBothOfItsResults: either result can get another project, and a write of the row cannot choose its
// keys. A request that may not see the earlier result cannot store the row.
func TestASupersessionFollowsBothOfItsResults(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedSupersededChecks(t, database)
	changeRow(t, database, insertSupersededResults)
	changeRow(t, database, insertSupersession, seenAgain, seenResult, "pair")
	contentWant(t, database, supersessionKeys, "pair: SEEDA {SEEDA}")

	contentExec(t, database, `update check_result_supersessions set project_key = 'GAMMA', target_project_keys = '{}'`)
	contentWant(t, database, supersessionKeys, "pair: SEEDA {SEEDA}")
	contentExec(t, database, `update check_results set issue_key = 'KEYCASE-2' where id = $1`, seenResult)
	contentWant(t, database, supersessionKeys, "pair: SEEDA {SEEDA,SEEDB}")
	contentExec(t, database, `update check_results set issue_key = 'KEYCASE-1' where id = $1`, seenResult)
	contentWant(t, database, supersessionKeys, "pair: SEEDA {SEEDA}")
	contentExec(t, database, `update check_results set issue_key = 'KEYCASE-2' where id = $1`, seenAgain)
	contentWant(t, database, supersessionKeys, "pair: SEEDB {SEEDA}")

	for _, write := range []struct {
		name    string
		sees    []string
		refused bool
	}{
		{"whose reader sees both results", []string{"SEEDA", "SEEDB"}, false},
		{"whose reader sees the later result alone", []string{"SEEDA"}, true},
	} {
		readAsTextSearcher(t, database, Viewer{Person: "carol", Sees: write.sees}, func(tx pgx.Tx) {
			_, err := tx.Exec(t.Context(), insertSupersession, seenAfterHidden, hiddenResult, "written by a request")
			if write.refused != refusedByPolicy(err) || !write.refused && err != nil {
				t.Errorf("a request %s stores the row: %v, want it refused = %t", write.name, err, write.refused)
			}
		})
	}

	contentExec(t, database, `delete from check_results where id = $1`, seenResult)
	contentWant(t, database, supersessionKeys, "")
}
