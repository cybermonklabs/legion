//go:build testhooks

package issues_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func newResolvedRig(t *testing.T, serving testserver.TestServerOptions) *testserver.LegionStatusRig {
	t.Helper()
	rig := testserver.NewLegionStatusRigOn(t, serving)
	apitest.CreateTestProject(t, rig.Handler, apitest.LegionOtherProject)
	return rig
}

// TestTheReadAndTheListResolveThePriorityFromTheNearestIssueAbove (R2): on the seed, GET
// /api/v1/issues/{key} and the listing of each issue's project answer each issue's own priority as
// seeded and the priority of the nearest issue above it that has one, in any project: C and G 0
// from A, C0 0 its own, M2 2 its own, M2c 2 from M2, M0c 0 from M0, Nc none, X 1 from Q. A walk of
// the root's priority alone answers M2c 0 and M0c 1, and fails those lines. In a chain made by
// direct SQL whose one priority is its root's P0, the issue 32 links below the root reads 0 from
// it, and the issue 33 links below reads none: the walk stops at parentDepthCap links. After a
// person's write of A's priority to 1, the next read of C and G answers 1 from A.
func TestTheReadAndTheListResolveThePriorityFromTheNearestIssueAbove(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "ACME", "OTHER", "DEEP")
	seed := testserver.SeedResolvedPriorities(t, handler, "ACME", "OTHER")
	for _, want := range seed.Wants() {
		project := "ACME"
		if want.Key == seed.Q {
			project = "OTHER"
		}
		seed.RequireReadsResolved(t, handler, project, want)
	}

	t.Run(fmt.Sprintf("a chain of %d links whose one priority is its root's", core.ParentDepthCapForTest+1), func(t *testing.T) {
		deepest := core.ParentDepthCapForTest + 2
		if _, err := database.Pool.Exec(context.Background(), `
			insert into issues (key, project_key, number, title, parent_key, priority, repo, created_by, rank)
			select 'DEEP-' || n, 'DEEP', n, 'Deep ' || n, case when n = 1 then null else 'DEEP-' || (n - 1) end,
			       case when n = 1 then 0 end, case when n = $1 then 'acme/deep' end,
			       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			from generate_series(1, $1::int) n
			order by n
		`, deepest); err != nil {
			t.Fatalf("insert a %d-link chain: %v", deepest-1, err)
		}
		root, atCap, past := "DEEP-1", fmt.Sprintf("DEEP-%d", deepest-1), fmt.Sprintf("DEEP-%d", deepest)
		chain := testserver.IssueNames{
			root:  "the chain's root",
			atCap: fmt.Sprintf("the issue %d links below the root", core.ParentDepthCapForTest),
			past:  fmt.Sprintf("the issue %d links below the root", core.ParentDepthCapForTest+1),
		}
		chain.RequireReadsResolved(t, handler, "DEEP", apitest.ResolvedWant{Key: atCap, Resolved: new(0), From: root})
		chain.RequireReadsResolved(t, handler, "DEEP", apitest.ResolvedWant{Key: past})
	})

	t.Run("after a person's write of A's priority to 1", func(t *testing.T) {
		apitest.RequireTaken(t, "a person's write of A's priority to 1", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+seed.A, map[string]any{"priority": 1}, "alice"), http.StatusOK)
		for _, key := range []string{seed.C, seed.G} {
			read := apitest.ReadResolved(t, handler, key)
			seed.RequireResolvedAs(t, "GET /api/v1/issues/{key} after A's write", apitest.ResolvedWant{Key: key, Resolved: new(1), From: seed.A},
				read.Priority, read.ResolvedPriority, read.PriorityFrom)
		}
	})
}

// TestTheListsPriorityFilterMatchesTheResolvedPriority (R3): on the seed's project, the listing's
// priority filter matches the priority each issue resolves to. priority=0 lists A, C, G, C0, M0
// and M0c; priority=1 lists B and X; priority=2 lists M2 and M2c; priority=none lists N and Nc; and
// priority=0&priority=none lists the union. Each issue a filter lists that it should not, and each
// it leaves out, fails a line of its own: a filter by the root's priority alone lists M2c under 0
// and M0c under 1, and fails those lines.
func TestTheListsPriorityFilterMatchesTheResolvedPriority(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "ACME", "OTHER")
	seed := testserver.SeedResolvedPriorities(t, handler, "ACME", "OTHER")
	zero := []string{seed.A, seed.C, seed.G, seed.C0, seed.M0, seed.M0c}
	none := []string{seed.N, seed.Nc}
	for _, filter := range []struct {
		query string
		want  []string
	}{
		{"priority=0", zero},
		{"priority=1", []string{seed.B, seed.X}},
		{"priority=2", []string{seed.M2, seed.M2c}},
		{"priority=none", none},
		{"priority=0&priority=none", slices.Concat(zero, none)},
	} {
		listed := []string{}
		for _, row := range apitest.ListResolved(t, handler, "project=ACME&"+filter.query) {
			listed = append(listed, row.Key)
		}
		for _, key := range filter.want {
			if !slices.Contains(listed, key) {
				t.Errorf("?project=ACME&%s leaves out %s, which reads %s", filter.query, seed.Name(key), seed.Reads(seed.Want(t, key)))
			}
		}
		for _, key := range listed {
			if !slices.Contains(filter.want, key) {
				t.Errorf("?project=ACME&%s lists %s, which reads %s", filter.query, seed.Name(key), seed.Reads(seed.Want(t, key)))
			}
		}
	}
}

// TestEveryPriorityReaderOrdersFiltersAndCountsByTheResolvedPriority (R4): each reader of an
// issue's priority but the issue read and the listing, on a server and a seed of its own, reads
// M0c, whose own priority is none and whose middle M0 is P0 under the P1 root B, as P0 from M0: the
// Inbox orders its ask with the P0 asks, before an ask on B and one on Nc; the mark-all and the
// dismissal with priority P0 reach its thread and not Nc's; the restore with priority P0 restores
// its thread; the replies route's row of its thread, the open asks of a session, the Legion board's
// card, the architecture tree's issue and the delivery timeline's row each carry resolved_priority 0
// and priority_from M0; and the delivery facet counts its pull request under P0. Each reader is its
// own subtest, so a reader left on the own priority, or on the root's, fails by name.
func TestEveryPriorityReaderOrdersFiltersAndCountsByTheResolvedPriority(t *testing.T) {
	t.Parallel()
	seeded := func(t *testing.T) (http.Handler, *store.Store, testserver.ResolvedSeed) {
		t.Helper()
		handler, database := testserver.NewTestHandlerWithStore(t)
		apitest.CreateTestProject(t, handler, "ACME", "OTHER")
		return handler, database, testserver.SeedResolvedPriorities(t, handler, "ACME", "OTHER")
	}
	m0c := func(seed testserver.ResolvedSeed) apitest.ResolvedWant {
		return apitest.ResolvedWant{Key: seed.M0c, Resolved: new(0), From: seed.M0}
	}
	asked := func(t *testing.T, handler http.Handler, seed testserver.ResolvedSeed, session string, keys ...string) {
		t.Helper()
		for _, key := range keys {
			response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": "Is " + seed.IssueNames[key] + " ready?", "actor": map[string]any{"kind": "session", "id": session},
			})
			if response.Code != http.StatusCreated {
				t.Fatalf("open an ask on %s: status=%d body=%s", seed.Name(key), response.Code, response.Body.String())
			}
		}
	}
	threads := func(t *testing.T, handler http.Handler, keys ...string) []string {
		t.Helper()
		ids := make([]string, len(keys))
		for index, key := range keys {
			ids[index] = apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+key+"/comments", "Is this ready?")
		}
		return ids
	}

	t.Run("the Inbox orders an ask on M0c with the P0 asks", func(t *testing.T) {
		handler, _, seed := seeded(t)
		asked(t, handler, seed, "session-asks-in-the-inbox", seed.M0c, seed.B, seed.Nc)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/inbox: status=%d body=%s", response.Code, response.Body.String())
		}
		order := []string{}
		for _, row := range apitest.DecodeBody[[]struct {
			Issue *struct {
				Key string `json:"key"`
			} `json:"issue"`
			Priority         *int    `json:"priority"`
			ResolvedPriority *int    `json:"resolved_priority"`
			PriorityFrom     *string `json:"priority_from"`
		}](t, response) {
			if row.Issue == nil {
				continue
			}
			order = append(order, row.Issue.Key)
			if row.Issue.Key == seed.M0c {
				seed.RequireResolvedAs(t, "GET /api/v1/inbox's row of the ask on M0c", m0c(seed), row.Priority, row.ResolvedPriority, row.PriorityFrom)
			}
		}
		at := slices.Index(order, seed.M0c)
		if at < 0 {
			t.Fatalf("GET /api/v1/inbox lists %v, and no ask on %s", order, seed.Name(seed.M0c))
		}
		if at > slices.Index(order, seed.B) {
			t.Errorf("GET /api/v1/inbox orders the ask on %s after the ask on %s, at P1: %v, want it with the P0 asks", seed.Name(seed.M0c), seed.Name(seed.B), order)
		}
		if at > slices.Index(order, seed.Nc) {
			t.Errorf("GET /api/v1/inbox orders the ask on %s after the ask on %s, which has no priority: %v", seed.Name(seed.M0c), seed.Name(seed.Nc), order)
		}
	})

	t.Run("mark-all-read with priority 0 marks M0c's thread and not Nc's", func(t *testing.T) {
		handler, database, seed := seeded(t)
		ids := threads(t, handler, seed.M0c, seed.Nc)
		apitest.MarkedThrough(t, handler, "alice", time.Now(), map[string]any{"priority": []string{"P0"}})
		if _, unread := apitest.ThreadMark(t, database, "alice", ids[0]); unread {
			t.Errorf("POST /api/v1/me/inbox/read with priority P0 left the thread on %s unread, which reads P0 from M0", seed.Name(seed.M0c))
		}
		if _, unread := apitest.ThreadMark(t, database, "alice", ids[1]); !unread {
			t.Errorf("POST /api/v1/me/inbox/read with priority P0 marked the thread on %s, which has no priority", seed.Name(seed.Nc))
		}
	})

	t.Run("dismiss with priority 0 dismisses M0c's thread and not Nc's", func(t *testing.T) {
		handler, database, seed := seeded(t)
		ids := threads(t, handler, seed.M0c, seed.Nc)
		apitest.DismissThrough(t, handler, "alice", time.Now(), map[string]any{"priority": []string{"P0"}})
		if at := apitest.ThreadDismissal(t, database, "alice", ids[0]); at == nil {
			t.Errorf("POST /api/v1/me/inbox/dismiss with priority P0 left the thread on %s in the Inbox, which reads P0 from M0", seed.Name(seed.M0c))
		}
		if at := apitest.ThreadDismissal(t, database, "alice", ids[1]); at != nil {
			t.Errorf("POST /api/v1/me/inbox/dismiss with priority P0 dismissed the thread on %s, which has no priority, at %s", seed.Name(seed.Nc), at)
		}
	})

	t.Run("restore with priority 0 restores M0c's thread", func(t *testing.T) {
		handler, database, seed := seeded(t)
		ids := threads(t, handler, seed.M0c)
		if dismissed := testserver.DismissRows(t, handler, database, "alice", inbox.InboxDismissReplyPrefixForTest+ids[0]); dismissed != 1 {
			t.Fatalf("dismiss the thread on %s by name: dismissed %d, want 1", seed.Name(seed.M0c), dismissed)
		}
		restored := apitest.PostInboxDismiss(t, handler, "alice", map[string]any{
			"dismiss_through": time.Now().UTC().Format(time.RFC3339Nano), "priority": []string{"P0"}, "restore": true,
		})
		apitest.RequireTaken(t, "the restore with priority P0", restored, http.StatusOK)
		if at := apitest.ThreadDismissal(t, database, "alice", ids[0]); at != nil {
			t.Errorf("POST /api/v1/me/inbox/dismiss with priority P0 and restore left the thread on %s dismissed at %s, which reads P0 from M0", seed.Name(seed.M0c), at)
		}
	})

	t.Run("the replies route's row of M0c's thread carries its resolved priority", func(t *testing.T) {
		handler, _, seed := seeded(t)
		ids := threads(t, handler, seed.M0c)
		row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), ids[0])
		seed.RequireResolvedAs(t, "GET /api/v1/me/replies's row of the thread on M0c", m0c(seed), row.Priority, row.ResolvedPriority, row.PriorityFrom)
	})

	t.Run("a session's open asks order M0c's ask as P0", func(t *testing.T) {
		handler, _, seed := seeded(t)
		const session = "session-asks-on-the-seed"
		asked(t, handler, seed, session, seed.B, seed.M0c)
		response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/asks/open?author_session="+session, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/asks/open: status=%d body=%s", response.Code, response.Body.String())
		}
		order := []string{}
		for _, ask := range apitest.DecodeBody[askroutes.OpenAsksResponse](t, response).Asks {
			if ask.Owner.Issue == nil {
				continue
			}
			order = append(order, ask.Owner.Issue.Key)
			if ask.Owner.Issue.Key == seed.M0c {
				seed.RequireResolvedAs(t, "GET /api/v1/asks/open's ask on M0c", m0c(seed), ask.Priority, ask.ResolvedPriority, ask.PriorityFrom)
			}
		}
		if at := slices.Index(order, seed.M0c); at < 0 || at > slices.Index(order, seed.B) {
			t.Errorf("GET /api/v1/asks/open orders %v, want the ask on %s, at P0 from M0, before the ask on %s, at P1", order, seed.Name(seed.M0c), seed.Name(seed.B))
		}
	})

	t.Run("every /api/v2 read of an ask resolves its issue's priority", func(t *testing.T) {
		handler, _, seed := seeded(t)
		asked(t, handler, seed, "session-asks-on-v2", seed.Nc, seed.M2c, seed.X, seed.B, seed.M0c)
		document := testserver.CreateProjectDocument(t, handler, "ACME", "Notes", "# Notes\n")
		onDocument := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
			"question": "Are the notes ready?", "actor": map[string]any{"kind": "session", "id": "session-asks-on-v2"},
		})
		apitest.RequireTaken(t, "ask on a project's document", onDocument, http.StatusCreated)
		type row struct {
			ID               string  `json:"id"`
			IssueKey         *string `json:"issue_key"`
			Priority         *int    `json:"priority"`
			ResolvedPriority *int    `json:"resolved_priority"`
			PriorityFrom     *string `json:"priority_from"`
		}
		list := func(target string) []row {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			apitest.RequireTaken(t, "GET "+target, response, http.StatusOK)
			read := apitest.DecodeBody[struct {
				Items []row
				Asks  []row `json:"open_asks"`
			}](t, response)
			return append(read.Items, read.Asks...)
		}
		check := func(target string, read row) {
			t.Helper()
			if read.IssueKey != nil {
				seed.RequireResolvedAs(t, "GET "+target+"'s ask", seed.Want(t, *read.IssueKey), read.Priority, read.ResolvedPriority, read.PriorityFrom)
			}
		}
		order := func(query string) []string {
			t.Helper()
			var keys []string
			for _, read := range list("/api/v2/asks?project=ACME&" + query) {
				check("/api/v2/asks?"+query, read)
				key := "the document"
				if read.IssueKey != nil {
					key = seed.IssueNames[*read.IssueKey]
				}
				keys = append(keys, key)
			}
			return keys
		}
		ids := map[string]string{}
		for _, read := range list("/api/v2/asks?project=ACME&sort=created_at") {
			if read.IssueKey != nil {
				ids[*read.IssueKey] = read.ID
			}
		}
		for _, state := range []string{"open", "answered"} {
			if state == "answered" {
				for key, id := range ids {
					apitest.RequireTaken(t, "answer the ask on "+seed.Name(key), apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"text": "Yes."}, "alice"), http.StatusOK)
				}
			}
			up, down := order("state="+state+"&sort=priority"), order("state="+state+"&sort=-priority")
			if len(up) < 5 || up[0] != "M0c" || !slices.Contains(up[1:3], "B") || !slices.Contains(up[1:3], "X") || up[3] != "M2c" {
				t.Errorf("state=%s by priority: %v, want M0c at P0, then B and X at P1, then M2c at P2, then those with none", state, up)
			}
			slices.Reverse(down)
			if !slices.Equal(up, down) {
				t.Errorf("state=%s by -priority reversed: %v, want %v", state, down, up)
			}
			if paged := order("state=" + state + "&sort=priority&limit=2&offset=2"); !slices.Equal(paged, up[2:4]) {
				t.Errorf("state=%s, the second page of two: %v, want %v", state, paged, up[2:4])
			}
			for key, id := range ids {
				targets := []string{"/api/v2/issues/" + key + "/asks"}
				if state == "open" {
					targets = append(targets, "/api/v2/issues/"+key+"?include=open_asks")
				}
				for _, target := range targets {
					found := list(target)
					if len(found) != 1 || found[0].ID != id {
						t.Fatalf("GET %s holds %+v, want the one ask %s", target, found, id)
					}
					check(target, found[0])
				}
				one := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+id, nil, "alice")
				apitest.RequireTaken(t, "GET /api/v2/asks/"+id, one, http.StatusOK)
				check("/api/v2/asks/"+id, apitest.DecodeBody[row](t, one))
			}
		}
		target := "/api/v2/artifacts/" + document.ID + "/asks"
		read := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		apitest.RequireTaken(t, "GET "+target, read, http.StatusOK)
		if found := apitest.DecodeBody[struct{ Items []map[string]any }](t, read).Items; len(found) != 1 {
			t.Errorf("GET %s holds %d asks, want one", target, len(found))
		} else {
			for _, member := range []string{"priority", "resolved_priority", "priority_from"} {
				if value, held := found[0][member]; !held || value != nil {
					t.Errorf("GET %s: the ask on a project's document carries %s %v (held %t), want null", target, member, value, held)
				}
			}
		}
	})

	t.Run("the Legion board's card of M0c", func(t *testing.T) {
		handler, database, seed := seeded(t)
		apitest.NameLegionDaemon(t, handler, "ACME", "http://legion-acme.invalid:13370")
		now := time.Now().UTC()
		apitest.SeedLegionObservation(t, database, "ACME", seed.M0c, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
		apitest.SeedLegionRead(t, database, "ACME", now, "")
		card := testserver.LegionCard(t, testserver.LegionBoardOf(t, handler, "ACME"), seed.M0c)
		seed.RequireResolvedAs(t, "GET /api/v1/projects/ACME/legion/board's card", m0c(seed), card.Priority, card.ResolvedPriority, card.PriorityFrom)
	})

	t.Run("the architecture tree's issue M0c", func(t *testing.T) {
		handler, _ := testserver.NewComponentTreeServer(t)
		apitest.CreateTestProject(t, handler, "OTHER")
		seed := testserver.SeedResolvedPriorities(t, handler, "CORE", "OTHER")
		apitest.RequireTaken(t, "attach M0c to the daemon component", patchComponents(t, handler, seed.M0c, map[string]any{"mode": "explicit", "ids": []string{"daemon"}}), http.StatusOK)
		component := treeComponent(t, readTree(t, handler), "daemon")
		index := slices.IndexFunc(component.Issues, func(issue model.ArchitectureTreeIssue) bool { return issue.Key == seed.M0c })
		if index < 0 {
			t.Fatalf("GET /api/v1/projects/CORE/architecture counts no %s under daemon: %+v", seed.Name(seed.M0c), component.Issues)
		}
		issue := component.Issues[index]
		seed.RequireResolvedAs(t, "GET /api/v1/projects/CORE/architecture's issue", m0c(seed), issue.Priority, issue.ResolvedPriority, issue.PriorityFrom)
	})

	t.Run("the delivery facet counts M0c's pull request under P0", func(t *testing.T) {
		_, database, seed := seeded(t)
		ctx := t.Context()
		if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
			DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
			ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
			PopulationAuthors: []string{"octocat"},
		}, model.Actor{Kind: "system", ID: "test"}); err != nil {
			t.Fatalf("seed the delivery settings: %v", err)
		}
		merged := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
		for number, key := range map[int]string{1: seed.M0c, 2: seed.Nc} {
			at := merged.Add(time.Duration(number) * time.Minute)
			if err := delivery.UpsertPullRequest(ctx, database.Pool, delivery.DeliveryPullRequest{
				Repo: "acme/widgets", Number: number, Title: "feat: " + seed.IssueNames[key], Author: "octocat",
				URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), IssueKey: &key, MergedAt: &at, CreatedAt: &at,
			}); err != nil {
				t.Fatalf("seed the pull request of %s: %v", seed.Name(key), err)
			}
		}
		timeline := testserver.GetDeliveryTimeline(t, database, "from="+merged.Add(-time.Hour).Format(time.RFC3339)+"&to="+merged.Add(time.Hour).Format(time.RFC3339))
		index := slices.IndexFunc(timeline.PRs, func(pr delivery.DeliveryPRView) bool { return pr.ID == "acme/widgets#1" })
		if index < 0 {
			t.Fatalf("the delivery timeline lists no acme/widgets#1, the pull request of %s: %+v", seed.Name(seed.M0c), timeline.PRs)
		}
		pr := timeline.PRs[index]
		if pr.Priority == nil || *pr.Priority != "P0" {
			t.Errorf("the delivery timeline's row of acme/widgets#1, the pull request of %s, has priority %s, want P0 from M0", seed.Name(seed.M0c), cmp.Or(core.DerefForTest(pr.Priority), "none"))
		}
		if pr.PriorityFrom == nil || *pr.PriorityFrom != seed.M0 {
			t.Errorf("the delivery timeline's row of acme/widgets#1, the pull request of %s, has priority_from %s, want %s", seed.Name(seed.M0c), seed.KeyName(core.DerefForTest(pr.PriorityFrom)), seed.Name(seed.M0))
		}
		if counted := timeline.FacetCounts["priority"]["P0"]; counted != 1 {
			t.Errorf("the delivery timeline's priority facet counts %d pull requests under P0 (%v), want acme/widgets#1, the pull request of %s", counted, timeline.FacetCounts["priority"], seed.Name(seed.M0c))
		}
	})
}

// TestAMoveOrAClearThatMakesWorkP0NeedsP0 (R5): under the shared token, which holds no scope, each
// from a fresh seed, a write that makes the written issue, or an issue under it that takes its
// priority from it, go from a resolved priority that is not 0 to 0 is refused 403
// OAUTH_SCOPE_REQUIRED naming p0 (requireP0Refusal), and leaves each issue's parent, status, own
// priority, last_seq and resolved priority as they were: an own priority of 0 on C; a move of Y
// (none), whose child Yc has none, under A and under M0, which a check by the root's priority alone
// lets write; a clear of M2's own priority, which a check that skips a clear lets write. A move or a
// clear that makes no work P0 writes, and each issue reads its new resolved priority: Y under M2,
// which a check by the root alone refuses, Y and Yc reading 2 from M2; Z, with its own P2, under A,
// Zc keeping 2 from Z; a leaf L at its own P2 under A; Y from under C0, its own P0, to under A,
// every resolved priority staying 0; a clear of M0's own priority, M0 and M0c reading 1 from B; and
// a clear of C0's own P0, C0 reading 0 from A. The write reads the chain whole, whatever its writer
// can see: a credential scoped to a public project that moves an issue under a public child of a
// private project's P0 root is refused too.
func TestAMoveOrAClearThatMakesWorkP0NeedsP0(t *testing.T) {
	t.Parallel()
	rig := newResolvedRig(t, testserver.TestServerOptions{})
	shared := rig.Credential(t, apitest.LegionSharedToken)
	refused := func(t *testing.T, seed testserver.ResolvedSeed, key string, body map[string]any, kept ...string) {
		t.Helper()
		before := rig.ReadResolvedStates(t, kept...)
		apitest.RequireP0Refusal(t, shared.Send(t, http.MethodPatch, "/api/v1/issues/"+key, body))
		rig.RequireResolvedStatesKept(t, seed.IssueNames, before)
	}
	written := func(t *testing.T, seed testserver.ResolvedSeed, key string, body map[string]any, wants ...apitest.ResolvedWant) {
		t.Helper()
		apitest.RequireTaken(t, "the shared token's PATCH of "+seed.Name(key), shared.Send(t, http.MethodPatch, "/api/v1/issues/"+key, body), http.StatusOK)
		for _, want := range wants {
			read := apitest.ReadResolved(t, rig.Handler, want.Key)
			seed.RequireResolvedAs(t, "GET /api/v1/issues/{key} after the write", want, read.Priority, read.ResolvedPriority, read.PriorityFrom)
		}
	}

	t.Run("an own priority of 0 on C", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		refused(t, seed, seed.C, map[string]any{"priority": 0}, seed.C, seed.G)
	})
	t.Run("a move of Y, whose child Yc has none, under A", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		y, yc := rig.InheritingPair(t, seed, "Y", "")
		refused(t, seed, y, map[string]any{"parent": seed.A}, y, yc)
	})
	t.Run("a move of Y, whose child Yc has none, under M0", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		y, yc := rig.InheritingPair(t, seed, "Y", "")
		refused(t, seed, y, map[string]any{"parent": seed.M0}, y, yc)
	})
	t.Run("a move of Y, whose child Yc has none, under M2 writes", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		y, yc := rig.InheritingPair(t, seed, "Y", "")
		written(t, seed, y, map[string]any{"parent": seed.M2},
			apitest.ResolvedWant{Key: y, Resolved: new(2), From: seed.M2}, apitest.ResolvedWant{Key: yc, Resolved: new(2), From: seed.M2})
	})
	t.Run("a move under A of Z, at its own P2, whose child Zc has none, writes", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		z := rig.PersonIssue(t, map[string]any{"priority": 2}).Key
		zc := rig.PersonIssue(t, map[string]any{"parent": z}).Key
		seed.IssueNames[z], seed.IssueNames[zc] = "Z", "Zc"
		written(t, seed, z, map[string]any{"parent": seed.A},
			apitest.ResolvedWant{Key: z, Own: new(2), Resolved: new(2)}, apitest.ResolvedWant{Key: zc, Resolved: new(2), From: z})
	})
	t.Run("a move under A of a leaf L at its own P2 writes", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		leaf := rig.PersonIssue(t, map[string]any{"priority": 2}).Key
		seed.IssueNames[leaf] = "L"
		written(t, seed, leaf, map[string]any{"parent": seed.A}, apitest.ResolvedWant{Key: leaf, Own: new(2), Resolved: new(2)})
	})
	t.Run("a move of Y from under C0, at its own P0, to under A writes", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		y, yc := rig.InheritingPair(t, seed, "Y", seed.C0)
		written(t, seed, y, map[string]any{"parent": seed.A},
			apitest.ResolvedWant{Key: y, Resolved: new(0), From: seed.A}, apitest.ResolvedWant{Key: yc, Resolved: new(0), From: seed.A})
	})
	t.Run("a clear of M2's own priority", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		refused(t, seed, seed.M2, map[string]any{"priority": nil}, seed.M2, seed.M2c)
	})
	t.Run("a clear of M0's own priority writes", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		written(t, seed, seed.M0, map[string]any{"priority": nil},
			apitest.ResolvedWant{Key: seed.M0, Resolved: new(1), From: seed.B}, apitest.ResolvedWant{Key: seed.M0c, Resolved: new(1), From: seed.B})
	})
	t.Run("a clear of C0's own P0 writes", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		written(t, seed, seed.C0, map[string]any{"priority": nil}, apitest.ResolvedWant{Key: seed.C0, Resolved: new(0), From: seed.A})
	})
	t.Run("a move under a public child of a private project's P0 root, by a credential scoped to the public project", func(t *testing.T) {
		private := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
		root := private.Issue(t, apitest.PrivateTestProject, "A private project's P0 root", map[string]any{"priority": 0})
		child := private.Issue(t, apitest.BrokerTestProject, "A public child of the private P0 root", map[string]any{"parent": root})
		moved := private.Issue(t, apitest.BrokerTestProject, "An issue with no priority the scoped token moves", nil)
		private.MakePrivate(t)
		names := testserver.IssueNames{root: "the private P0 root", child: "its public child", moved: "the moved issue"}
		before := private.ReadResolvedStates(t, moved)
		apitest.RequireP0Refusal(t, private.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"parent": child}))
		private.RequireResolvedStatesKept(t, names, before)
	})
}

// TestADetachNeverNeedsP0 (R6): under a person's own token, which holds the person scope and no p0,
// a detach writes, since taking away the issues above an issue only turns a priority it took from
// them into none. A PATCH that sets no parent on M0 writes, and M0c keeps 0 from M0; the same on C
// writes, and C reads none; and POST /api/v1/issues/{key}/status-change on B with done and
// unlink_children writes, M0 is a root, and M0c keeps 0 from M0. A check by the root's priority,
// under which M0c goes from 1 to 0, refuses the first and the third.
func TestADetachNeverNeedsP0(t *testing.T) {
	t.Parallel()
	rig := newResolvedRig(t, testserver.TestServerOptions{})
	person := rig.Credential(t, "a personal token holding person")
	detached := func(t *testing.T, seed testserver.ResolvedSeed, key string, wants ...apitest.ResolvedWant) {
		t.Helper()
		if parent := apitest.ReadResolved(t, rig.Handler, key).Parent; parent != nil {
			t.Errorf("%s after the detach is under %s, want a root", seed.Name(key), seed.Name(*parent))
		}
		for _, want := range wants {
			read := apitest.ReadResolved(t, rig.Handler, want.Key)
			seed.RequireResolvedAs(t, "GET /api/v1/issues/{key} after the detach", want, read.Priority, read.ResolvedPriority, read.PriorityFrom)
		}
	}

	t.Run("a PATCH that sets no parent on M0", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		apitest.RequireTaken(t, "the detach of M0", person.Send(t, http.MethodPatch, "/api/v1/issues/"+seed.M0, map[string]any{"parent": nil}), http.StatusOK)
		detached(t, seed, seed.M0, apitest.ResolvedWant{Key: seed.M0c, Resolved: new(0), From: seed.M0})
	})
	t.Run("a PATCH that sets no parent on C", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		apitest.RequireTaken(t, "the detach of C", person.Send(t, http.MethodPatch, "/api/v1/issues/"+seed.C, map[string]any{"parent": nil}), http.StatusOK)
		detached(t, seed, seed.C, apitest.ResolvedWant{Key: seed.C})
	})
	t.Run("a status change of B to done with unlink_children", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		apitest.RequireTaken(t, "the status change of B", person.Send(t, http.MethodPost, apitest.LegionStatusChangePath(seed.B), map[string]any{
			"status": "done", "unlink_children": true,
		}), http.StatusOK)
		detached(t, seed, seed.M0, apitest.ResolvedWant{Key: seed.M0c, Resolved: new(0), From: seed.M0})
	})
}

const (
	holdsNoRole = "ses-holds-no-role"
)

// TestANewChildOfAP0IssueNeedsP0UnlessItsParentsArchitectFilesIt (R7): a create with no priority of
// its own under a parent that reads P0 needs the p0 scope, unless the writer's session is the
// session of the parent's own architect row, in whatever project the parent is. On credentials
// without p0, with the seed's role holders published: under A by A's architect, and under M0 by
// M0's architect, the create writes and reads 0 from the parent, which a rule that ignores the role
// holders refuses. It is refused 403 naming p0, and writes no issue and no near_copy_checks row,
// under C by a session that is no architect of C, which a rule reading only the parent's own
// priority lets write; under M0 by a session that holds no role, by M0's implementer, by the holder
// of M0's claim, and by B's architect, which a rule that counts another role, the claim or an
// architect further up lets write. A new issue of the second project under M0 writes by M0's
// architect and is refused by another session. With the project's proven-sessions setting on, M0's
// architect named on the shared token is refused. A broker token that proves that session writes
// only when the daemon published the holder. A create with its own priority 1 under M0 writes and
// reads 1, and a credential that holds p0 and no role writes. Under a parent in a private project
// the credential does not name, the create answers what it answers today, a missing parent's 400
// PARENT_INPUT; under a public child of a private project's P0 root, the broker token that names
// the public project alone is refused 403 naming p0, since the check reads the chain whole.
func TestANewChildOfAP0IssueNeedsP0UnlessItsParentsArchitectFilesIt(t *testing.T) {
	t.Parallel()
	rig := newResolvedRig(t, testserver.TestServerOptions{})
	shared := rig.Credential(t, apitest.LegionSharedToken)
	roled := func(t *testing.T) testserver.ResolvedSeed {
		t.Helper()
		seed := rig.FreshSeed(t)
		rig.PublishSeedRoles(t, seed)
		return seed
	}
	refused := func(t *testing.T, project, parent, session string) {
		t.Helper()
		title, response := rig.FileChild(t, shared.Send, project, parent, session, nil)
		apitest.RequireP0Refusal(t, response)
		testserver.RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
	}
	filed := func(t *testing.T, seed testserver.ResolvedSeed, project, parent, session string, fields map[string]any, want apitest.ResolvedWant) {
		t.Helper()
		_, response := rig.FileChild(t, shared.Send, project, parent, session, fields)
		seed.RequireFiledAs(t, rig.Handler, "the new child of "+seed.IssueNames[parent], response, want)
	}

	t.Run("under A by A's architect", func(t *testing.T) {
		seed := roled(t)
		filed(t, seed, apitest.BrokerTestProject, seed.A, apitest.ArchitectOfA, nil, apitest.ResolvedWant{Resolved: new(0), From: seed.A})
	})
	t.Run("under M0 by M0's architect", func(t *testing.T) {
		seed := roled(t)
		filed(t, seed, apitest.BrokerTestProject, seed.M0, apitest.ArchitectOfM0, nil, apitest.ResolvedWant{Resolved: new(0), From: seed.M0})
	})
	t.Run("under C by a session that is no architect of C", func(t *testing.T) {
		refused(t, apitest.BrokerTestProject, roled(t).C, holdsNoRole)
	})
	t.Run("under M0 by a session that holds no role", func(t *testing.T) {
		refused(t, apitest.BrokerTestProject, roled(t).M0, holdsNoRole)
	})
	t.Run("under M0 by M0's implementer", func(t *testing.T) {
		refused(t, apitest.BrokerTestProject, roled(t).M0, apitest.ImplementerOfM0)
	})
	t.Run("under M0 by the holder of M0's claim", func(t *testing.T) {
		refused(t, apitest.BrokerTestProject, roled(t).M0, apitest.ClaimantOfM0)
	})
	t.Run("under M0 by B's architect", func(t *testing.T) {
		refused(t, apitest.BrokerTestProject, roled(t).M0, apitest.ArchitectOfB)
	})
	t.Run("a new issue of the second project under M0 by M0's architect", func(t *testing.T) {
		seed := roled(t)
		filed(t, seed, apitest.LegionOtherProject, seed.M0, apitest.ArchitectOfM0, nil, apitest.ResolvedWant{Resolved: new(0), From: seed.M0})
	})
	t.Run("a new issue of the second project under M0 by a session that holds no role", func(t *testing.T) {
		refused(t, apitest.LegionOtherProject, roled(t).M0, holdsNoRole)
	})
	t.Run("a create with its own priority 1 under M0 by a session that holds no role", func(t *testing.T) {
		seed := roled(t)
		filed(t, seed, apitest.BrokerTestProject, seed.M0, holdsNoRole, map[string]any{"priority": 1}, apitest.ResolvedWant{Own: new(1), Resolved: new(1)})
	})
	t.Run("a create under M0 by a credential that holds p0 and no role", func(t *testing.T) {
		seed := roled(t)
		holder := rig.Bearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopeP0), apitest.SessionActor())
		_, response := rig.FileChild(t, holder, apitest.BrokerTestProject, seed.M0, "", nil)
		seed.RequireFiledAs(t, rig.Handler, "the p0 holder's new child of M0", response, apitest.ResolvedWant{Resolved: new(0), From: seed.M0})
	})

	t.Run("with the project's proven-sessions setting on", func(t *testing.T) {
		proven := newResolvedRig(t, testserver.TestServerOptions{})
		seed := proven.FreshSeed(t)
		proven.PublishSeedRoles(t, seed)
		legacy := proven.PersonIssue(t, map[string]any{"priority": 0}).Key
		apitest.RequireTaken(t, "shared token publishes the legacy parent's architect before the switch", apitest.PutRoleHoldersAs(t, proven.Handler, legacy, map[string]any{
			"actor": apitest.DaemonSessionOf(apitest.BrokerTestProject), "holders": []issues.IssueRoleHolderForTest{testserver.ArchitectOf(apitest.ArchitectOfM0)},
		}), http.StatusOK)
		apitest.RequireTaken(t, "a person turns the proven-sessions setting on", proven.AsPerson(t, http.MethodPut, "/api/v1/projects/"+apitest.BrokerTestProject+"/proven-sessions", map[string]any{}), http.StatusOK)
		t.Run("M0's architect named on the shared token", func(t *testing.T) {
			title, response := proven.FileChild(t, proven.Credential(t, apitest.LegionSharedToken).Send, apitest.BrokerTestProject, seed.M0, apitest.ArchitectOfM0, nil)
			apitest.RequireP0Refusal(t, response)
			testserver.RequireNoIssueTitled(t, proven.BrokerTokenRig, title)
		})
		t.Run("a proven session named as architect only by the shared token", func(t *testing.T) {
			title, response := proven.FileChild(t, proven.ProvenSession(t, apitest.ArchitectOfM0).Send, apitest.BrokerTestProject, legacy, "", nil)
			apitest.RequireP0Refusal(t, response)
			if _, reason := testserver.RefusalOf(t, response); !strings.Contains(reason, "daemon must republish "+legacy) {
				t.Errorf("refusal %q does not tell the daemon to republish %s", reason, legacy)
			}
			testserver.RequireNoIssueTitled(t, proven.BrokerTokenRig, title)
		})
		t.Run("a broker token that proves M0's architect", func(t *testing.T) {
			_, response := proven.FileChild(t, proven.ProvenSession(t, apitest.ArchitectOfM0).Send, apitest.BrokerTestProject, seed.M0, "", nil)
			seed.RequireFiledAs(t, proven.Handler, "M0's proven architect's new child of M0", response, apitest.ResolvedWant{Resolved: new(0), From: seed.M0})
		})
	})

	t.Run("on a private project's P0 root", func(t *testing.T) {
		private := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
		root := private.Issue(t, apitest.PrivateTestProject, "A private project's P0 root", map[string]any{"priority": 0})
		child := private.Issue(t, apitest.BrokerTestProject, "A public child of the private P0 root", map[string]any{"parent": root})
		private.MakePrivate(t)
		create := func(parent, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return private.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": apitest.BrokerTestProject, "title": title, "parent": parent, "force": true,
				})
			}
		}
		t.Run("a create under the private root, which the credential does not name", func(t *testing.T) {
			private.RefusedAsMissing(t, []string{root}, http.StatusBadRequest, "PARENT_INPUT", root, apitest.MissingIssue,
				create(root, "Filed under the private P0 root"), create(apitest.MissingIssue, "Filed under the private P0 root"))
		})
		t.Run("a create under the root's public child", func(t *testing.T) {
			const title = "Filed under the public child of the private P0 root"
			apitest.RequireP0Refusal(t, create(child, title)())
			testserver.RequireNoIssueTitled(t, private.BrokerTokenRig, title)
		})
	})
}

// TestARefusedMoveClearOrCreateWritesNothingElseOfItsRequest (R8): under the shared token, a write
// refused for want of p0 writes nothing else of its request. A PATCH that closes M2 and clears its
// own priority, and one that closes an issue with no priority and moves it under A, each on an
// issue whose document holds an edit the close's settlement would save, are refused naming p0
// before the settlement: the issue stays open, its document gains no version, and no ask event is
// appended. A create under M0 with a title and labels by a session that holds no role leaves no
// issue and no near_copy_checks row for that title.
func TestARefusedMoveClearOrCreateWritesNothingElseOfItsRequest(t *testing.T) {
	t.Parallel()
	rig := newResolvedRig(t, testserver.TestServerOptions{Settle: time.Hour})
	shared := rig.Credential(t, apitest.LegionSharedToken)
	refusedClose := func(t *testing.T, seed testserver.ResolvedSeed, key string, body map[string]any, kept ...string) {
		t.Helper()
		spec := apitest.ReadResolved(t, rig.Handler, key).PrimaryArtifactID
		if _, err := apitest.ReplaceDocumentText(rig.Database, api.ServerDepsForTest(rig.Served).Docs, spec,
			"Context\n\n:::ask{#p0-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
			t.Fatalf("rig: a person types a decision block into %s's spec: %v", seed.Name(key), err)
		}
		before := rig.ReadResolvedStates(t, kept...)
		specVersions := func() int64 {
			return apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions where artifact_id = $1`, spec)
		}
		versions := specVersions()
		askEvents := func() int64 {
			return apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type like 'ask.%'`, key)
		}
		asked := askEvents()
		apitest.RequireP0Refusal(t, shared.Send(t, http.MethodPatch, "/api/v1/issues/"+key, body))
		rig.RequireResolvedStatesKept(t, seed.IssueNames, before)
		if after := specVersions(); after != versions {
			t.Errorf("the refused close left %s's document with %d versions, want the %d it had: it settled the document", seed.Name(key), after, versions)
		}
		if after := askEvents(); after != asked {
			t.Errorf("the refused close appended %d ask events on %s (ask.withdrawn among them), want none", after-asked, seed.Name(key))
		}
	}

	t.Run("a close that clears M2's own priority", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		refusedClose(t, seed, seed.M2, map[string]any{"status": "done", "priority": nil}, seed.M2, seed.M2c)
	})
	t.Run("a close that moves an issue with no priority under A", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		closed := rig.PersonIssue(t, nil).Key
		seed.IssueNames[closed] = "the closed issue"
		refusedClose(t, seed, closed, map[string]any{"status": "done", "parent": seed.A}, closed)
	})
	t.Run("a create under M0 with a title and labels by a session that holds no role", func(t *testing.T) {
		seed := rig.FreshSeed(t)
		title, response := rig.FileChild(t, shared.Send, apitest.BrokerTestProject, seed.M0, holdsNoRole, map[string]any{"labels": []string{"area", "ops"}})
		apitest.RequireP0Refusal(t, response)
		testserver.RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
	})
}

var resolvedP0Requests = map[string]func(t *testing.T, rig *testserver.LegionStatusRig){
	"POST /api/v1/issues": func(t *testing.T, rig *testserver.LegionStatusRig) {
		t.Helper()
		seed := rig.FreshSeed(t)
		title, response := rig.FileChild(t, rig.Credential(t, apitest.LegionSharedToken).Send, apitest.BrokerTestProject, seed.A, holdsNoRole, nil)
		apitest.RequireP0Refusal(t, response)
		testserver.RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
	},
	"PATCH /api/v1/issues/{key}": func(t *testing.T, rig *testserver.LegionStatusRig) {
		t.Helper()
		shared := rig.Credential(t, apitest.LegionSharedToken)
		t.Run("a move of an issue with no priority under A", func(t *testing.T) {
			seed := rig.FreshSeed(t)
			y, yc := rig.InheritingPair(t, seed, "Y", "")
			before := rig.ReadResolvedStates(t, y, yc)
			apitest.RequireP0Refusal(t, shared.Send(t, http.MethodPatch, "/api/v1/issues/"+y, map[string]any{"parent": seed.A}))
			rig.RequireResolvedStatesKept(t, seed.IssueNames, before)
		})
		t.Run("a clear of M2's own priority", func(t *testing.T) {
			seed := rig.FreshSeed(t)
			before := rig.ReadResolvedStates(t, seed.M2, seed.M2c)
			apitest.RequireP0Refusal(t, shared.Send(t, http.MethodPatch, "/api/v1/issues/"+seed.M2, map[string]any{"priority": nil}))
			rig.RequireResolvedStatesKept(t, seed.IssueNames, before)
		})
	},
	"POST /api/v2/issues": func(t *testing.T, rig *testserver.LegionStatusRig) {
		t.Helper()
		seed := rig.FreshSeed(t)
		title := rig.Title()
		response := rig.Credential(t, apitest.LegionSharedToken).Send(t, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": apitest.BrokerTestProject, "title": title, "parent": seed.A, "force": true,
			"actor": map[string]any{"kind": "session", "id": holdsNoRole},
		})
		apitest.RequireP0Refusal(t, response)
		testserver.RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
	},
	"PATCH /api/v2/issues/{key}": func(t *testing.T, rig *testserver.LegionStatusRig) {
		t.Helper()
		shared := rig.Credential(t, apitest.LegionSharedToken)
		t.Run("a move of an issue with no priority under A", func(t *testing.T) {
			seed := rig.FreshSeed(t)
			y, yc := rig.InheritingPair(t, seed, "Y", "")
			before := rig.ReadResolvedStates(t, y, yc)
			apitest.RequireP0Refusal(t, shared.Send(t, http.MethodPatch, "/api/v2/issues/"+y, map[string]any{"parent": seed.A}))
			rig.RequireResolvedStatesKept(t, seed.IssueNames, before)
		})
		t.Run("a clear of M2's own priority", func(t *testing.T) {
			seed := rig.FreshSeed(t)
			before := rig.ReadResolvedStates(t, seed.M2, seed.M2c)
			apitest.RequireP0Refusal(t, shared.Send(t, http.MethodPatch, "/api/v2/issues/"+seed.M2, map[string]any{"priority": nil}))
			rig.RequireResolvedStatesKept(t, seed.IssueNames, before)
		})
	},
}

// TestEveryOperationThatTakesAPriorityOrAParentRunsTheP0Rows (R10): under the shared token, on a
// fresh seed each, at the /api/v1 and /api/v2 issue writes: the create with no priority under A by
// a session that is not A's architect, the PATCH that moves an issue with no priority under A, and
// the PATCH that clears M2's own priority are each refused 403 naming p0 and write nothing.
func TestEveryOperationThatTakesAPriorityOrAParentRunsTheP0Rows(t *testing.T) {
	t.Parallel()
	rig := newResolvedRig(t, testserver.TestServerOptions{})
	for _, operation := range slices.Sorted(maps.Keys(resolvedP0Requests)) {
		t.Run(operation, func(t *testing.T) { resolvedP0Requests[operation](t, rig) })
	}
}
