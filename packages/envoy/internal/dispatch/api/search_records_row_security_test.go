package api

import (
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestSearchRecordsReadAsMainReadsThem(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "RECORDSEE")
	f.project(t, "RECORDHIDE")
	f.makePrivate(t, "RECORDHIDE")
	accessWrite(t, f.database, "list the limited maker", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, f.deps.Events, "RECORDSEE", access.PrincipalPerson, accessRestricted, model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
	seedExec(t, f.database, "a maker placed in the hidden project", `
		insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ('records-hidden-maker', 'RECORDHIDE', true, array['RECORDHIDE'])`)
	now := time.Now().UTC()
	ids := seedSearchRecords(t, f.database,
		seededSearchRecord{at: now, callerID: accessRestricted, filters: `{"projects":["RECORDSEE"],"project_count":1}`},
		seededSearchRecord{at: now.Add(time.Second), callerID: accessOwner, filters: `{"projects":["RECORDSEE"],"project_count":1}`},
		seededSearchRecord{at: now.Add(2 * time.Second), callerID: accessRestricted, filters: `{"projects":["RECORDSEE"],"project_count":2}`},
		seededSearchRecord{at: now.Add(3 * time.Second), callerID: accessRestricted, filters: `{"projects":["RECORDHIDE"],"project_count":1}`},
		seededSearchRecord{at: now.Add(4 * time.Second), callerID: accessRestricted, filters: `{"projects":["RECORDSEE","RECORDHIDE"],"project_count":2}`},
		seededSearchRecord{at: now.Add(5 * time.Second), callerID: accessRestricted, filters: `{"projects":["RECORDSEE"],"project_count":1,"number_project":"RECORDHIDE"}`},
		seededSearchRecord{at: now.Add(6 * time.Second), callerID: accessRestricted},
		seededSearchRecord{at: now.Add(7 * time.Second), callerKind: "session", callerID: "records-hidden-maker", filters: `{"projects":["RECORDSEE"],"project_count":1}`},
		seededSearchRecord{at: now.Add(8 * time.Second), callerKind: "token", callerID: accessRestricted, filters: `{"projects":["RECORDSEE"],"project_count":1}`},
	)
	requests, err := store.OpenRequestStore(t.Context(), f.database)
	if err != nil {
		t.Fatal(err)
	}
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, tc := range []struct {
		name   string
		login  string
		viewer store.Viewer
		want   []string
	}{
		{"maker", accessRestricted, store.Viewer{Sees: []string{"RECORDSEE"}, Person: accessRestricted}, []string{ids[0], ids[8]}},
		{"full other", accessFull, store.Viewer{Sees: []string{"RECORDSEE"}, Person: accessFull, Open: true}, []string{ids[0], ids[1], ids[6], ids[8]}},
		{"every project", accessOwner, store.Viewer{Sees: []string{"RECORDSEE", "RECORDHIDE"}, Person: accessOwner, Open: true}, ids},
		{"no viewer", "", store.Viewer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := store.WithViewer(t.Context(), tc.viewer)
			rows, err := requests.Pool.Query(ctx, `select id::text from search_records where id = any($1::uuid[]) order by searched_at`, ids)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("request-role records %v: %v, want %v", got, err, tc.want)
			}
			if tc.login == "" {
				return
			}
			for _, version := range []string{"/api/v1", "/api/v2"} {
				answer := readSearchRecords(t, f.handler, version+"/search-records?"+window, tc.login)
				if got := searchRecordIDs(answer); !slices.Equal(got, tc.want) || answer.Total == nil || *answer.Total != len(tc.want) {
					t.Errorf("%s records %v, total %s, want %v, total %d", version, got, searchRecordsTotal(answer), tc.want, len(tc.want))
				}
			}
		})
	}
}
