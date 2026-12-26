package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestTheReadbackCountsTheAsksTheWritesUploadsMake holds the read-back's count of an issue's asks
// in each state to the shape's and to the asks the writes' uploads make of its documents' ask
// blocks and set (uploadedAsks): doc-1's newest, uploaded, holds three ask blocks the capture read
// answered, resolved and of no state, which the writes leave open, so beside the shape's 1 open and
// 2 answered the stack holds 2 open, 3 answered and 6 in all, and that is no difference; a
// project's document and an empty document, which the writes do not upload, add none. Its negative
// control is the shape's counts alone, the read-back before the uploads were counted: each state
// is a difference.
func TestTheReadbackCountsTheAsksTheWritesUploadsMake(t *testing.T) {
	t.Parallel()
	answered := map[string]int{"open": 2, "answered": 3, "all": 6}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/issues/PRJA-1":
			_, _ = fmt.Fprint(w, `{"key":"PRJA-1","comment_count":0,"artifacts":[{}],"children":[],"blocks":[]}`)
		case "/api/v1/issues/PRJA-1/asks":
			_, _ = fmt.Fprintf(w, "[%s]", strings.TrimSuffix(strings.Repeat(`{"state":"open"},`, answered[r.URL.Query().Get("state")]), ","))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	asks := func(states ...string) []writesAsk {
		out := []writesAsk{}
		for _, state := range states {
			out = append(out, writesAsk{State: state})
		}
		return out
	}
	askBlocks := []writesBlock{{Type: "ask", Bytes: 100}, {Type: "paragraph", Bytes: 100}, {Type: "ask", Bytes: 100}, {Type: "ask", Bytes: 100}}
	writes := writesFile{Documents: []writesDocument{
		{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 2, Bytes: 400, Blocks: askBlocks}, Asks: asks("answered", "resolved", "")},
		{Artifact: "doc-2", OwnerKind: "project", Owner: "PRJA", Newest: writesText{Number: 1, Bytes: 400, Blocks: askBlocks}, Asks: asks("answered", "answered", "answered")},
		{Artifact: "doc-3", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 1}, Asks: asks("answered")},
	}}
	shapes := []seedShape{{Key: "PRJA-1", OpenAsks: 1, AnsweredAsks: 2, Artifacts: []seedArtifact{{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 2}}}}
	for _, row := range []struct {
		name        string
		writes      writesFile
		differences []string
	}{
		{"the shape's and the uploads' asks", writes, nil},
		{"negative control: the shape's asks alone", writesFile{}, []string{"state=open: 2 asks", "state=answered: 3 asks", "state=all: 6 asks"}},
	} {
		r := &readbackRun{api: newAPI(srv.URL, "token", 1), shapes: shapes, writes: row.writes}
		if err := r.checkIssues(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(r.differences) != len(row.differences) {
			t.Fatalf("%s: the read-back finds %q, want %d differences", row.name, r.differences, len(row.differences))
		}
		for index, want := range row.differences {
			if !strings.Contains(r.differences[index], want) {
				t.Errorf("%s: difference %d is %q, want one of %s", row.name, index, r.differences[index], want)
			}
		}
		if len(row.differences) > 0 {
			t.Logf("%s: %q", row.name, r.differences)
		}
	}
}

// TestTheReadbackHoldsADecompressedDownloadToItsBody holds the read-back's download check to a JSON
// file's download the server compresses (its response compression): Go's client asks for gzip,
// decompresses the answer and takes its Content-Length off, so the body's length alone holds the
// size, and a download of the shape's size is no difference, as one sent whole with its
// Content-Length is not. Its negative controls are a compressed download whose body is not the
// shape's size, and a download sent whole with no Content-Length (chunked), which the client did
// not decompress: each is a difference of its size.
func TestTheReadbackHoldsADecompressedDownloadToItsBody(t *testing.T) {
	pool := loopTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `create table public.artifact_versions (artifact_id uuid not null, number integer not null, content bytea)`); err != nil {
		t.Fatal(err)
	}
	const (
		compressed = "5e5e5e5e-0000-4000-8000-000000000001"
		whole      = "5e5e5e5e-0000-4000-8000-000000000002"
		short      = "5e5e5e5e-0000-4000-8000-000000000003"
		chunked    = "5e5e5e5e-0000-4000-8000-000000000004"
	)
	for _, id := range []string{compressed, whole, short, chunked} {
		if _, err := pool.Exec(ctx, `insert into public.artifact_versions values ($1, 1, null)`, id); err != nil {
			t.Fatal(err)
		}
	}
	// A JSON file of 6,809 bytes, the size of PRJC-101/file-1691's version 7 in the rehearsal.
	const size = 6809
	file := []byte(`{"words":"` + strings.Repeat("a", size-12) + `"}`)
	gzipped := func(body []byte) []byte {
		var out bytes.Buffer
		writer := gzip.NewWriter(&out)
		_, _ = writer.Write(body)
		_ = writer.Close()
		return out.Bytes()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="file-1.json"`)
		switch r.URL.Path {
		case "/api/v1/artifacts/" + compressed + "/versions/1", "/api/v1/artifacts/" + short + "/versions/1":
			if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				t.Errorf("the read-back's download of %s asks for no gzip", r.URL.Path)
			}
			body := file
			if strings.Contains(r.URL.Path, short) {
				body = file[:size-100]
			}
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzipped(body))
		case "/api/v1/artifacts/" + whole + "/versions/1":
			w.Header().Set("Content-Length", strconv.Itoa(len(file)))
			_, _ = w.Write(file)
		case "/api/v1/artifacts/" + chunked + "/versions/1":
			w.(http.Flusher).Flush()
			_, _ = w.Write(file)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	r := &readbackRun{api: newAPI(srv.URL, "token", 1), pool: pool}
	read := seedRead{Number: 1, Representation: "bytes", Mime: "application/json", Bytes: int64(len(file)), Source: "object", Served: true}
	for _, row := range []struct {
		id         string
		difference string
	}{
		{compressed, ""},
		{whole, ""},
		{short, fmt.Sprintf("%d bytes (Content-Length ), and the shape gives %d", len(file)-100, len(file))},
		{chunked, fmt.Sprintf("%d bytes (Content-Length ), and the shape gives %d", len(file), len(file))},
	} {
		r.differences = nil
		r.checkDownload(ctx, row.id, artifactRef{"issue", "PRJA-1", "file-1"}, read)
		switch {
		case row.difference == "" && len(r.differences) > 0:
			t.Errorf("the download of %s reads back as %q, want no difference", row.id, r.differences)
		case row.difference != "" && (len(r.differences) != 1 || !strings.HasSuffix(r.differences[0], row.difference)):
			t.Errorf("the download of %s reads back as %q, want the one difference %q", row.id, r.differences, row.difference)
		case row.difference != "":
			t.Logf("negative control: %s", r.differences[0])
		}
	}
}

// testSkeletonOf builds a 200 application/json skeleton of body for a test.
func testSkeletonOf(t *testing.T, body string, newest int) answerSkeleton {
	t.Helper()
	s, err := skeletonOf(http.StatusOK, "application/json", false, []byte(body), newest)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestTheReadbackListsAMovedDocumentsDifferencesAndFailsAnUnmovedOne holds the moved mark and
// skeleton comparison to guards 1 and 2 of
// dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394:
// (a) where production's skeleton of a document differs from the census on its version count (and
// approval state), the entry is marked moved, its differences are listed apart (MOVED) and the
// comparison passes with zero failing differences;
// (b) negative control: the exact same skeleton differences on an unmoved target (where production
// agrees with the census and only the stack differs) are not marked moved and fail the comparison.
func TestTheReadbackListsAMovedDocumentsDifferencesAndFailsAnUnmovedOne(t *testing.T) {
	t.Parallel()
	const (
		prodBody  = `{"id":"11111111-0000-4000-8000-000000000001","kind":"doc","version_count":3,"latest_version":3,"markdown":"production version three!","unsettled":false,"version":3,"approval":{"state":"approved","latest_version":3,"version":3}}`
		stackBody = `{"id":"22222222-0000-4000-8000-000000000001","kind":"doc","version_count":2,"latest_version":2,"markdown":"census version two!!","unsettled":false,"version":2,"approval":{"state":"stale","latest_version":2,"version":1}}`
		sameBody  = `{"id":"22222222-0000-4000-8000-000000000002","kind":"doc","version_count":1,"latest_version":1,"approval":{"state":"draft","latest_version":1}}`
	)
	targets := issueReadsTargets{Artifacts: map[string]seededArtifact{
		"doc-1": {ID: "22222222-0000-4000-8000-000000000001", OwnerKind: "issue", Owner: "PRJA-1", Slug: "doc-1", Newest: 2, Kind: "doc"},
	}}
	entries := []skeletonEntry{{
		Variant: "v2-artifact", Route: "/api/v2/artifacts/{id}", Path: "/api/v2/artifacts/{id}", Query: "include=text",
		TargetKind: targetArtifact, Credential: credentialAgent, Target: readTarget{Artifact: "doc-1"},
		ExpectedStatus: http.StatusOK, From: "production",
		Skeleton: testSkeletonOf(t, prodBody, 0),
	}}
	// 9 unmoved companion entries keep 1 moved entry at 10.0% (at most movedCap).
	sameArtifacts := []seedArtifact{}
	for i := 2; i <= 10; i++ {
		name := fmt.Sprintf("doc-%d", i)
		id := fmt.Sprintf("22222222-0000-4000-8000-%012d", i)
		targets.Artifacts[name] = seededArtifact{ID: id, OwnerKind: "issue", Owner: "PRJA-1", Slug: name, Newest: 1, Kind: "doc"}
		sameArtifacts = append(sameArtifacts, seedArtifact{
			Name: name, Filename: name + ".md", Kind: "doc", Versions: 1,
			Facts: &seedArtifactFacts{Approval: &seedApproval{}},
		})
		entries = append(entries, skeletonEntry{
			Variant: "v2-artifact", Route: "/api/v2/artifacts/{id}", Path: "/api/v2/artifacts/{id}",
			TargetKind: targetArtifact, Credential: credentialAgent, Target: readTarget{Artifact: name},
			ExpectedStatus: http.StatusOK, From: "production",
			Skeleton: testSkeletonOf(t, sameBody, 0),
		})
	}
	get := func(_ context.Context, path string, _ who) (int, http.Header, []byte, error) {
		body := sameBody
		if strings.Contains(path, "000000000001") {
			body = stackBody
		}
		return http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(body), nil
	}

	// (a) Moved: census has 2 versions and stale approval; production moved to 3 versions and approved.
	movedShapes := []seedShape{{Key: "PRJA-1", Artifacts: append([]seedArtifact{{
		Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Versions: 2,
		Facts: &seedArtifactFacts{Approval: &seedApproval{Latest: &seedReview{reviewFacts: reviewFacts{State: "approved", Behind: 1}}}},
	}}, sameArtifacts...)}}
	gotMoved, err := compareStackSkeletons(context.Background(), get, entries, targets, nil, newMovedCensus(movedShapes, writesFile{}).moved)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotMoved.differences) != 0 {
		t.Fatalf("(a) moved document failed with differences: %q", gotMoved.differences)
	}
	if err := gotMoved.movedShareError(); err != nil {
		t.Fatalf("(a) moved share error = %v, want nil (1 of 10 = 10.0%%)", err)
	}
	if gotMoved.movedTargets != 1 || gotMoved.movedDifferences != 3 || len(gotMoved.moved) != 4 {
		t.Fatalf("(a) moved = targets:%d diffs:%d lines:%q, want 1 target, 3 differences, 4 MOVED lines",
			gotMoved.movedTargets, gotMoved.movedDifferences, gotMoved.moved)
	}
	for _, want := range []string{"moved since the census:", "$.version_count: production {count=3}, census {count=2}", "$.approval.state: production {enum=approved}, census {enum=stale}"} {
		if !strings.Contains(gotMoved.moved[0], want) {
			t.Errorf("(a) MOVED header line = %q, want %q", gotMoved.moved[0], want)
		}
	}
	joinedMoved := strings.Join(gotMoved.moved[1:], "\n")
	for _, want := range []string{"$.approval.state:", "$.markdown:", "$.version_count:"} {
		if !strings.Contains(joinedMoved, want) {
			t.Errorf("(a) MOVED difference lines lack %q:\n%s", want, joinedMoved)
		}
	}

	// (b) Negative control: census matches production (3 versions, approved); only the stack is off.
	// Production did not move, so the exact same 3 differences must fail and nothing is marked moved.
	unmovedShapes := []seedShape{{Key: "PRJA-1", Artifacts: append([]seedArtifact{{
		Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Versions: 3,
		Facts: &seedArtifactFacts{Approval: &seedApproval{Latest: &seedReview{reviewFacts: reviewFacts{State: "approved", Behind: 0}}}},
	}}, sameArtifacts...)}}
	gotUnmoved, err := compareStackSkeletons(context.Background(), get, entries, targets, nil, newMovedCensus(unmovedShapes, writesFile{}).moved)
	if err != nil {
		t.Fatal(err)
	}
	if gotUnmoved.movedTargets != 0 || len(gotUnmoved.moved) != 0 {
		t.Fatalf("(b) negative control marked unmoved target moved: targets=%d lines=%q", gotUnmoved.movedTargets, gotUnmoved.moved)
	}
	if len(gotUnmoved.differences) != 3 {
		t.Fatalf("(b) negative control differences = %q, want the 3 failing differences", gotUnmoved.differences)
	}
	t.Logf("(b) negative control (unmoved document, same differences): %q", gotUnmoved.differences)
}

// TestTheReadbackKeepsCountAndFileSourceChecksOnAMovedTarget holds guard 2 of
// dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394: on a moved target, only
// the skeleton-difference failure is skipped; the count checks holding the seeded stack to the
// census (checkIssues, checkArtifacts) and the file-source check (object vs row in Postgres)
// still fail whenever the stack disagrees with the census.
func TestTheReadbackKeepsCountAndFileSourceChecksOnAMovedTarget(t *testing.T) {
	pool := loopTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		create table public.artifacts (id uuid primary key);
		create table public.artifact_versions (id uuid primary key default gen_random_uuid(), artifact_id uuid not null, number integer not null, content bytea)`); err != nil {
		t.Fatal(err)
	}
	const (
		docID  = "6f6f6f6f-0000-4000-8000-000000000001"
		fileID = "6f6f6f6f-0000-4000-8000-000000000002"
	)
	for _, id := range []string{docID, fileID} {
		if _, err := pool.Exec(ctx, `insert into public.artifacts values ($1)`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into public.artifact_versions (artifact_id, number, content) values ($1, 1, null), ($1, 2, null), ($2, 1, null)`, docID, fileID); err != nil {
		t.Fatal(err)
	}
	fileBody := []byte("stored in object store")
	issueArtifactCount := 2
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/issues/PRJA-1":
			arts := strings.TrimSuffix(strings.Repeat(`{},`, issueArtifactCount), ",")
			_, _ = fmt.Fprintf(w, `{"key":"PRJA-1","comment_count":0,"artifacts":[%s],"children":[],"blocks":[]}`, arts)
		case "/api/v1/issues/PRJA-1/asks":
			_, _ = fmt.Fprint(w, `[]`)
		case "/api/v1/artifacts/" + fileID + "/versions/1":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", `attachment; filename="file-2.bin"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(fileBody)))
			_, _ = w.Write(fileBody)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	shapes := []seedShape{{
		Key: "PRJA-1",
		Artifacts: []seedArtifact{
			{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 2},
			{Name: "file-2", Filename: "file-2.bin", Kind: "file", Versions: 1,
				Reads: []seedRead{{Number: 1, Representation: "bytes", Mime: "application/octet-stream", Bytes: int64(len(fileBody)), Source: "object", Served: true}}},
		},
	}}
	targets := issueReadsTargets{Artifacts: map[string]seededArtifact{
		"doc-1":  {ID: docID, OwnerKind: "issue", Owner: "PRJA-1", Slug: "doc-1", Newest: 2, Kind: "doc"},
		"file-2": {ID: fileID, OwnerKind: "issue", Owner: "PRJA-1", Slug: "file-2", Newest: 1, Kind: "file"},
	}}
	// Verify both doc-1 and PRJA-1 are genuinely marked moved by production vs census.
	census := newMovedCensus(shapes, writesFile{})
	movedDoc := skeletonEntry{
		Variant: "v1-artifact", Route: "/api/v1/artifacts/{id}", Path: "/api/v1/artifacts/{id}",
		TargetKind: targetArtifact, ExpectedStatus: http.StatusOK, From: "production",
		Target:   readTarget{Artifact: "doc-1"},
		Skeleton: testSkeletonOf(t, `{"id":"x","kind":"doc","versions":[{},{},{}]}`, 0),
	}
	movedIssue := skeletonEntry{
		Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", Path: "/api/v1/issues/{key}",
		TargetKind: targetIssue, ExpectedStatus: http.StatusOK, From: "production",
		Target:   readTarget{Issue: "PRJA-1"},
		Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","artifacts":[{},{},{}],"children":[],"open_asks":[],"labels":[],"claim":null}`, 0),
	}
	if len(census.moved(movedDoc).reasons) == 0 || len(census.moved(movedIssue).reasons) == 0 {
		t.Fatalf("expected moved marks for doc-1 (%v) and PRJA-1 (%v)", census.moved(movedDoc), census.moved(movedIssue))
	}

	// Positive control: stack matches census counts and file source -> 0 differences.
	r := &readbackRun{api: newAPI(srv.URL, "token", 1), pool: pool, shapes: shapes, targets: targets}
	if err := r.checkIssues(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.checkArtifacts(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.differences) != 0 {
		t.Fatalf("stack matching census failed count/source checks: %q", r.differences)
	}

	// Negative control 1: moved document's version count on the stack is off from the census (1 vs 2).
	if _, err := pool.Exec(ctx, `delete from public.artifact_versions where artifact_id = $1 and number = 2`, docID); err != nil {
		t.Fatal(err)
	}
	r.differences = nil
	if err := r.checkArtifacts(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.differences) != 1 || !strings.Contains(r.differences[0], "PRJA-1/doc-1 versions: 1, and the shape gives 2") {
		t.Fatalf("(c) negative control 1 (moved doc version count off) = %q, want versions 1 vs 2", r.differences)
	}
	t.Logf("(c) negative control 1 (moved doc version count off): %s", r.differences[0])
	if _, err := pool.Exec(ctx, `insert into public.artifact_versions (artifact_id, number, content) values ($1, 2, null)`, docID); err != nil {
		t.Fatal(err)
	}

	// Negative control 2: file-source check on the moved issue fails when stored in row instead of object.
	if _, err := pool.Exec(ctx, `update public.artifact_versions set content = '\x01' where artifact_id = $1 and number = 1`, fileID); err != nil {
		t.Fatal(err)
	}
	r.differences = nil
	if err := r.checkArtifacts(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.differences) != 1 || !strings.Contains(r.differences[0], "served from the row, and production's from the object") {
		t.Fatalf("(c) negative control 2 (moved issue file source off) = %q, want row vs object", r.differences)
	}
	t.Logf("(c) negative control 2 (moved issue file source off): %s", r.differences[0])

	// Negative control 3: moved issue's artifact count on the stack is off from the census (1 vs 2).
	issueArtifactCount = 1
	r.differences = nil
	if err := r.checkIssues(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.differences) != 1 || !strings.Contains(r.differences[0], "PRJA-1 /api/v1/issues/PRJA-1 .artifacts: 1, and the shape gives 2") {
		t.Fatalf("(c) negative control 3 (moved issue artifact count off) = %q, want 1 vs 2", r.differences)
	}
	t.Logf("(c) negative control 3 (moved issue artifact count off): %s", r.differences[0])
}

// TestTheReadbackCapsTheMovedShareAtTenPercent holds guard 3 of
// dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394: 10 moved targets of 100
// skeleton entries (10.0%) passes, and 11 moved of 100 (11.0%, negative control) fails naming
// the share.
func TestTheReadbackCapsTheMovedShareAtTenPercent(t *testing.T) {
	t.Parallel()
	const (
		censusBody = `{"id":"x","kind":"doc","version_count":2}`
		movedBody  = `{"id":"x","kind":"doc","version_count":3}`
	)
	censusSkel := testSkeletonOf(t, censusBody, 0)
	movedSkel := testSkeletonOf(t, movedBody, 0)
	get := func(_ context.Context, _ string, _ who) (int, http.Header, []byte, error) {
		return http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(censusBody), nil
	}
	for _, row := range []struct {
		name       string
		movedCount int
		wantErr    bool
		wantShare  string
	}{
		{"10 of 100 moved passes at the 10% cap", 10, false, "10.0%"},
		{"negative control: 11 of 100 moved fails naming the share", 11, true, "11.0%"},
	} {
		var artifacts []seedArtifact
		targets := issueReadsTargets{Artifacts: map[string]seededArtifact{}}
		entries := make([]skeletonEntry, 0, 100)
		for i := 1; i <= 100; i++ {
			name := fmt.Sprintf("doc-%d", i)
			id := fmt.Sprintf("33333333-0000-4000-8000-%012d", i)
			artifacts = append(artifacts, seedArtifact{Name: name, Filename: name + ".md", Kind: "doc", Versions: 2})
			targets.Artifacts[name] = seededArtifact{ID: id, OwnerKind: "issue", Owner: "PRJA-1", Slug: name, Newest: 2, Kind: "doc"}
			skel := censusSkel
			if i <= row.movedCount {
				skel = movedSkel
			}
			entries = append(entries, skeletonEntry{
				Variant: "v2-artifact", Route: "/api/v2/artifacts/{id}", Path: "/api/v2/artifacts/{id}",
				TargetKind: targetArtifact, Credential: credentialAgent, Target: readTarget{Artifact: name},
				ExpectedStatus: http.StatusOK, From: "production", Skeleton: skel,
			})
		}
		shapes := []seedShape{{Key: "PRJA-1", Artifacts: artifacts}}
		compared, err := compareStackSkeletons(context.Background(), get, entries, targets, nil, newMovedCensus(shapes, writesFile{}).moved)
		if err != nil {
			t.Fatal(err)
		}
		if len(compared.differences) != 0 {
			t.Fatalf("%s: unexpected failing skeleton differences: %q", row.name, compared.differences)
		}
		if compared.movedTargets != row.movedCount || compared.movedShare() != row.wantShare {
			t.Fatalf("%s: movedTargets=%d share=%s, want %d and %s", row.name, compared.movedTargets, compared.movedShare(), row.movedCount, row.wantShare)
		}
		shareErr := compared.movedShareError()
		switch {
		case !row.wantErr && shareErr != nil:
			t.Errorf("%s: movedShareError = %v, want nil", row.name, shareErr)
		case row.wantErr && (shareErr == nil || !strings.Contains(shareErr.Error(), row.wantShare) || !strings.Contains(shareErr.Error(), "10%")):
			t.Errorf("%s: movedShareError = %v, want an error naming %s and 10%%", row.name, shareErr, row.wantShare)
		case row.wantErr:
			t.Logf("%s: %v", row.name, shareErr)
		}
	}
}

// TestMovedCensusLiveFields holds movedCensus.moved to every live field named in
// dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394 and confirms that entries
// carrying none of their variant's live fields (coverage, steps, version reads, recorded misses,
// downloads, census-built session lists) are never marked moved.
func TestMovedCensusLiveFields(t *testing.T) {
	t.Parallel()
	liveHolder := "live"
	unresponsiveHolder := "unresponsive"
	shapes := []seedShape{
		{
			Key: "PRJA-1", Children: 2, OwnComments: 3, OpenAsks: 1,
			Claim: &seedClaim{Kind: "session", Holder: "session-1"},
			Facts: &seedIssueFacts{
				issueFacts: issueFacts{Labels: 2},
				Claim:      &seedFactsClaim{Holder: &liveHolder},
				Children:   []seedChildGroup{{childGroupFacts: childGroupFacts{N: 1, Status: "done"}}, {childGroupFacts: childGroupFacts{N: 1, Status: "in_progress"}}},
			},
			Artifacts: []seedArtifact{
				{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 4,
					Facts: &seedArtifactFacts{Approval: &seedApproval{Latest: &seedReview{reviewFacts: reviewFacts{State: "approved", Behind: 1}}}}},
				{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Versions: 2,
					Facts: &seedArtifactFacts{Approval: &seedApproval{Request: &seedApprovalRequest{}}}},
			},
		},
		{
			Key: "PRJA-2", Children: 0, OwnComments: 0, OpenAsks: 0,
			Claim: &seedClaim{Kind: "session", Holder: "session-2"},
			Facts: &seedIssueFacts{
				issueFacts: issueFacts{Labels: 0},
				Claim:      &seedFactsClaim{Holder: &unresponsiveHolder},
			},
			Artifacts: []seedArtifact{
				{Name: "doc-3", Filename: "doc-3.md", Kind: "doc", Primary: true, Versions: 1,
					Facts: &seedArtifactFacts{Approval: &seedApproval{}}},
			},
		},
		{
			// PRJA-3 had one open ask at the census; the writes upload one more open ask block (doc-4),
			// which a later capture read. One of its two children is claimed by a session whose
			// origin holds a session_title.
			Key: "PRJA-3", Children: 2, OpenAsks: 1, CensusOpenAsks: new(1),
			Facts: &seedIssueFacts{
				Children: []seedChildGroup{
					{childGroupFacts: childGroupFacts{N: 1, Status: "done"}},
					{childGroupFacts: childGroupFacts{N: 1, Status: "in_progress"},
						Claim: actor{"id": "session-9", "kind": "session", "origin": map[string]any{"cwd": "cwd-9", "session_title": "title-9"}}},
				},
			},
			Artifacts: []seedArtifact{{Name: "doc-4", Filename: "doc-4.md", Kind: "doc", Primary: true, Versions: 1}},
		},
	}
	// doc-1 has 1 open ask block uploaded by writes (so census total open asks = 1 + 1 = 2) and is marked Moved in writes.json.
	writes := writesFile{Documents: []writesDocument{
		{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1",
			Newest: writesText{Number: 4, Bytes: 100, Blocks: []writesBlock{{Type: "ask", Bytes: 100}}},
			Asks:   []writesAsk{{State: "open"}}, Moved: true},
		{Artifact: "doc-2", OwnerKind: "issue", Owner: "PRJA-1",
			Newest: writesText{Number: 2, Bytes: 100}, Moved: false},
		{Artifact: "doc-4", OwnerKind: "issue", Owner: "PRJA-3",
			Newest: writesText{Number: 1, Bytes: 100, Blocks: []writesBlock{{Type: "ask", Bytes: 100}}},
			Asks:   []writesAsk{{State: "open"}}},
	}}
	census := newMovedCensus(shapes, writes)
	downloadLen := int64(512)
	for _, tc := range []struct {
		name      string
		entry     skeletonEntry
		wantMoved string // empty means must NOT be moved
	}{
		{
			name: "v1-issue-read matching census is unmoved",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","comment_count":3,"labels":["a","b"],"open_asks":[{},{}],
					"children":[{"status":"done"},{"status":"in_progress"}],
					"artifacts":[{"kind":"doc","versions":[{},{},{},{}],"approval":{"state":"stale"}},{"kind":"doc","versions":[{},{}],"approval":{"state":"awaiting"}}],
					"claim":{"actor":{"kind":"session"}},"holder_state":"live","last_seen":"2026-12-04T00:00:00Z","takeable_at":null}`, 0),
			},
		},
		{
			name: "v1-issue-read whose open asks and children's claims match the census is unmoved",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-3"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-3","open_asks":[{}],"artifacts":[{"kind":"doc","versions":[{}]}],
					"children":[{"status":"done"},{"status":"in_progress","claim":{"actor":{"id":"s","kind":"session","origin":{"cwd":"c","session_title":"t"}}}}]}`, 0),
			},
		},
		{
			name: "v1-issue-read with open asks past the census's, counted with a later capture's, is moved",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-3"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-3","open_asks":[{},{}],"artifacts":[{"kind":"doc","versions":[{}]}],
					"children":[{"status":"done"},{"status":"in_progress","claim":{"actor":{"id":"s","kind":"session","origin":{"cwd":"c","session_title":"t"}}}}]}`, 0),
			},
			wantMoved: "$.open_asks",
		},
		{
			name: "v1-issue-read whose child's claim lost a key of its actor's origin is moved",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-3"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-3","open_asks":[{}],"artifacts":[{"kind":"doc","versions":[{}]}],
					"children":[{"status":"done"},{"status":"in_progress","claim":{"actor":{"id":"s","kind":"session","origin":{"cwd":"c"}}}}]}`, 0),
			},
			wantMoved: "$.children[].claim.actor.origin.session_title",
		},
		{
			name: "v1-issue-read whose unclaimed child became claimed is moved",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-3"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-3","open_asks":[{}],"artifacts":[{"kind":"doc","versions":[{}]}],
					"children":[{"status":"done","claim":{"actor":{"id":"u","kind":"user"}}},{"status":"in_progress","claim":{"actor":{"id":"s","kind":"session","origin":{"cwd":"c","session_title":"t"}}}}]}`, 0),
			},
			wantMoved: "$.children[].claim",
		},
		{
			name: "v1-issue-summary whose documents' newest versions match the census is unmoved",
			entry: skeletonEntry{
				Variant: "v1-issue-summary", Route: "/api/v1/issues/{key}/summary", TargetKind: targetIssue, From: "production",
				Target:   readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"documents":[{"latest_version":4},{"latest_version":2}]}`, 0),
			},
		},
		{
			name: "v1-issue-summary whose document's newest version moved",
			entry: skeletonEntry{
				Variant: "v1-issue-summary", Route: "/api/v1/issues/{key}/summary", TargetKind: targetIssue, From: "production",
				Target:   readTarget{Issue: "PRJA-2"},
				Skeleton: testSkeletonOf(t, `{"documents":[{"latest_version":null}]}`, 0),
			},
			wantMoved: "$.documents[].latest_version",
		},
		{
			name: "v1-issue-read claim holder moved from live to gone",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","comment_count":3,"labels":["a","b"],"open_asks":[{},{}],
					"children":[{"status":"done"},{"status":"in_progress"}],
					"artifacts":[{"kind":"doc","versions":[{},{},{},{}],"approval":{"state":"stale"}},{"kind":"doc","versions":[{},{}],"approval":{"state":"awaiting"}}],
					"claim":{"actor":{"kind":"session"}},"holder_state":"gone","last_seen":null,"takeable_at":"2026-12-04T00:00:00Z"}`, 0),
			},
			wantMoved: "$.takeable_at",
		},
		{
			name: "v1-issue-read claim holder moved from unresponsive to live",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-2"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-2","labels":[],"open_asks":[],"children":[],
					"artifacts":[{"kind":"doc","versions":[{}],"approval":{"state":"draft"}}],
					"claim":{"actor":{"kind":"session"}},"holder_state":"live","last_seen":"2026-12-04T00:00:00Z","takeable_at":null}`, 0),
			},
			wantMoved: "$.takeable_at",
		},
		{
			name: "v1-issue-read claim released",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-2"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-2","labels":[],"open_asks":[],"children":[],
					"artifacts":[{"kind":"doc","versions":[{}],"approval":{"state":"draft"}}],
					"claim":null,"holder_state":null,"last_seen":null,"takeable_at":null}`, 0),
			},
			wantMoved: "$.claim",
		},
		{
			name: "v1-issue-read comment added to 0-comment issue",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-2"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-2","comment_count":1,"labels":[],"open_asks":[],"children":[],
					"artifacts":[{"kind":"doc","versions":[{}],"approval":{"state":"draft"}}],
					"claim":{"actor":{"kind":"session"}},"holder_state":"unresponsive","last_seen":"2026-12-04T00:00:00Z","takeable_at":"2026-12-04T01:00:00Z"}`, 0),
			},
			wantMoved: "$.comment_count",
		},
		{
			name: "v1-issue-read open asks moved",
			entry: skeletonEntry{
				Variant: "v1-issue-read", Route: "/api/v1/issues/{key}", TargetKind: targetIssue, From: "production",
				Target: readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","comment_count":3,"labels":["a","b"],"open_asks":[{}],
					"children":[{"status":"done"},{"status":"in_progress"}],
					"artifacts":[{"kind":"doc","versions":[{},{},{},{}],"approval":{"state":"stale"}},{"kind":"doc","versions":[{},{}],"approval":{"state":"awaiting"}}],
					"claim":{"actor":{"kind":"session"}},"holder_state":"live","last_seen":"2026-12-04T00:00:00Z","takeable_at":null}`, 0),
			},
			wantMoved: "$.open_asks",
		},
		{
			name: "v2-boot-read labels moved",
			entry: skeletonEntry{
				Variant: "v2-boot-read", Route: "/api/v2/issues/{key}", TargetKind: targetIssue, From: "production",
				Target:   readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","labels":["a","b","c"],"claim":{"actor":{"kind":"session"}}}`, 0),
			},
			wantMoved: "$.labels",
		},
		{
			name: "v2-children-read child status moved",
			entry: skeletonEntry{
				Variant: "v2-children-read", Route: "/api/v2/issues/{key}", TargetKind: targetIssue, From: "production",
				Target:   readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","labels":["a","b"],"children":[{"status":"done"},{"status":"done"}],"claim":{"actor":{"kind":"session"}}}`, 0),
			},
			wantMoved: "$.children[].status",
		},
		{
			name: "v1-issue-summary documents moved",
			entry: skeletonEntry{
				Variant: "v1-issue-summary", Route: "/api/v1/issues/{key}/summary", TargetKind: targetIssue, From: "production",
				Target:   readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","documents":[{},{},{}]}`, 0),
			},
			wantMoved: "$.documents",
		},
		{
			name: "v2-artifact-versions total moved",
			entry: skeletonEntry{
				Variant: "v2-artifact-versions", Route: "/api/v2/artifacts/{id}/versions", TargetKind: targetArtifact, From: "production",
				Target:   readTarget{Artifact: "doc-2"},
				Skeleton: testSkeletonOf(t, `{"items":[{},{},{}],"total":3}`, 0),
			},
			wantMoved: "$.total",
		},
		{
			name: "v2-artifact approval state moved without version change",
			entry: skeletonEntry{
				Variant: "v2-artifact", Route: "/api/v2/artifacts/{id}", TargetKind: targetArtifact, From: "production",
				Target:   readTarget{Artifact: "doc-2"},
				Skeleton: testSkeletonOf(t, `{"id":"x","kind":"doc","version_count":2,"approval":{"state":"approved"}}`, 0),
			},
			wantMoved: "$.approval.state",
		},
		{
			name: "v1-artifact-text marked moved by writes.json",
			entry: skeletonEntry{
				Variant: "v1-artifact-text", Route: "/api/v1/artifacts/{id}/text", TargetKind: targetArtifact, From: "production",
				Target:   readTarget{Artifact: "doc-1"},
				Skeleton: testSkeletonOf(t, `{"markdown":"newer version","unsettled":false,"version":5}`, 4),
			},
			wantMoved: "writes.json:",
		},
		{
			name: "negative control: v1-artifact-text unmoved in writes.json",
			entry: skeletonEntry{
				Variant: "v1-artifact-text", Route: "/api/v1/artifacts/{id}/text", TargetKind: targetArtifact, From: "production",
				Target:   readTarget{Artifact: "doc-2"},
				Skeleton: testSkeletonOf(t, `{"markdown":"same version","unsettled":false,"version":2}`, 2),
			},
		},
		{
			name: "negative control: v1-artifact-version of a moved doc is never marked moved",
			entry: skeletonEntry{
				Variant: "v1-artifact-version", Route: "/api/v1/artifacts/{id}/versions/{number}", TargetKind: targetArtifact, From: "production",
				Target:   readTarget{Artifact: "doc-1", Number: 3},
				Skeleton: testSkeletonOf(t, `{"number":3,"markdown":"old version"}`, 0),
			},
		},
		{
			name: "negative control: v1-issue-coverage holds no live field",
			entry: skeletonEntry{
				Variant: "v1-issue-coverage", Route: "/api/v1/issues/{key}/coverage", TargetKind: targetIssue, From: "production",
				Target:   readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"issue":"PRJA-1","has_plan":true,"requirements":[],"gaps":[]}`, 0),
			},
		},
		{
			name: "negative control: v1-issue-steps holds no live field",
			entry: skeletonEntry{
				Variant: "v1-issue-steps", Route: "/api/v1/issues/{key}/steps", TargetKind: targetIssue, From: "production",
				Target:   readTarget{Issue: "PRJA-1"},
				Skeleton: testSkeletonOf(t, `{"issue":"PRJA-1","tasks":[]}`, 0),
			},
		},
		{
			name: "negative control: recorded miss (from=status) is never moved",
			entry: skeletonEntry{
				Variant: "v1-issue-artifact-miss", Route: "/api/v1/issues/{key}/artifacts/{slug}", TargetKind: targetOwnerRef, From: "status",
				Target:   readTarget{OwnerKind: "issue", Owner: "PRJA-1", Ref: "doc-1", Spelling: "slug"},
				Skeleton: answerSkeleton{Status: http.StatusNotFound},
			},
		},
		{
			name: "negative control: download (no JSON nodes) is never moved",
			entry: skeletonEntry{
				Variant: "v1-artifact-version", Route: "/api/v1/artifacts/{id}/versions/{number}", TargetKind: targetArtifact, From: "production",
				Target:   readTarget{Artifact: "doc-1", Number: 1},
				Skeleton: answerSkeleton{Status: http.StatusOK, ContentType: "application/octet-stream", Length: &downloadLen},
			},
		},
		{
			name: "negative control: census-built session list is never moved",
			entry: skeletonEntry{
				Variant: "v2-session-artifacts", Route: "/api/v2/agents/{session_id}/artifacts", TargetKind: targetOwnerList, From: "census",
				Target:   readTarget{OwnerKind: "session", Owner: "session-1"},
				Skeleton: answerSkeleton{Status: http.StatusOK, Partial: true, Nodes: map[string]map[string]int{"$": {"object": 1}, "$.total": {"count=99": 1}}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := census.moved(tc.entry).reasons
			switch {
			case tc.wantMoved == "" && len(got) > 0:
				t.Errorf("marked moved %q, want unmoved", got)
			case tc.wantMoved != "" && (len(got) == 0 || !strings.Contains(strings.Join(got, "; "), tc.wantMoved)):
				t.Errorf("moved = %q, want one containing %q", got, tc.wantMoved)
			}
		})
	}
}

// coverageRequirement is one requirement of a coverage answer a test makes: its text's length and
// the checks and plan tasks serving it.
type coverageRequirement struct{ text, checks, planTasks int }

// coverageAnswer is the JSON of a coverage answer with a plan of requirements, its gaps as the
// server gives them (issueCoverage: a requirement no check serves one, and with a plan one no plan
// task serves another).
func coverageAnswer(t *testing.T, requirements ...coverageRequirement) string {
	t.Helper()
	type requirement struct {
		BlockID   string   `json:"block_id"`
		Ref       string   `json:"ref"`
		Text      string   `json:"text"`
		Checks    int      `json:"checks"`
		PlanTasks int      `json:"plan_tasks"`
		Gaps      []string `json:"gaps"`
	}
	answer := struct {
		Issue        string        `json:"issue"`
		SpecArtifact string        `json:"spec_artifact_id"`
		HasPlan      bool          `json:"has_plan"`
		Requirements []requirement `json:"requirements"`
		Gaps         []string      `json:"gaps"`
	}{Issue: "PRJA-1", SpecArtifact: "spec", HasPlan: true, Requirements: []requirement{}, Gaps: []string{}}
	for i, r := range requirements {
		row := requirement{BlockID: "r" + strconv.Itoa(i), Ref: "dispatch://PRJA-1/spec#b-r" + strconv.Itoa(i), Text: strings.Repeat("w", r.text),
			Checks: r.checks, PlanTasks: r.planTasks, Gaps: []string{}}
		if r.checks == 0 {
			row.Gaps = append(row.Gaps, "no check")
		}
		if r.planTasks == 0 {
			row.Gaps = append(row.Gaps, "no plan task")
		}
		for _, gap := range row.Gaps {
			answer.Gaps = append(answer.Gaps, row.BlockID+" "+gap)
		}
		answer.Requirements = append(answer.Requirements, row)
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestTheReadbackListsACoverageTargetsEditedTextsAlone holds the coverage mark
// (movedCensus.coverageMoved, dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394
// as dispatch://INFRA-7290/comment/982b759f-916c-4b20-9971-9aa86add9fdf extends it) and the
// skeleton comparison to a coverage target: where the skeleton capture's requirement text lengths
// differ from writes.json's (two readings of production), the target is marked moved and the
// stack's difference of the texts is listed apart, as are its differences in the number of
// requirements or in their gaps where the two readings differ on those too. Its negative controls:
// texts the two readings agree on are no mark, so the stack's difference of them fails; and with the
// texts moved, a difference of the stack's in the number of requirements or in their gaps that the
// two readings agree on still fails (text moved, count off: fails).
func TestTheReadbackListsACoverageTargetsEditedTextsAlone(t *testing.T) {
	t.Parallel()
	type req = coverageRequirement
	for _, row := range []struct {
		name                    string
		skeleton, writes, stack []req
		moved                   bool
		listed, failing         []string
	}{
		{"text moved: listed", []req{{282, 1, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}},
			true, []string{"$.requirements[].text"}, nil},
		{"negative control, texts the readings agree on: fails", []req{{701, 1, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}}, []req{{702, 1, 1}, {567, 1, 1}},
			false, nil, []string{"$.requirements[].text"}},
		{"negative control, text moved, count off: fails", []req{{282, 1, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}, {100, 1, 1}},
			true, nil, []string{"$.requirements"}},
		{"text and count moved: listed", []req{{282, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}},
			true, []string{"$.requirements"}, nil},
		{"negative control, text moved, gaps off: fails", []req{{282, 1, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}}, []req{{701, 0, 1}, {567, 1, 1}},
			true, []string{"$.requirements[].text"}, []string{"$.gaps", "$.requirements[].gaps"}},
		{"text and gaps moved: listed", []req{{282, 0, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}}, []req{{701, 1, 1}, {567, 1, 1}},
			true, []string{"$.gaps", "$.requirements[].gaps", "$.requirements[].text"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := skeletonEntry{Variant: "v1-issue-coverage", Route: coverageRoute, Path: coverageRoute, TargetKind: targetIssue,
				Credential: credentialAgent, Target: readTarget{Issue: "PRJA-1"}, ExpectedStatus: http.StatusOK, From: "production",
				Skeleton: testSkeletonOf(t, coverageAnswer(t, row.skeleton...), 0)}
			stack := coverageAnswer(t, row.stack...)
			get := func(_ context.Context, _ string, _ who) (int, http.Header, []byte, error) {
				return http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(stack), nil
			}
			captured := writesCoverage{Issue: "PRJA-1", HasPlan: true}
			for _, r := range row.writes {
				captured.Requirements = append(captured.Requirements, writesRequirement{Checks: r.checks, PlanTasks: r.planTasks, TextBytes: r.text})
			}
			census := newMovedCensus([]seedShape{{Key: "PRJA-1"}}, writesFile{Coverage: []writesCoverage{captured}})
			compared, err := compareStackSkeletons(context.Background(), get, []skeletonEntry{entry}, issueReadsTargets{}, nil, census.moved)
			if err != nil {
				t.Fatal(err)
			}
			name := entry.Variant + " " + targetText(entry.Target) + " "
			paths := func(lines []string) []string {
				var out []string
				for _, l := range lines {
					if path, _, ok := strings.Cut(strings.TrimPrefix(l, name), ": "); ok && !strings.Contains(path, "moved since the census") {
						out = append(out, path)
					}
				}
				slices.Sort(out)
				return out
			}
			if moved := compared.movedTargets == 1; moved != row.moved || !slices.Equal(paths(compared.moved), row.listed) || !slices.Equal(paths(compared.differences), row.failing) {
				t.Fatalf("moved %t, listed %q, failing %q; want moved %t, listed the paths %q and failing %q",
					moved, compared.moved, compared.differences, row.moved, row.listed, row.failing)
			}
			if len(row.failing) > 0 {
				t.Logf("%s: %q", row.name, compared.differences)
			}
		})
	}
}

// TestTheReadbackMovesACoverageTargetWhoseSpecMoved holds the coverage mark's spec rule: a coverage
// target whose spec production wrote past the census's newest (writes.json's moved text target)
// is moved for every path, since the writes upload the census's newest, whose requirements the
// later versions changed; so the stack's fewer requirements are listed apart. Its negative control:
// the same spec not moved, whose fewer requirements fail.
func TestTheReadbackMovesACoverageTargetWhoseSpecMoved(t *testing.T) {
	t.Parallel()
	type req = coverageRequirement
	five := []req{{1758, 1, 1}, {1673, 3, 1}, {2405, 3, 1}, {348, 1, 0}, {638, 1, 0}}
	for _, row := range []struct {
		name  string
		moved bool
	}{
		{"a spec production wrote past the census's newest: listed", true},
		{"negative control, the spec not moved: fails", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := skeletonEntry{Variant: "v1-issue-coverage", Route: coverageRoute, Path: coverageRoute, TargetKind: targetIssue,
				Credential: credentialAgent, Target: readTarget{Issue: "PRJA-1"}, ExpectedStatus: http.StatusOK, From: "production",
				Skeleton: testSkeletonOf(t, coverageAnswer(t, five...), 0)}
			stack := coverageAnswer(t, five[:3]...)
			get := func(_ context.Context, _ string, _ who) (int, http.Header, []byte, error) {
				return http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(stack), nil
			}
			captured := writesCoverage{Issue: "PRJA-1", HasPlan: true}
			for _, r := range five {
				captured.Requirements = append(captured.Requirements, writesRequirement{Checks: r.checks, PlanTasks: r.planTasks, TextBytes: r.text})
			}
			shapes := []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 14}}}}
			writes := writesFile{Coverage: []writesCoverage{captured},
				Documents: []writesDocument{{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Moved: row.moved}}}
			compared, err := compareStackSkeletons(context.Background(), get, []skeletonEntry{entry}, issueReadsTargets{}, nil, newMovedCensus(shapes, writes).moved)
			if err != nil {
				t.Fatal(err)
			}
			if moved := compared.movedTargets == 1; moved != row.moved || (len(compared.differences) == 0) != row.moved {
				t.Fatalf("moved %t, listed %q, failing %q; want moved %t and failing none only where moved",
					moved, compared.moved, compared.differences, row.moved)
			}
			if !row.moved {
				t.Logf("%s: %q", row.name, compared.differences)
			}
		})
	}
}

// TestTheReadbackCountsThePlanTheWritesAddedToEachIssue holds the read-back's counts to
// targets.json's added: the writes gave PRJA-1 and PRJA-2 each a plan.md, which the server slugs
// plan-md on both, so targets.json's artifacts, keyed by slug, holds one plan-md; counted from
// added, each issue's v1 read answers its shape's documents and its own added ones, and the
// project's v1 list the shape's non-spec documents and all three added, which is no difference.
// Its negative controls: added holding only the one plan-md the slug-keyed artifacts held (run 13's
// PRJK-264 and PRJK) leaves PRJA-1's plan.md and one of the project's uncounted; and an extra
// document no entry of added records fails the issue and its project.
func TestTheReadbackCountsThePlanTheWritesAddedToEachIssue(t *testing.T) {
	t.Parallel()
	added := []addedArtifact{
		{OwnerKind: "issue", Owner: "PRJA-1", Name: "plan.md", Slug: "plan-md", ID: "8c8c8c8c-0000-4000-8000-000000000001"},
		{OwnerKind: "issue", Owner: "PRJA-2", Name: "plan.md", Slug: "plan-md", ID: "8c8c8c8c-0000-4000-8000-000000000002"},
		{OwnerKind: "issue", Owner: "PRJA-2", Name: "coverage-checks-prja-2", Slug: "coverage-checks-prja-2", ID: "8c8c8c8c-0000-4000-8000-000000000003"},
	}
	shapes := []seedShape{
		{Key: "PRJA-1", Artifacts: []seedArtifact{{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 1},
			{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Versions: 1}}},
		{Key: "PRJA-2", Artifacts: []seedArtifact{{Name: "doc-3", Filename: "doc-3.md", Kind: "doc", Primary: true, Versions: 1}}},
	}
	// targets.json's artifacts by slug: the plan-md the writes read last, PRJA-2's, stands for both.
	artifacts := map[string]seededArtifact{}
	for _, a := range added {
		artifacts[a.Slug] = seededArtifact{ID: a.ID, OwnerKind: a.OwnerKind, Owner: a.Owner, Slug: a.Slug, Filename: a.Name, Newest: 1, Kind: "doc"}
	}
	stack := map[string]int{"PRJA-1": 3, "PRJA-2": 3, "PRJA": 4}
	for _, row := range []struct {
		name        string
		answered    map[string]int
		added       []addedArtifact
		differences []string
	}{
		{"each issue's plan.md counted", stack, added, nil},
		{"negative control: the one plan-md the slug-keyed artifacts held", stack, added[1:], []string{
			"PRJA-1 /api/v1/issues/PRJA-1 .artifacts: 3, and the shape gives 2", "PRJA /api/v1/projects/PRJA/artifacts: 4 artifacts, and the shapes give 3"}},
		{"negative control: an extra document no entry of added records", map[string]int{"PRJA-1": 4, "PRJA-2": 3, "PRJA": 5}, added, []string{
			"PRJA-1 /api/v1/issues/PRJA-1 .artifacts: 4, and the shape gives 3", "PRJA /api/v1/projects/PRJA/artifacts: 5 artifacts, and the shapes give 4"}},
	} {
		list := func(n int) string { return "[" + strings.TrimSuffix(strings.Repeat("{},", n), ",") + "]" }
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch key := strings.TrimPrefix(r.URL.Path, "/api/v1/issues/"); {
			case r.URL.Path == "/api/v1/projects/PRJA/artifacts":
				_, _ = fmt.Fprint(w, list(row.answered["PRJA"]))
			case strings.HasSuffix(key, "/asks"):
				_, _ = fmt.Fprint(w, `[]`)
			case row.answered[key] > 0:
				_, _ = fmt.Fprintf(w, `{"key":%q,"comment_count":0,"artifacts":%s,"children":[],"blocks":[]}`, key, list(row.answered[key]))
			default:
				http.NotFound(w, r)
			}
		}))
		r := &readbackRun{api: newAPI(srv.URL, "token", 1), shapes: shapes,
			targets: issueReadsTargets{Artifacts: artifacts, Added: row.added}}
		for _, check := range []func(context.Context) error{r.checkIssues, r.checkLists} {
			if err := check(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		srv.Close()
		if !slices.Equal(r.differences, row.differences) {
			t.Errorf("%s: the read-back finds %q, want %q", row.name, r.differences, row.differences)
		} else if len(row.differences) > 0 {
			t.Logf("%s: %q", row.name, r.differences)
		}
	}
}

// TestTheSkeletonComparisonTakesOutTheDocumentsTheWritesAdded holds the skeleton comparison to
// targets.json's added (dispatch://INFRA-7290/comment/a6e59b82-066c-4961-91f7-7d72a64cbd45): the
// writes added plan.md and coverage-checks-prja-1 to PRJA-1 and plan.md to PRJA-4, and each stack
// answer that lists their owner's documents has them taken out by their ids before its skeleton is
// taken, so it agrees with production's: PRJA-1's v1 read ($.artifacts) and v2 list ($.items, $.total
// lowered), PRJA's v1 list ($[]), whose plan.md of PRJA-2, a production document of the same name,
// is kept, and PRJA-4's v2 page, past which its plan.md stands ($.total lowered alone); PRJA-2's
// summary, of an issue the writes added nothing to, keeps its plan.md. Each such target is named
// with its count, and the comparison counts the targets and the documents taken out. Its negative
// controls: PRJA-3's v1 list holding a document added does not record fails as an extra document;
// and with no added every answer the writes added to fails.
func TestTheSkeletonComparisonTakesOutTheDocumentsTheWritesAdded(t *testing.T) {
	t.Parallel()
	const plan1, checks1, plan4 = "9d9d9d9d-0000-4000-8000-000000000001", "9d9d9d9d-0000-4000-8000-000000000002", "9d9d9d9d-0000-4000-8000-000000000004"
	added := []addedArtifact{
		{OwnerKind: "issue", Owner: "PRJA-1", Name: "plan.md", Slug: "plan-md", ID: plan1},
		{OwnerKind: "issue", Owner: "PRJA-1", Name: "coverage-checks-prja-1", Slug: "coverage-checks-prja-1", ID: checks1},
		{OwnerKind: "issue", Owner: "PRJA-4", Name: "plan.md", Slug: "plan-md", ID: plan4},
	}
	document := func(id, name, role string) string {
		row := fmt.Sprintf(`{"id":%q,"name":%q,"slug":%q,"kind":"doc"`, id, name, strings.ReplaceAll(name, ".", "-"))
		if role != "" {
			row += fmt.Sprintf(`,"role":%q`, role)
		}
		return row + "}"
	}
	list := func(documents ...string) string { return "[" + strings.Join(documents, ",") + "]" }
	page := func(limit, total int, documents ...string) string {
		return fmt.Sprintf(`{"items":%s,"total":%d,"limit":%d,"offset":0}`, list(documents...), total, limit)
	}
	spec1, doc2, plan2, spec3, extra3, spec4 := document("s-1", "doc-1.md", ""), document("s-2", "doc-2.md", ""), document("s-p2", "plan.md", "plan"),
		document("s-3", "doc-3.md", ""), document("s-x3", "plan.md", "plan"), document("s-4", "doc-4.md", "")
	// PRJA-4's plan.md stands past its page of one, so no answer here holds it.
	added1, added2 := document(plan1, "plan.md", "plan"), document(checks1, "coverage-checks-prja-1", "")
	issue := func(variant, route, key string) skeletonEntry {
		return skeletonEntry{Variant: variant, Route: route, Path: route, TargetKind: targetIssue,
			Credential: credentialAgent, Target: readTarget{Issue: key}, ExpectedStatus: http.StatusOK, From: "production"}
	}
	owned := func(variant, route, path, kind, owner, query string) skeletonEntry {
		return skeletonEntry{Variant: variant, Route: route, Path: path, Query: query, TargetKind: targetOwnerList,
			Credential: credentialAgent, Target: readTarget{OwnerKind: kind, Owner: owner}, ExpectedStatus: http.StatusOK, From: "production"}
	}
	type answered struct {
		entry             skeletonEntry
		production, stack string
	}
	answers := []answered{
		{issue("v1-issue-read", "/api/v1/issues/{key}", "PRJA-1"),
			`{"key":"PRJA-1","artifacts":` + list(spec1) + `}`, `{"key":"PRJA-1","artifacts":` + list(spec1, added1, added2) + `}`},
		{owned("v2-issue-artifacts", "/api/v2/issues/{key}/artifacts", "/api/v2/issues/{key}/artifacts", "issue", "PRJA-1", ""),
			page(50, 1, spec1), page(50, 3, spec1, added1, added2)},
		{owned("v1-project-artifacts", "/api/v1/projects/{key}/artifacts", "/api/v1/projects/{project}/artifacts", "project", "PRJA", ""),
			list(doc2, plan2), list(doc2, plan2, added1, added2)},
		{issue("v1-issue-summary", "/api/v1/issues/{key}/summary", "PRJA-2"),
			`{"key":"PRJA-2","documents":` + list(doc2, plan2) + `}`, `{"key":"PRJA-2","documents":` + list(doc2, plan2) + `}`},
		{owned("v1-issue-artifacts", "/api/v1/issues/{key}/artifacts", "/api/v1/issues/{key}/artifacts", "issue", "PRJA-3", ""),
			list(spec3), list(spec3, extra3)},
		{owned("v2-issue-artifacts", "/api/v2/issues/{key}/artifacts", "/api/v2/issues/{key}/artifacts", "issue", "PRJA-4", "limit=1"),
			page(1, 1, spec4), page(1, 2, spec4)},
	}
	entries := make([]skeletonEntry, len(answers))
	stack := map[string]string{}
	for index, a := range answers {
		entries[index] = a.entry
		entries[index].Skeleton = testSkeletonOf(t, a.production, 0)
		path, _, err := fillPath(a.entry.Path, a.entry.TargetKind, a.entry.Target, issueReadsTargets{})
		if err != nil {
			t.Fatal(err)
		}
		if a.entry.Query != "" {
			path += "?" + a.entry.Query
		}
		stack[path] = a.stack
	}
	get := func(_ context.Context, path string, _ who) (int, http.Header, []byte, error) {
		body, ok := stack[path]
		if !ok {
			return http.StatusNotFound, http.Header{}, nil, nil
		}
		return http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(body), nil
	}
	compared, err := compareStackSkeletons(context.Background(), get, entries, issueReadsTargets{Added: added}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(compared.differences) != 1 || !strings.HasPrefix(compared.differences[0], `v1-issue-artifacts {"owner_kind":"issue","owner":"PRJA-3"} $: production {array[1]}, the stack {array[2]}`) {
		t.Errorf("the comparison finds the differences %q, want PRJA-3's extra document alone", compared.differences)
	} else {
		t.Logf("negative control, a document no entry of added records: %q", compared.differences)
	}
	wantAdded := []string{
		`v1-issue-read {"issue":"PRJA-1"}: 2 documents`,
		`v2-issue-artifacts {"owner_kind":"issue","owner":"PRJA-1"}: 2 documents`,
		`v1-project-artifacts {"owner_kind":"project","owner":"PRJA"}: 2 documents`,
		`v2-issue-artifacts {"owner_kind":"issue","owner":"PRJA-4"} ?limit=1: 0 documents`,
	}
	if len(compared.added) != len(wantAdded) || compared.addedTargets != 4 || compared.addedDocuments != 7 {
		t.Fatalf("the comparison names %q, %d targets and %d documents taken out, want the 4 targets of %q and 7 documents",
			compared.added, compared.addedTargets, compared.addedDocuments, wantAdded)
	}
	for index, want := range wantAdded {
		if !strings.HasPrefix(compared.added[index], want) {
			t.Errorf("the line of target %d is %q, want one beginning %q", index+1, compared.added[index], want)
		}
	}
	for index, want := range map[int]string{1: "its $.total lowered by 2", 3: "its $.total lowered by 1"} {
		if !strings.HasSuffix(compared.added[index], want) {
			t.Errorf("the line of target %d is %q, want one ending %q", index+1, compared.added[index], want)
		}
	}
	t.Logf("%q; %s", compared.added, compared.addedText())

	unrecorded, err := compareStackSkeletons(context.Background(), get, entries, issueReadsTargets{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	failing := map[string]bool{}
	for _, difference := range unrecorded.differences {
		target, _, _ := strings.Cut(difference, " $")
		failing[target] = true
	}
	wantFailing := map[string]bool{
		`v1-issue-read {"issue":"PRJA-1"}`: true, `v2-issue-artifacts {"owner_kind":"issue","owner":"PRJA-1"}`: true,
		`v1-project-artifacts {"owner_kind":"project","owner":"PRJA"}`: true, `v1-issue-artifacts {"owner_kind":"issue","owner":"PRJA-3"}`: true,
		`v2-issue-artifacts {"owner_kind":"issue","owner":"PRJA-4"} ?limit=1`: true,
	}
	if !maps.Equal(failing, wantFailing) || unrecorded.addedTargets != 0 {
		t.Fatalf("with no added the comparison finds %q and takes out of %d targets, want every target but PRJA-2's failing and none taken out",
			unrecorded.differences, unrecorded.addedTargets)
	}
	t.Logf("negative control, no added: %q", unrecorded.differences)
}

// TestTheReadbackMovesAnIssueWhoseOwnStatusMoved holds the moved mark to an issue's own status, a
// live field as its children's statuses are
// (dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394, extended by
// dispatch://INFRA-7290/comment/a6e59b82-066c-4961-91f7-7d72a64cbd45): where production's skeleton
// of PRJA-1's boot and children reads gives $.status in_progress and the census needs_review, each is
// marked moved and the stack's needs_review is listed apart, failing nothing (run 13's PRJC-2854).
// Its negative control is a census that gives production's status: no mark, and the stack's
// needs_review fails each read.
func TestTheReadbackMovesAnIssueWhoseOwnStatusMoved(t *testing.T) {
	t.Parallel()
	entries := []skeletonEntry{
		{Variant: "v2-boot-read", Route: "/api/v2/issues/{key}", Path: "/api/v2/issues/{key}", Query: "exclude=artifacts", TargetKind: targetIssue,
			Credential: credentialAgent, Target: readTarget{Issue: "PRJA-1"}, ExpectedStatus: http.StatusOK, From: "production",
			Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","status":"in_progress","labels":[]}`, 0)},
		{Variant: "v2-children-read", Route: "/api/v2/issues/{key}", Path: "/api/v2/issues/{key}", Query: "exclude=artifacts&include=children", TargetKind: targetIssue,
			Credential: credentialAgent, Target: readTarget{Issue: "PRJA-1"}, ExpectedStatus: http.StatusOK, From: "production",
			Skeleton: testSkeletonOf(t, `{"key":"PRJA-1","status":"in_progress","labels":[],"children":[]}`, 0)},
	}
	get := func(_ context.Context, path string, _ who) (int, http.Header, []byte, error) {
		body := `{"key":"PRJA-1","status":"needs_review","labels":[]}`
		if strings.Contains(path, "include=children") {
			body = `{"key":"PRJA-1","status":"needs_review","labels":[],"children":[]}`
		}
		return http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(body), nil
	}
	for _, row := range []struct {
		name, census string
		moved        bool
	}{
		{"its status moved since the census: listed", "needs_review", true},
		{"negative control, the census gives production's status: fails", "in_progress", false},
	} {
		shapes := []seedShape{{Key: "PRJA-1", Facts: &seedIssueFacts{issueFacts: issueFacts{Status: row.census}}}}
		compared, err := compareStackSkeletons(context.Background(), get, entries, issueReadsTargets{}, nil, newMovedCensus(shapes, writesFile{}).moved)
		if err != nil {
			t.Fatal(err)
		}
		difference := "$.status: production {enum=in_progress}, the stack {enum=needs_review}"
		if row.moved {
			if compared.movedTargets != 2 || len(compared.differences) != 0 || compared.movedDifferences != 2 ||
				!strings.Contains(compared.moved[0], "moved since the census: $.status: production {enum=in_progress}, census {enum=needs_review}") {
				t.Errorf("%s: moved %d (%q), failing %q; want both reads moved by their status and its difference listed apart",
					row.name, compared.movedTargets, compared.moved, compared.differences)
			}
			continue
		}
		if compared.movedTargets != 0 || len(compared.differences) != 2 || !strings.HasSuffix(compared.differences[0], difference) || !strings.HasSuffix(compared.differences[1], difference) {
			t.Errorf("%s: moved %d (%q), failing %q; want no mark and each read's %s failing", row.name, compared.movedTargets, compared.moved, compared.differences, difference)
			continue
		}
		t.Logf("%s: %q", row.name, compared.differences)
	}
}
