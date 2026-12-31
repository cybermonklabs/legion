//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueMember struct {
	kind, address, document string
	via                     model.ReferenceVia
}

type issueReferencesReader struct {
	t            *testing.T
	handler      http.Handler
	contract     *testserver.TourContract
	issue, login string
}

func (r issueReferencesReader) get(target string) *httptest.ResponseRecorder {
	r.t.Helper()
	response := apitest.DispatchRequest(r.t, r.handler, http.MethodGet, target, nil, r.login)
	if response.Code != http.StatusOK {
		r.t.Fatalf("GET %s as %s: status=%d body=%s", target, r.login, response.Code, response.Body.String())
	}
	if strings.HasPrefix(target, "/api/v2/") {
		r.contract.Hold(r.t, testserver.TableRoute(r.t, "GET /api/v2/issues/{key}/references"), response)
	}
	return response
}

func (r issueReferencesReader) first() model.IssueReferences {
	r.t.Helper()
	return apitest.DecodeBody[model.IssueReferences](r.t, r.get("/api/v1/issues/"+r.issue+"/references"))
}

func (r issueReferencesReader) second(query string) core.PageForTest[issues.ReferenceRowV2ForTest] {
	r.t.Helper()
	return apitest.DecodeBody[core.PageForTest[issues.ReferenceRowV2ForTest]](r.t, r.get("/api/v2/issues/"+r.issue+"/references?"+query))
}

func (r issueReferencesReader) members(rows []issues.ReferenceRowV2ForTest) []issueMember {
	r.t.Helper()
	var members []issueMember
	for _, row := range rows {
		if row.Relation != "members" {
			continue
		}
		if row.Artifact == nil {
			r.t.Fatalf("the member %s %s holds no document", row.Node.Kind, row.Node.Ref)
		}
		members = append(members, issueMember{row.Node.Kind, row.Node.Ref, row.Artifact.ID, row.Via})
	}
	return members
}

func (r issueReferencesReader) requireMembers(when string, want ...issueMember) {
	r.t.Helper()
	var atFirst []issueMember
	for _, held := range r.first().Members {
		atFirst = append(atFirst, issueMember{held.Kind, held.Address, held.Artifact.ID, held.Via})
	}
	byAddress := func(left, right issueMember) int { return strings.Compare(left.address, right.address) }
	slices.SortFunc(want, byAddress)
	slices.SortFunc(atFirst, byAddress)
	if !slices.Equal(atFirst, want) {
		r.t.Errorf("%s, /api/v1 gives %s the members %+v; want %+v", when, r.login, atFirst, want)
	}
	for _, query := range []string{"relation=members", "relation=members,links,linked_from"} {
		atSecond := r.members(r.second(query).Items)
		slices.SortFunc(atSecond, byAddress)
		if !slices.Equal(atSecond, want) {
			r.t.Errorf("%s, /api/v2 with %s gives %s the members %+v; want %+v", when, query, r.login, atSecond, want)
		}
	}
}

func (r issueReferencesReader) requireLinksAlike(when string) {
	r.t.Helper()
	var atFirst, atSecond []string
	for _, link := range r.first().Links {
		atFirst = append(atFirst, link.Node.Ref)
	}
	for _, row := range r.second("relation=links").Items {
		atSecond = append(atSecond, row.Node.Ref)
	}
	if !slices.Equal(atSecond, atFirst) {
		r.t.Errorf("%s, /api/v2 gives %s the links %q; want %q, as /api/v1", when, r.login, atSecond, atFirst)
	}
}

func TestAConvertedPremortemIsTheSameMemberAtBothAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	contract := testserver.NewTourContract(t)
	project, _, _ := strings.Cut(rig.Issue, "-")
	notes := testserver.CreateProjectDocument(t, rig.Handler, project, "Cited notes.md", "# Cited\n\nWhat the issue cites.\n")
	notesAddress := "dispatch://" + project + "/artifact/" + notes.Slug
	comment := apitest.CreateReferenceAPIComment(t, rig.Handler, rig.OtherIssue, "As "+rig.Address+" and "+notesAddress+" warn.")
	via := model.ReferenceVia{Kind: "comment", ID: comment.ID}

	reader := issueReferencesReader{t, rig.Handler, contract, rig.OtherIssue, "alice"}
	noted := issueMember{graphstore.KindArtifact, notesAddress, notes.ID, via}

	reader.requireMembers("before the conversion", issueMember{graphstore.KindArtifact, rig.Address, rig.DocumentID, via}, noted)
	reader.requireLinksAlike("before the conversion")

	report, err := rig.Convert(rig.PremortemMap(), false)
	if err != nil {
		t.Fatalf("convert the pre-mortem: %v", err)
	}
	lens := issueMember{graphstore.KindLens, *report.Lens.Address, rig.DocumentID, via}
	reader.requireMembers("after the conversion", lens, noted)
	reader.requireLinksAlike("after the conversion")

	for offset, want := range []issueMember{noted, lens} {
		page := reader.second("relation=members&limit=1&offset=" + strconv.Itoa(offset))
		if got := reader.members(page.Items); page.Total != 2 || !slices.Equal(got, []issueMember{want}) {
			t.Errorf("the page at offset %d of the members holds %+v of %d; want %+v of 2", offset, got, page.Total, want)
		}
	}

	change := func(statement string, id string) {
		t.Helper()
		if tag, err := rig.Database.Pool.Exec(context.Background(), statement, id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows, %v", statement, tag.RowsAffected(), err)
		}
	}
	change(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by`, rig.DocumentID)
	reader.requireMembers("once the converted document is deleted", lens, noted)
	reader.requireLinksAlike("once the converted document is deleted")

	change(`update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid`, rig.DocumentID)
	change(`update graph_nodes set state = '`+graphstore.StateGone+`' where kind = '`+graphstore.KindLens+`' and id = $1`,
		strings.TrimPrefix(*report.Lens.Address, "dispatch://"+graphstore.KindLens+"/"))
	reader.requireMembers("once the lens is gone", noted)
	reader.requireLinksAlike("once the lens is gone")
}

func TestAConvertedPremortemIsAMemberForWhoSeesItsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	contract := testserver.NewTourContract(t)
	project, _, _ := strings.Cut(rig.Issue, "-")
	apitest.CreateReferenceAPIProject(t, rig.Handler, "CITES")
	apitest.CreateReferenceAPIProject(t, rig.Handler, "SHUT")
	issue := apitest.CreateReferenceAPIIssue(t, rig.Handler, "CITES")
	notes := testserver.CreateProjectDocument(t, rig.Handler, "SHUT", "Shut notes.md", "# Shut\n\nWhat only its project reads.\n")
	notesAddress := "dispatch://SHUT/artifact/" + notes.Slug
	comment := apitest.CreateReferenceAPIComment(t, rig.Handler, issue.Key, "As "+rig.Address+" and "+notesAddress+" warn.")
	report, err := rig.Convert(rig.PremortemMap(), false)
	if err != nil {
		t.Fatalf("convert the pre-mortem: %v", err)
	}

	via := model.ReferenceVia{Kind: "comment", ID: comment.ID}
	lens := issueMember{graphstore.KindLens, *report.Lens.Address, rig.DocumentID, via}
	shut := issueMember{graphstore.KindArtifact, notesAddress, notes.ID, via}
	owner := issueReferencesReader{t, rig.Handler, contract, issue.Key, "alice"}
	outsider := issueReferencesReader{t, rig.Handler, contract, issue.Key, apitest.UnlistedPerson}
	for _, reader := range []issueReferencesReader{owner, outsider} {
		testserver.SeedMember(t, rig.Database, rig.Deps, reader.login, "full", "")
	}

	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "SHUT")
	owner.requireMembers("with another project private", lens, shut)
	outsider.requireMembers("with another project private", lens)
	outsider.requireLinksAlike("with another project private")

	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, project)
	owner.requireMembers("with the lens's project private", lens, shut)
	outsider.requireMembers("with the lens's project private")
	outsider.requireLinksAlike("with the lens's project private")
}
