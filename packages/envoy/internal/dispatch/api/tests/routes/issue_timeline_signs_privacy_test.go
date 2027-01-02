//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestIssueTimelineHidesARepositorysPullSignWithRowSecurityOn(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	key := seedTimelineSizeSign(t, tour)
	private := tour.Project(t)
	linked := apitest.CreateIssue(t, tour.Handler, map[string]string{"project": private, "title": "Private link"}, "alice")
	apitest.SeedExec(t, tour.Database, "make the repository the private project's default",
		`update projects set default_repo = 'example/widgets' where key = $1`, private)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	const issueForm = "GET /api/v2/issues/{key}"
	roles := new(atomic.Pointer[storetest.RequestRoles])
	roles.Store(&storetest.RequestRoles{})
	handler := testserver.WatchedRoutesOnRequests(t, tour.Database, tour.Served, roles, issueForm)
	read := func(reader string) signTimelineAnswer {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, timelineRequest(t, key, reader))
		roles.Swap(&storetest.RequestRoles{}).Require(t, reader, store.RequestRole)
		return timelineOf[signTimelineAnswer](t, apitest.WantStatus(t, reader, response, http.StatusOK))
	}

	owner := read("alice")
	visible := signTimelineTaskByKey(t, owner, "work")
	if owner.SignsIncomplete || visible.Large == nil || visible.Large.Repo != "example/widgets" || visible.Large.Number != 7 ||
		visible.SentBack == nil || *visible.SentBack != 1 {
		t.Fatalf("the owner must see the seeded pull sign and one failed check: %+v", owner)
	}
	reader := read("bob")
	hidden := signTimelineTaskByKey(t, reader, "work")
	if reader.SignsIncomplete || hidden.Large != nil || hidden.Slow != nil || hidden.SentBack == nil || *hidden.SentBack != 1 {
		t.Fatalf("the reader must get a complete answer with no sign for the private repository and one failed check, got %+v", hidden)
	}

	apitest.SeedExec(t, tour.Database, "give the repository's former name to the private project",
		`update projects set default_repo = 'example/old-widgets' where key = $1`, private)
	apitest.SeedExec(t, tour.Database, "leave the measured merges under the private former name",
		`update pull_request_heads
			set pull_repository_id = 11, repo = case when state = 'merged' then 'example/old-widgets' else repo end
			where repo = 'example/widgets'`)
	reader = read("bob")
	hidden = signTimelineTaskByKey(t, reader, "work")
	if reader.SignsIncomplete || hidden.Large != nil || hidden.SentBack == nil || *hidden.SentBack != 1 {
		t.Fatalf("the private former name changed the reader's signs or count: %+v", hidden)
	}

	apitest.SeedExec(t, tour.Database, "store the same number of measured merges under the current name", `
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, pull_created_at, merged_at,
			file_counts, file_counts_head_sha, file_counts_base_ref, pull_repository_id)
		select 'example/widgets', number + 1000, head_sha, base_ref, state, pull_created_at, merged_at,
			file_counts, file_counts_head_sha, file_counts_base_ref, pull_repository_id
		from pull_request_heads where repo = 'example/old-widgets' and state = 'merged'`)
	reader = read("bob")
	if work := signTimelineTaskByKey(t, reader, "work"); reader.SignsIncomplete || work.Large == nil || work.SentBack == nil || *work.SentBack != 1 {
		t.Fatalf("the reader must get a sign from the current name and keep the failed check count: %+v", work)
	}

	apitest.SeedExec(t, tour.Database, "leave the repository unassigned",
		`update projects set default_repo = null where key = $1`, private)
	apitest.SeedExec(t, tour.Database, "link the pull from a private issue",
		`insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/example/widgets/pull/7', 'url')`, linked.Key)
	owner = read("alice")
	if work := signTimelineTaskByKey(t, owner, "work"); owner.SignsIncomplete || work.Large == nil {
		t.Fatalf("owner lost the pull sign when the private issue linked it: %+v", work)
	}
	reader = read("bob")
	hidden = signTimelineTaskByKey(t, reader, "work")
	if reader.SignsIncomplete || hidden.Large != nil || hidden.SentBack == nil || *hidden.SentBack != 1 {
		t.Fatalf("a pull linked from a private issue changed the reader's signs or count: %+v", hidden)
	}
}
