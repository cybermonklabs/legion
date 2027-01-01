//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestARestrictedMemberReadsOnlyItsOwnSearchRecords(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	const project = "SEARCHROOM"
	f.Project(t, project)
	f.MakePrivate(t, project)
	apitest.AccessWrite(t, f.Database, "list both searchers", func(tx pgx.Tx) error {
		for _, person := range []string{apitest.AccessFull, apitest.AccessRestricted} {
			if _, _, err := access.AddPrincipal(context.Background(), tx, f.Deps.Events, project, access.PrincipalPerson, person, model.Actor{Kind: "user", ID: apitest.AccessOwner}); err != nil {
				return err
			}
		}
		return nil
	})
	now := time.Now().UTC()
	const filters = `{"projects":["SEARCHROOM"],"project_count":1}`
	ids := apitest.SeedSearchRecords(t, f.Database,
		apitest.SeededSearchRecord{At: now.Add(-time.Minute), CallerID: apitest.AccessOwner, Filters: filters},
		apitest.SeededSearchRecord{At: now.Add(time.Minute), CallerID: apitest.AccessFull, Filters: filters},
		apitest.SeededSearchRecord{At: now, CallerID: apitest.AccessRestricted, Filters: filters},
	)
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			path := version + "/search-records?" + window
			control := readSearchRecords(t, f.Handler, path, apitest.AccessFull)
			got := searchRecordIDs(control)
			slices.Sort(got)
			want := slices.Clone(ids)
			slices.Sort(want)
			if !slices.Equal(got, want) || control.Total == nil || *control.Total != 3 {
				t.Fatalf("open member reads %v and total %s, want all three records", got, searchRecordsTotal(control))
			}
			answer := readSearchRecords(t, f.Handler, path, apitest.AccessRestricted)
			if got := searchRecordIDs(answer); !slices.Equal(got, ids[2:]) || answer.Total == nil || *answer.Total != 1 {
				t.Errorf("restricted member reads %v and total %s, want its own record %s and total 1", got, searchRecordsTotal(answer), ids[2])
			}
			record := oneSearchRecord(t, f.Database, "id = $1::uuid", ids[1])
			position := record.SearchedAt.UTC().Format(time.RFC3339Nano) + "," + ids[1]
			path += "&" + url.Values{"after": {position}}.Encode()
			readSearchRecords(t, f.Handler, path, apitest.AccessFull)
			code := apicode.PositionInvalid
			if version == "/api/v1" {
				code = apicode.InvalidQuery
			}
			requireOpenedHitRefused(t, "restricted member's read after someone else's record", f.Send(t, http.MethodGet, path, nil, apitest.AccessRestricted), code)
		})
	}
}
