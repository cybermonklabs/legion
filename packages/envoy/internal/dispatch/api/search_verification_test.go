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

func TestALimitedMemberOpensAHitOfTheirOwnSearch(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, "OPENOWN")
	f.project(t, "OPENHIDDEN")
	f.makePrivate(t, "OPENOWN")
	f.makePrivate(t, "OPENHIDDEN")
	accessWrite(t, f.database, "list the search maker", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, f.deps.Events, "OPENOWN", access.PrincipalPerson, accessRestricted, model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
	requests, err := store.OpenRequestStore(t.Context(), f.database)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			ids := seedSearchRecords(t, f.database,
				seededSearchRecord{callerID: accessRestricted, filters: `{"projects":["OPENOWN"],"project_count":1}`, kinds: []string{"issue"}, ids: []string{issue}},
				seededSearchRecord{callerID: accessOwner, filters: `{"projects":["OPENOWN"],"project_count":1}`, kinds: []string{"issue"}, ids: []string{issue}},
				seededSearchRecord{callerID: accessRestricted, filters: `{"projects":["OPENHIDDEN"],"project_count":1}`, kinds: []string{"issue"}, ids: []string{issue}},
			)
			body := map[string]any{"kind": "issue", "id": issue, "rank": 1}
			key := uuid.NewString()
			opened := openHit(t, f.handler, version, ids[0], accessRestricted, key, body)
			if opened.Code != http.StatusCreated {
				t.Fatalf("open the limited maker's hit: %d %s", opened.Code, opened.Body.String())
			}
			hit := decodeBody[searchOpenedHit](t, opened)
			if hit.SearchID != ids[0] || hit.Kind != "issue" || hit.ID != issue || hit.Rank != 1 || hit.OpenedAt.IsZero() {
				t.Fatalf("opened hit %+v, want the maker's issue at rank 1 with its opening time", hit)
			}
			if retry := openHit(t, f.handler, version, ids[0], accessRestricted, key, body); retry.Code != opened.Code || retry.Body.String() != opened.Body.String() {
				t.Fatalf("same-key retry: %d %s, want %d %s", retry.Code, retry.Body.String(), opened.Code, opened.Body.String())
			}
			requireOpenedHits(t, f.database, "one opening after a same-key retry", ids[0], storedOpenedHit{Rank: 1, Kind: "issue", ItemID: issue})
			answer := readSearchRecords(t, f.handler, version+"/search-records?"+window, accessRestricted)
			at := slices.IndexFunc(answer.Items, func(record searchRecordAnswer) bool { return record.ID == ids[0] })
			if at < 0 || len(answer.Items[at].OpenedHits) != 1 {
				t.Fatalf("the maker reads no single opened hit of %s: %+v", ids[0], answer)
			}
			requireSearchRecordItem(t, "the maker's opened hit", answer.Items[at].OpenedHits[0], 1, "issue "+issue, true,
				[]string{"id", "kind", "opened_at", "owner", "rank", "ref", "title"}, "")
			seedExec(t, f.database, "opened hits of records hidden from their reader", `
				insert into search_opened_hits (search_id, rank, kind, item_id)
				select id, 1, 'issue', $2 from unnest($1::uuid[]) id`, ids[1:], issue)
			reader := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"OPENOWN"}, Person: accessRestricted})
			rows, err := requests.Pool.Query(reader, `select search_id::text from search_opened_hits where search_id = any($1::uuid[]) order by search_id`, ids)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || !slices.Equal(got, ids[:1]) {
				t.Fatalf("request-role opened hits %v: %v, want %v", got, err, ids[:1])
			}
			wrong := map[string]any{"kind": "issue", "id": issue, "rank": 2}
			invalid := map[string]any{"kind": "wrong", "id": "wrong", "rank": -1}
			requireOpenedHitRefused(t, "own record validates the hit rank", openHit(t, f.handler, version, ids[0], accessRestricted, uuid.NewString(), wrong), apicode.OpenedHitNotAtRank)
			for _, id := range []string{ids[1], ids[2], uuid.NewString()} {
				for _, input := range []map[string]any{body, wrong, invalid} {
					requireOpenedHitRefused(t, "hidden or missing record precedes rank validation", openHit(t, f.handler, version, id, accessRestricted, uuid.NewString(), input), apicode.SearchRecordNotFound)
				}
			}
			for _, input := range []map[string]any{body, wrong, invalid} {
				requireOpenedHitRefused(t, "a full member cannot open another maker's hit", openHit(t, f.handler, version, ids[0], accessOwner, uuid.NewString(), input), apicode.SearchRecordNotYours)
			}
			requireOpenedHits(t, f.database, "refusals store no extra opening", ids[0], storedOpenedHit{Rank: 1, Kind: "issue", ItemID: issue})
			for _, id := range ids[1:] {
				requireOpenedHits(t, f.database, "a refusal adds no opening to another record", id, storedOpenedHit{Rank: 1, Kind: "issue", ItemID: issue})
			}
		})
	}
}
