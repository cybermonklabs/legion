//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestIssueTimelineHidesARepositorysPullSignWithRowSecurityOn(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	key := seedTimelineSizeSign(t, tour)
	const writer = "outside-timeline-writer"
	at := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour).Truncate(time.Second)
	writeAsSession(t, tour, key, "comment.created", writer, "", at)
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
		body := apitest.WantStatus(t, reader, response, http.StatusOK)
		spans := timelineOf[timelineOutsideAnswer](t, body).OutsideWrites
		if !slices.ContainsFunc(spans, func(span timelineOutsideSpan) bool {
			return span.Session == writer && span.From.Equal(at) && span.To.Equal(at) && span.Writes == 1
		}) {
			t.Fatalf("%s did not see the outside session's single write under row security: %+v", reader, spans)
		}
		return timelineOf[signTimelineAnswer](t, body)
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
	for _, concealed := range []struct {
		name   string
		hide   string
		reveal string
	}{
		{"stored issue", `update pull_request_heads set issue_key = $1 where repo = 'example/widgets' and number = 2050`,
			`update pull_request_heads set issue_key = null where repo = 'example/widgets' and number = 2050 and issue_key = $1`},
		{"linked issue", `insert into issue_external_links (issue_key, url, kind)
			values ($1, 'https://www.github.com/example/widgets.git/issues/2050#issuecomment-1', 'url')`,
			`delete from issue_external_links where issue_key = $1 and url = 'https://www.github.com/example/widgets.git/issues/2050#issuecomment-1'`},
		{"title mention", `update pull_request_heads set title = 'Fix ' || $1 where repo = 'example/widgets' and number = 2050`,
			`update pull_request_heads set title = '' where repo = 'example/widgets' and number = 2050 and title = 'Fix ' || $1`},
		{"branch mention", `update pull_request_heads set head_ref = 'work/' || lower($1)
			where repo = 'example/widgets' and number = 2050`,
			`update pull_request_heads set head_ref = '' where repo = 'example/widgets' and number = 2050 and head_ref = 'work/' || lower($1)`},
	} {
		t.Run(concealed.name+" hides a merged sample", func(t *testing.T) {
			apitest.SeedExec(t, tour.Database, "hide one of the 50 measured merges", concealed.hide, linked.Key)
			full := read("alice")
			if work := signTimelineTaskByKey(t, full, "work"); full.SignsIncomplete || work.Large == nil {
				t.Fatalf("the owner must still have 50 samples: %+v", full)
			}
			restricted := read("bob")
			if work := signTimelineTaskByKey(t, restricted, "work"); restricted.SignsIncomplete || work.Large != nil ||
				work.SentBack == nil || *work.SentBack != 1 {
				t.Errorf("the reader has 49 visible samples and one failed check: %+v", restricted)
			}
			apitest.SeedExec(t, tour.Database, "restore the measured merge's sight", concealed.reveal, linked.Key)
			restricted = read("bob")
			if work := signTimelineTaskByKey(t, restricted, "work"); restricted.SignsIncomplete || work.Large == nil {
				t.Errorf("the reader must get a sign again with 50 visible samples: %+v", restricted)
			}
		})
	}
	t.Run("only recent merges supply the minimum sample", func(t *testing.T) {
		before := read("bob")
		if work := signTimelineTaskByKey(t, before, "work"); before.SignsIncomplete || work.Large == nil {
			t.Fatalf("the 50 recent merges must give the reader a sign: %+v", work)
		}
		move := func(days int) {
			apitest.SeedExec(t, tour.Database, "move one merge while preserving its time to merge", `
				update pull_request_heads
				set merged_at = merged_at + $1::int * interval '1 day',
					pull_created_at = pull_created_at + $1::int * interval '1 day'
				where repo = 'example/widgets' and number = 2050`, days)
		}
		move(-100)
		t.Cleanup(func() { move(100) })
		restricted := read("bob")
		if work := signTimelineTaskByKey(t, restricted, "work"); restricted.SignsIncomplete || work.Large != nil {
			t.Errorf("the reader with 49 recent merges should have no size sign: %+v", work)
		}
	})
	t.Run("a hidden sample cannot change a visible fit", func(t *testing.T) {
		before := signTimelineTaskByKey(t, read("bob"), "work").Large
		if before == nil {
			t.Fatal("the 50 visible samples must give the reader a sign")
		}
		apitest.SeedExec(t, tour.Database, "put 151 hidden merges ahead of the 50 visible samples", `
			insert into pull_request_heads (repo, number, issue_key, head_sha, base_ref, state, pull_created_at,
				merged_at, file_counts, file_counts_head_sha, file_counts_base_ref, pull_repository_id)
			select repo, 2050 + n, $1, head_sha, base_ref, state, pull_created_at, merged_at + n * interval '1 second',
				array[750, 250, 50]::bigint[], file_counts_head_sha, file_counts_base_ref, pull_repository_id
			from pull_request_heads cross join generate_series(1, 151) n
			where repo = 'example/widgets' and number = 2050`, linked.Key)
		t.Cleanup(func() {
			apitest.SeedExec(t, tour.Database, "remove the hidden sample rows", `
				delete from pull_request_heads where repo = 'example/widgets' and number between 2051 and 2201`)
		})
		for _, delay := range []int{0, 100} {
			apitest.SeedExec(t, tour.Database, "change one hidden merge's duration",
				`update pull_request_heads set merged_at = merged_at + $1::int * interval '1 hour'
					where repo = 'example/widgets' and number = 2051`, delay)
			restricted := read("bob")
			if work := signTimelineTaskByKey(t, restricted, "work"); restricted.SignsIncomplete || work.Large == nil || work.Large.Ratio != before.Ratio {
				t.Errorf("the hidden merges changed the visible fit from %+v to %+v", before, work.Large)
			}
		}
	})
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
