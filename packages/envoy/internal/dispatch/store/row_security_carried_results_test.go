//go:build testhooks

package store

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestACarriedResultTakesTheProtectionOfEveryPassItCopies: a carry copies the words of an earlier pass and names only
// the check and the commit, of a check block of a document or of a check node of a conversation tree, which names no
// document. Each result is written after the one it copies, except from an earlier build, whose rows have no keys and
// stand in the opposite order for the fill.
func TestACarriedResultTakesTheProtectionOfEveryPassItCopies(t *testing.T) {
	t.Parallel()
	const (
		document = "9c000000-0000-4000-8000-000000000001"
		hidden   = "9c000000-0000-4000-8000-000000000011"
		carried  = "9c000000-0000-4000-8000-000000000012"
		twice    = "9c000000-0000-4000-8000-000000000013"
		fresh    = "9c000000-0000-4000-8000-000000000014"
		insert   = `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_revision, check_sha256, role, commit_sha, carried_from, verdict, actor, event_seq, created_at)
			values ($1, $2, 'KEYCASE-1', $6::uuid, $7, $8::int, $9::bigint, 'sha', '', repeat($3, 40), repeat($4, 40), 'pass',
				'{"kind":"user","id":"carol"}', $5::int, timestamptz '2026-12-27 10:00:00+00' + make_interval(mins => $5::int))`
	)
	rows := []struct {
		id, issue, commit string
		from              any
		event             int
	}{
		{hidden, "KEYCASE-2", "a", nil, 1},
		{carried, "KEYCASE-1", "b", "a", 2},
		{twice, "KEYCASE-1", "c", "b", 3},
		{fresh, "KEYCASE-1", "d", nil, 4},
	}
	for _, check := range []struct {
		name     string
		artifact any
		block    string
		version  int
		revision any
	}{
		{"a check block", document, "c-one", 1, nil},
		{"a check node", nil, "dispatch://check/9c000000-0000-4000-8000-000000000021", 0, 1},
	} {
		for _, build := range []struct {
			name    string
			earlier bool
			edge    bool
			want    []string
		}{
			{"each result is written with its keys", false, true, []string{fresh}},
			{"an earlier build wrote them and the fill gives the keys", true, true, []string{fresh}},
			{"without the edge the copied words are readable", false, false, []string{carried, twice, fresh}},
		} {
			t.Run(check.name+"/"+build.name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				seedContentProjects(t, database)
				changeRow(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, ref_key)
					values ('`+document+`', 'KEYCASE-1', 'SEEDA', 'verification', 'verification.md', 'doc', '{"kind":"user","id":"carol"}', 'KEYCASE-1/verification')`)
				if !build.edge {
					classes := maps.Clone(RowSecurityClasses)
					results := classes["check_results"]
					results.Targets = slices.DeleteFunc(slices.Clone(results.Targets), func(edge RowSecurityParent) bool { return edge.Table == "check_results" })
					classes["check_results"] = results
					function, err := classes.stampSQL("check_results")
					if err != nil {
						t.Fatal(err)
					}
					changeRow(t, database, function)
				}
				stored := slices.Clone(rows)
				if build.earlier {
					slices.Reverse(stored)
					changeRow(t, database, `alter table check_results disable trigger user`)
				}
				for _, row := range stored {
					changeRow(t, database, insert, row.id, row.issue, row.commit, row.from, row.event,
						check.artifact, check.block, check.version, check.revision)
				}
				if build.earlier {
					changeRow(t, database, `alter table check_results enable trigger user`)
					if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
						t.Fatal(err)
					}
				}
				if build.edge {
					requireRowSecurityExpectedKeys(t, database, []string{"check_results"})
				}
				changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
				read := func(viewer Viewer) (ids []string) {
					readAsTextSearcher(t, database, viewer, func(tx pgx.Tx) {
						ids = readNames(t, tx, `select id::text from check_results`)
					})
					return ids
				}
				if got := read(Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}); !slices.Equal(got, build.want) {
					t.Errorf("a member outside the private project reads %v, want %v", got, build.want)
				}
				if got, want := read(Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "carol", Open: true}), []string{hidden, carried, twice, fresh}; !slices.Equal(got, want) {
					t.Errorf("a member of both projects reads %v, want %v", got, want)
				}
			})
		}
	}
}
