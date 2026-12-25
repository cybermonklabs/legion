package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestStoredSearchRecordPolicyKeepsMakerAndTruncationRules(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, "RECORDSEE")
	f.project(t, "RECORDHIDE")
	f.makePrivate(t, "RECORDHIDE")
	accessWrite(t, f.database, "list the limited maker", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, f.deps.Events, "RECORDSEE", access.PrincipalPerson, accessRestricted, model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
	now := time.Now().UTC()
	ids := seedSearchRecords(t, f.database,
		seededSearchRecord{at: now, callerID: accessRestricted, filters: `{"projects":["RECORDSEE"],"project_count":1}`, kinds: []string{"issue"}, ids: []string{issue}},
		seededSearchRecord{at: now.Add(time.Second), callerID: accessOwner, filters: `{"projects":["RECORDSEE"],"project_count":1}`},
		seededSearchRecord{at: now.Add(2*time.Second), callerID: accessRestricted, filters: `{"projects":["RECORDSEE"],"project_count":2}`},
		seededSearchRecord{at: now.Add(3*time.Second), callerID: accessRestricted, filters: `{"projects":["RECORDHIDE"],"project_count":1}`},
	)
	requests, err := store.OpenRequestStore(t.Context(), f.database)
	if err != nil { t.Fatal(err) }
	for _, tc := range []struct {
		name string
		viewer store.Viewer
		want []string
	}{
		{"maker", store.Viewer{Sees: []string{"RECORDSEE"}, Person: accessRestricted}, ids[:1]},
		{"full other", store.Viewer{Sees: []string{"RECORDSEE"}, Person: accessFull, Open: true}, ids[:2]},
		{"every project", store.Viewer{Sees: []string{"RECORDSEE", "RECORDHIDE"}, Person: accessOwner, Open: true}, ids},
		{"no viewer", store.Viewer{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := store.WithViewer(t.Context(), tc.viewer)
			rows, err := requests.Pool.Query(ctx, `select id::text from search_records where id = any($1::uuid[]) order by searched_at`, ids)
			if err != nil { t.Fatal(err) }
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || !slices.Equal(got, tc.want) { t.Fatalf("records %v: %v, want %v", got, err, tc.want) }
		})
	}
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		if opened := openHit(t, f.handler, version, ids[0], accessRestricted, uuid.NewString(), map[string]any{"kind": "issue", "id": issue, "rank": 1}); opened.Code != http.StatusCreated {
			t.Fatalf("maker opened hit: %d %s", opened.Code, opened.Body)
		}
		answer := readSearchRecords(t, f.handler, version+"/search-records?"+window, accessFull)
		if !slices.Equal(searchRecordIDs(answer), ids[:2]) || len(answer.Items[0].OpenedHits) == 0 { t.Fatalf("full other's records %+v", answer) }
		for _, id := range []string{ids[3], uuid.NewString()} {
			for _, input := range []map[string]any{{"kind": "issue", "id": issue, "rank": 1}, {"kind": "wrong", "id": "wrong", "rank": -1}} {
				requireOpenedHitRefused(t, "hidden and missing before rank validation", openHit(t, f.handler, version, id, accessFull, uuid.NewString(), input), apicode.SearchRecordNotFound)
			}
		}
	}
}
