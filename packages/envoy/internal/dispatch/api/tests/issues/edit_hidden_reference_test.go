//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type readsAsTheCaller struct{ store.Queryer }

func (q readsAsTheCaller) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(q.Queryer)
}

func TestAnEditThatDropsALinkToAnUnseenIssueCountsItAndLeavesNoRow(t *testing.T) {
	t.Parallel()
	hidden := refs.Target{Kind: "issue", ID: "PRIV-1"}
	namesHidden := func(changed []model.ChangedReference) bool {
		return slices.ContainsFunc(changed, func(reference model.ChangedReference) bool {
			return reference.Kind == hidden.Kind && reference.ID == hidden.ID
		})
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "M", nil)
			apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "N", nil)
			var functions string
			if err := database.Pool.QueryRow(t.Context(), `select string_agg(format('%s definer=%s owner=%s acl=%s', p.oid::regprocedure, p.prosecdef, p.proowner::regrole, p.proacl), E'\n' order by p.proname)
				from pg_proc p where p.pronamespace = 'public'::regnamespace and (p.proname like '%comment%mark%' or p.proname like '%scope_marks' or p.prosrc like '%comment_list_mark%')`).Scan(&functions); err != nil {
				t.Fatal(err)
			}
			t.Logf("PROBE\n%s", functions)
			posted := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, "/api/"+version+"/issues/PUB-1/comments",
				map[string]any{"body": "It rests on dispatch://PRIV-1 and on nothing else."})
			apitest.RequireTaken(t, "post the comment", posted, http.StatusCreated)
			comment := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, posted).ID
			mounted.AwaitWork(t)
			links := func() (count int) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from refs where from_kind = 'comment' and from_id = $1 and to_kind = $2 and to_id = $3`,
					comment, hidden.Kind, hidden.ID).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			if stored := links(); stored != 1 {
				t.Fatalf("the comment holds %d links to %s, want 1", stored, hidden.ID)
			}
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")

			edited := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/comments/"+comment, map[string]any{"body": "It rests on nothing."})
			apitest.RequireTaken(t, "edit the comment", edited, http.StatusOK)
			mounted.AwaitWork(t)
			if left := links(); left != 0 {
				t.Errorf("after the edit the comment holds %d links to %s, want none", left, hidden.ID)
			}
			var raw []byte
			if err := database.Pool.QueryRow(t.Context(), `select payload from events where type = 'comment.edited' and issue_key = 'PUB-1' order by id desc limit 1`).Scan(&raw); err != nil {
				t.Fatalf("read the edit's event: %v", err)
			}
			var event struct {
				Changed []model.ChangedReference `json:"references_changed"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if !namesHidden(event.Changed) {
				t.Errorf("the stored event names the changed references %+v, want %s among them", event.Changed, hidden.ID)
			}

			bob := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{"PUB"}, Open: true})
			if err := pgx.BeginFunc(bob, api.ServerDepsForTest(mounted.Served).Store.Pool, func(tx pgx.Tx) error {
				for _, read := range []struct {
					name  string
					q     store.Queryer
					names bool
				}{{"as the owner", tx, true}, {"control: as the caller", readsAsTheCaller{tx}, false}} {
					counted, err := refs.CountedChanges(bob, read.q, store.OwnerWritesTextReferences, []refs.Target{hidden})
					if err != nil {
						return err
					}
					if names := namesHidden(counted.Targets); names != read.names {
						t.Errorf("a count %s names %s: %t, want %t", read.name, hidden.ID, names, read.names)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
