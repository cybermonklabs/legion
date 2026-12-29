package api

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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestARestrictedMemberReadsOnlyItsOwnSearchRecords(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	const project = "SEARCHROOM"
	f.project(t, project)
	f.makePrivate(t, project)
	accessWrite(t, f.database, "list both searchers", func(tx pgx.Tx) error {
		for _, person := range []string{accessFull, accessRestricted} {
			if _, _, err := access.AddPrincipal(context.Background(), tx, f.deps.Events, project, access.PrincipalPerson, person, model.Actor{Kind: "user", ID: accessOwner}); err != nil {
				return err
			}
		}
		return nil
	})
	now := time.Now().UTC()
	const filters = `{"projects":["SEARCHROOM"],"project_count":1}`
	ids := seedSearchRecords(t, f.database,
		seededSearchRecord{at: now.Add(-time.Minute), callerID: accessOwner, filters: filters},
		seededSearchRecord{at: now.Add(time.Minute), callerID: accessFull, filters: filters},
		seededSearchRecord{at: now, callerID: accessRestricted, filters: filters},
	)
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			path := version + "/search-records?" + window
			control := readSearchRecords(t, f.handler, path, accessFull)
			got := searchRecordIDs(control)
			slices.Sort(got)
			want := slices.Clone(ids)
			slices.Sort(want)
			if !slices.Equal(got, want) || control.Total == nil || *control.Total != 3 {
				t.Fatalf("open member reads %v and total %s, want all three records", got, searchRecordsTotal(control))
			}
			answer := readSearchRecords(t, f.handler, path, accessRestricted)
			if got := searchRecordIDs(answer); !slices.Equal(got, ids[2:]) || answer.Total == nil || *answer.Total != 1 {
				t.Errorf("restricted member reads %v and total %s, want its own record %s and total 1", got, searchRecordsTotal(answer), ids[2])
			}
			record := oneSearchRecord(t, f.database, "id = $1::uuid", ids[1])
			position := record.SearchedAt.UTC().Format(time.RFC3339Nano) + "," + ids[1]
			path += "&" + url.Values{"after": {position}}.Encode()
			readSearchRecords(t, f.handler, path, accessFull)
			code := apicode.PositionInvalid
			if version == "/api/v1" {
				code = apicode.InvalidQuery
			}
			requireOpenedHitRefused(t, "restricted member's read after someone else's record", f.send(t, http.MethodGet, path, nil, accessRestricted), code)
		})
	}
}
