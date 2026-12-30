package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const unknownWrittenVersion = "unknown"

// writtenVersionsSource is the version each comment and each ask of the source was written at, by
// its document and its kind. All were written at version 1 of a document that now has version 3,
// which each approval request now names, and the source does not know the version of hoist.md's.
var writtenVersionsSource = map[string]string{
	"crane.md approval": "1",
	"crane.md comment":  "1",
	"crane.md question": "1",
	"hoist.md approval": unknownWrittenVersion,
	"hoist.md comment":  unknownWrittenVersion,
	"hoist.md question": unknownWrittenVersion,
}

// openWrittenVersionsCopy answers a database with writtenVersionsSource. The two triggers that fill
// in a version fire in every session there, so a copy that puts back the usual mode in place of
// theirs is seen.
func openWrittenVersionsCopy(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-written-versions-source", Fill: func(ctx context.Context, database *store.Store) error {
		t.Run("write the source", func(t *testing.T) {
			handler := newCopyTestServer(t, database)
			copyTestPost(t, handler, "/api/v1/projects", `{"key":"WRV","name":"Written versions"}`)
			for _, name := range []string{"crane.md", "hoist.md"} {
				copyTestPost(t, handler, "/api/v1/projects/WRV/artifacts", `{"name":"`+name+`","content":"It lifts one load.\n"}`)
				var document string
				if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where name = $1`, name).Scan(&document); err != nil {
					t.Fatal(err)
				}
				copyTestPost(t, handler, "/api/v1/artifacts/"+document+"/comments", `{"body":"Which load is it?"}`)
				copyTestPost(t, handler, "/api/v1/artifacts/"+document+"/asks", `{"question":"Does it lift two?","urgency":"low","options":[{"label":"Yes","description":"It does."}]}`)
				copyTestPost(t, handler, "/api/v1/artifacts/"+document+"/approval-requests", `{"summary":"Approve one load."}`)
			}
		})
		if t.Failed() {
			return errors.New("the server wrote no source")
		}
		var recorded int
		if err := database.Pool.QueryRow(ctx, `select (select count(*) from comments where written_version = 1) + (select count(*) from asks where written_version = 1)`).Scan(&recorded); err != nil {
			return err
		}
		if recorded != len(writtenVersionsSource) {
			return fmt.Errorf("the server's triggers recorded version 1 on %d of the source's %d comments and asks", recorded, len(writtenVersionsSource))
		}
		for _, statement := range []string{
			`insert into artifact_versions (artifact_id, number, markdown, summary, authors)
				select v.artifact_id, g, 'It lifts ' || g || ' loads.', 'more loads', v.authors
				from artifact_versions v join artifacts a on a.id = v.artifact_id, generate_series(2, 3) g where a.name in ('crane.md', 'hoist.md')`,
			`update asks set approval = jsonb_set(jsonb_set(approval, '{version}', '3'), '{documents,0,version}', '3') where kind = 'approval'`,
			`update comments set written_version = null where artifact_id = (select id from artifacts where name = 'hoist.md')`,
			`update asks set written_version = null where artifact_id = (select id from artifacts where name = 'hoist.md')`,
			`alter table asks enable always trigger asks_written_version`,
			`alter table comments enable always trigger comments_written_version`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}})
}

type writtenVersion struct{ Version, Document, Address string }

// readWrittenVersions is what copy r of the source's documents holds, and with 0 the documents
// themselves: each comment and ask that has its mapped id and hangs on its mapped document.
func readWrittenVersions(t *testing.T, database *store.Store, documents []string, r int) map[string]writtenVersion {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with written as (
			select 'comment' as node, 'comment' as kind, id, artifact_id, written_version from comments
			union all select 'ask', kind, id, artifact_id, written_version from asks)
		select d.name || ' ' || s.kind, coalesce(w.written_version::text, $3), o.id::text, 'dispatch://' || o.project_key || '/artifact/' || o.slug || '/' || w.node || '/' || w.id
		from written s join artifacts d on d.id = s.artifact_id
		join written w on w.id = case when $2::integer = 0 then s.id else md5(s.id::text || ':' || $2::integer)::uuid end
		join artifacts o on o.id = w.artifact_id and o.id = case when $2::integer = 0 then d.id else md5(d.id::text || ':' || $2::integer)::uuid end
		where d.id::text = any($1::text[])`, documents, r, unknownWrittenVersion)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]writtenVersion{}
	var what string
	var written writtenVersion
	if _, err := pgx.ForEachRow(rows, []any{&what, &written.Version, &written.Document, &written.Address}, func() error {
		held[what] = written
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func writtenVersionTriggers(t *testing.T, database *store.Store) string {
	t.Helper()
	var modes string
	if err := database.Pool.QueryRow(t.Context(), `select string_agg(tgrelid::regclass || '.' || tgname || ' ' || tgenabled::text, ', ' order by tgname)
		from pg_trigger where tgname in ('asks_written_version', 'comments_written_version')`).Scan(&modes); err != nil {
		t.Fatal(err)
	}
	return modes
}

// TestAReplicaKeepsTheVersionItsSourceWasWrittenAt copies writtenVersionsSource at multiple 3, in
// one run and in one that stops after the first table of its first replica and runs again. Each
// replica of a comment or an ask then names the version its source names, or none where the source
// names none, and the server reads it so. The two triggers that fill in a version are paused while
// replicas are written and fire after the copy as they did before it: a comment and an ask written
// then on a replica's document name its newest version.
func TestAReplicaKeepsTheVersionItsSourceWasWrittenAt(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		stops bool
	}{
		{"one run", false},
		{"stopped and resumed", true},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			database := openWrittenVersionsCopy(t)
			var documents []string
			if err := database.Pool.QueryRow(t.Context(), `select array_agg(id::text) from artifacts where name in ('crane.md', 'hoist.md')`).Scan(&documents); err != nil {
				t.Fatal(err)
			}
			before := writtenVersionTriggers(t, database)
			opts := copyOptions{CopyID: "written-versions", Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
			if run.stops {
				opts.StopAfterSteps = 1
				if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
					t.Fatalf("the copy to stop in its multiply ended with %v", err)
				}
				if paused, want := writtenVersionTriggers(t, database), "asks.asks_written_version D, comments.comments_written_version D"; paused != want {
					t.Errorf("the stopped multiply has the triggers %q, want %q", paused, want)
				}
				opts.StopAfterSteps = 0
			}
			if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("copyDatabase: %v", err)
			}
			if after := writtenVersionTriggers(t, database); after != before {
				t.Errorf("the copy leaves the triggers %q, want %q as before it", after, before)
			}
			handler := newCopyTestServer(t, database)
			for r := range opts.Multiple {
				held := readWrittenVersions(t, database, documents, r)
				for _, what := range slices.Sorted(maps.Keys(writtenVersionsSource)) {
					want, got := writtenVersionsSource[what], held[what]
					if got.Version != want {
						t.Errorf("copy %d of the %s names the written version %q, want %q as its source", r, what, got.Version, want)
						continue
					}
					var read struct {
						Node struct {
							ParentVersion *int `json:"parent_version"`
						} `json:"node"`
					}
					copyProtocolRead(t, handler, "/api/v1/references?view=node&from="+url.QueryEscape(got.Address), "alice", &read)
					shown := unknownWrittenVersion
					if version := read.Node.ParentVersion; version != nil {
						shown = strconv.Itoa(*version)
					}
					if shown != want {
						t.Errorf("the server reads copy %d of the %s at version %q of its document, want %q", r, what, shown, want)
					}
				}
			}
			if t.Failed() {
				return
			}
			document := readWrittenVersions(t, database, documents, 1)["hoist.md comment"].Document
			copyTestPost(t, handler, "/api/v1/artifacts/"+document+"/comments", `{"body":"Written after the copy."}`)
			copyTestPost(t, handler, "/api/v1/artifacts/"+document+"/asks", `{"question":"Written after the copy?","urgency":"low","options":[{"label":"Yes","description":"It is."}]}`)
			var comment, ask int
			if err := database.Pool.QueryRow(t.Context(), `select (select coalesce(written_version, 0) from comments where artifact_id = $1 and body = 'Written after the copy.'),
				(select coalesce(written_version, 0) from asks where artifact_id = $1 and question = 'Written after the copy?')`, document).Scan(&comment, &ask); err != nil {
				t.Fatal(err)
			}
			if comment != 3 || ask != 3 {
				t.Errorf("a comment and an ask written after the copy name the versions %d and %d, want 3 for both", comment, ask)
			}
		})
	}
}
