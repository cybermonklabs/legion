package api

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func projectReferenceID(number int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", number)
}

func projectReferencePages(t *testing.T, handler http.Handler, query url.Values) []model.Artifact {
	t.Helper()
	var artifacts []model.Artifact
	for offset := 0; ; {
		query.Set("limit", "200")
		query.Set("offset", strconv.Itoa(offset))
		target := "/api/v2/projects/REF/artifacts?" + query.Encode()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		listed := decodeBody[page[model.Artifact]](t, response)
		wantCount := min(200, max(0, listed.Total-offset))
		if listed.Limit != 200 || listed.Offset != offset || len(listed.Items) != wantCount {
			t.Fatalf("GET %s: page limit=%d offset=%d items=%d total=%d, want limit=200 offset=%d items=%d",
				target, listed.Limit, listed.Offset, len(listed.Items), listed.Total, offset, wantCount)
		}
		artifacts = append(artifacts, listed.Items...)
		offset += len(listed.Items)
		if offset >= listed.Total {
			return artifacts
		}
	}
}

func projectReferenceIDs(artifacts []model.Artifact) []string {
	ids := make([]string, len(artifacts))
	for index := range artifacts {
		ids[index] = artifacts[index].ID
	}
	return ids
}

func TestTheProjectReferenceFilterMatchesTheUnlinkedList(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "REF")
	issue := createReferenceAPIIssue(t, handler, "REF")
	seedExec(t, database, "project reference collisions", `
		insert into artifacts (id, project_key, issue_key, slug, name, kind, created_by, created_at)
		select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'REF',
		       case when n = 14 then $1::text end, slug, name, kind, '{"kind":"user","id":"alice"}',
		       '2026-01-02T03:04:05Z'::timestamptz
		from (values
			(1, 'notes-md', 'notes.md', 'doc'),
			(2, 'archive-bin', 'archive.bin', 'file'),
			(3, 'diagram-png', 'diagram.png', 'image'),
			(4, 'retired-md', 'retired.md', 'doc'),
			(5, 'deleted-md', 'deleted.md', 'doc'),
			(6, '00000000-0000-4000-8000-000000000001', 'uuid-shaped.md', 'doc'),
			(7, 'shared-name', 'other.md', 'doc'),
			(8, 'named-shared', 'shared-name', 'doc'),
			(9, 'duplicate-1', 'duplicate.md', 'doc'),
			(10, 'duplicate-2', 'duplicate.md', 'doc'),
			(11, 'same-file', 'notes.md', 'file'),
			(12, 'same-image', 'notes.md', 'image'),
			(13, 'retired-shared', 'notes.md', 'doc'),
			(14, 'issue-notes', 'notes.md', 'doc'),
			(15, 'deleted-duplicate-1', 'deleted-duplicate.md', 'doc'),
			(16, 'deleted-duplicate-2', 'deleted-duplicate.md', 'doc'),
			(17, 'encoded-name', 'name & + ? = .md', 'doc'),
			(18, 'literal-none', 'none', 'doc'),
			(19, 'retired-deleted', 'notes.md', 'doc')
		) fixture(n, slug, name, kind)
		order by n desc`, issue.Key)
	for _, number := range []int{4, 13, 19} {
		retireTestDocument(t, database, projectReferenceID(number))
	}
	for _, number := range []int{5, 15, 16, 19} {
		markDeleted(t, database, projectReferenceID(number), 1)
	}

	for _, inclusive := range []bool{false, true} {
		legacyTarget := "/api/v1/projects/REF/artifacts?unlinked=true&include_deleted=" + strconv.FormatBool(inclusive)
		legacyResponse := dispatchRequest(t, handler, http.MethodGet, legacyTarget, nil, "alice")
		if legacyResponse.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", legacyTarget, legacyResponse.Code, legacyResponse.Body.String())
		}
		legacy := decodeBody[[]model.Artifact](t, legacyResponse)
		for _, row := range []struct {
			reference string
			live      []int
			deleted   []int
		}{
			{reference: "notes-md", live: []int{1}},
			{reference: "notes.md", live: []int{1, 11, 12}},
			{reference: projectReferenceID(1), live: []int{1, 6}},
			{reference: "archive.bin", live: []int{2}},
			{reference: "archive-bin", live: []int{2}},
			{reference: projectReferenceID(2), live: []int{2}},
			{reference: "diagram.png", live: []int{3}},
			{reference: "diagram-png", live: []int{3}},
			{reference: projectReferenceID(3), live: []int{3}},
			{reference: "retired-md"},
			{reference: "retired.md"},
			{reference: projectReferenceID(4)},
			{reference: "deleted-md", deleted: []int{5}},
			{reference: "deleted.md", deleted: []int{5}},
			{reference: projectReferenceID(5), deleted: []int{5}},
			{reference: "shared-name", live: []int{7, 8}},
			{reference: "duplicate.md", live: []int{9, 10}},
			{reference: "issue-notes"},
			{reference: projectReferenceID(14)},
			{reference: "deleted-duplicate.md", deleted: []int{15, 16}},
			{reference: "name & + ? = .md", live: []int{17}},
			{reference: "none", live: []int{18}},
			{reference: "retired-deleted"},
			{reference: projectReferenceID(19)},
			{reference: "missing"},
			{reference: "Notes.md"},
		} {
			t.Run(fmt.Sprintf("%s/include_deleted=%t", row.reference, inclusive), func(t *testing.T) {
				numbers := row.live
				if inclusive && len(row.deleted) > 0 {
					numbers = row.deleted
				}
				want := make([]string, len(numbers))
				for index, number := range numbers {
					want[index] = projectReferenceID(number)
				}
				var matching []model.Artifact
				for _, artifact := range legacy {
					if artifact.ID == row.reference || artifact.Slug == row.reference || artifact.Name == row.reference {
						matching = append(matching, artifact)
					}
				}
				if ids := projectReferenceIDs(matching); !slices.Equal(ids, want) {
					t.Fatalf("the v1 unlinked list matches %v, want %v", ids, want)
				}
				got := projectReferencePages(t, handler, url.Values{
					"issue": {"none"}, "reference": {row.reference}, "include_deleted": {strconv.FormatBool(inclusive)},
				})
				t.Logf("reference=%q include_deleted=%t v1=%v v2=%v", row.reference, inclusive, want, projectReferenceIDs(got))
				if ids := projectReferenceIDs(got); !slices.Equal(ids, want) {
					t.Fatalf("the v2 reference list matches %v, want %v", ids, want)
				}
				for index := range got {
					if !reflect.DeepEqual(got[index].DeletedAt, matching[index].DeletedAt) ||
						!reflect.DeepEqual(got[index].DeletedBy, matching[index].DeletedBy) {
						t.Errorf("%s: v2 deletion %v by %+v, v1 deletion %v by %+v", got[index].ID,
							got[index].DeletedAt, got[index].DeletedBy, matching[index].DeletedAt, matching[index].DeletedBy)
					}
				}
			})
		}
	}

	for _, row := range []struct {
		slug string
		want []string
	}{
		{slug: "archive.bin"},
		{slug: "diagram.png"},
		{slug: "retired-md", want: []string{projectReferenceID(4)}},
		{slug: projectReferenceID(1), want: []string{projectReferenceID(6)}},
		{slug: "shared-name", want: []string{projectReferenceID(7), projectReferenceID(8)}},
	} {
		got := projectReferencePages(t, handler, url.Values{"issue": {"none"}, "slug": {row.slug}})
		if ids := projectReferenceIDs(got); !slices.Equal(ids, row.want) {
			t.Errorf("slug=%q matches %v, want unchanged slug behavior %v", row.slug, ids, row.want)
		}
	}
	if got := projectReferencePages(t, handler, url.Values{
		"issue": {"none"}, "slug": {"retired-md"}, "reference": {"retired-md"}, "include_deleted": {"true"},
	}); len(got) != 0 {
		t.Errorf("slug=retired-md with reference=retired-md includes retired rows %v", projectReferenceIDs(got))
	}
}

func TestTheProjectReferenceFilterPagesEveryMatchingNameInListOrder(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "REF")
	seedExec(t, database, "205 documents with one file name", `
		insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'REF',
		       'duplicate-' || n, 'paged.md', 'doc', '{"kind":"user","id":"alice"}',
		       '2026-01-02T03:04:05Z'::timestamptz + (n % 2) * interval '1 second'
		from generate_series(1, 205) n order by n desc`)
	seedExec(t, database, "an unrelated document", `
		insert into artifacts (project_key, slug, name, kind, created_by, created_at)
		values ('REF', 'unrelated', 'unrelated.md', 'doc', '{"kind":"user","id":"alice"}', '2026-01-02T03:04:05Z')`)
	markDeleted(t, database, projectReferenceID(205), 1)
	want := make([]string, 0, 205)
	for _, first := range []int{2, 1} {
		for number := first; number <= 205; number += 2 {
			want = append(want, projectReferenceID(number))
		}
	}
	for _, inclusive := range []bool{false, true} {
		expected := want
		if !inclusive {
			expected = want[:len(want)-1]
		}
		legacyTarget := "/api/v1/projects/REF/artifacts?unlinked=true&include_deleted=" + strconv.FormatBool(inclusive)
		legacyResponse := dispatchRequest(t, handler, http.MethodGet, legacyTarget, nil, "alice")
		if legacyResponse.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", legacyTarget, legacyResponse.Code, legacyResponse.Body.String())
		}
		var matching []model.Artifact
		for _, artifact := range decodeBody[[]model.Artifact](t, legacyResponse) {
			if artifact.Name == "paged.md" {
				matching = append(matching, artifact)
			}
		}
		if ids := projectReferenceIDs(matching); !slices.Equal(ids, expected) {
			t.Fatalf("the v1 list orders the matching names %v, want %v", ids, expected)
		}
		got := projectReferencePages(t, handler, url.Values{
			"issue": {"none"}, "reference": {"paged.md"}, "include_deleted": {strconv.FormatBool(inclusive)},
		})
		if ids := projectReferenceIDs(got); !slices.Equal(ids, expected) {
			t.Fatalf("the two v2 pages contain %v, want %v", ids, expected)
		}
		t.Logf("reference=paged.md include_deleted=%t v1=%v v2=%v", inclusive, expected, projectReferenceIDs(got))
	}
	refused := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/REF/artifacts?issue=none&reference=paged.md&limit=201", nil, "alice")
	if refused.Code != http.StatusBadRequest || responseCode(t, refused) != "INVALID_LIMIT" {
		t.Errorf("a reference page of 201: status=%d body=%s, want 400 INVALID_LIMIT", refused.Code, refused.Body.String())
	}
}

func TestTheProjectListKeepsItsUnfilteredSummaryBytes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "REF")
	seedExec(t, database, "an unversioned file", `
		insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		values ('00000000-0000-4000-8000-000000000001', 'REF', 'file-bin', 'file.bin', 'file',
		        '{"kind":"user","id":"alice"}', '2026-01-02T03:04:05Z')`)
	want := "{\"items\":[{\"id\":\"00000000-0000-4000-8000-000000000001\",\"issue_key\":null,\"project\":\"REF\",\"session_id\":null," +
		"\"ref_key\":\"REF/file-bin\",\"slug\":\"file-bin\",\"name\":\"file.bin\",\"kind\":\"file\",\"primary\":false," +
		"\"created_by\":{\"kind\":\"user\",\"id\":\"alice\"},\"created_at\":\"2026-01-02T03:04:05Z\"," +
		"\"latest_version\":null,\"latest_version_at\":null,\"latest_version_size\":null,\"version_count\":0,\"unsettled\":null}]," +
		"\"total\":1,\"limit\":50,\"offset\":0}\n"
	for _, query := range []string{"", "?issue=none", "?issue=none&slug=file-bin"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/REF/artifacts"+query, nil, "alice")
		if response.Code != http.StatusOK || response.Body.String() != want {
			t.Errorf("GET project artifacts%s: status=%d body=%s, want 200 and %s", query, response.Code, response.Body.String(), want)
		}
	}
}
