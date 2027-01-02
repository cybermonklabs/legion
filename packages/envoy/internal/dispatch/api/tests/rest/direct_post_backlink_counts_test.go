//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/resttest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func writeBaseIssue(t *testing.T, database *store.Store, project, key string) {
	t.Helper()
	resttest.ExecAll(t, database, "write the base's project and issue",
		[]any{`insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project},
		[]any{`insert into issues (key, project_key, number, title, created_by, rank)
		       values ($1, $2, 1, 'A cited issue', '{"kind":"user","id":"alice"}', 'U0001')`, key, project},
	)
	appendBaseEvent(t, database, "", project, "project.created",
		map[string]any{"key": project, "name": project, "open_asks": 0, "gated_steps": []string{}})
	var issue model.Issue
	if err := database.Pool.QueryRow(context.Background(), `
		select key, project_key, number, title, status, rank, created_at, updated_at from issues where key = $1`, key,
	).Scan(&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Status, &issue.Rank, &issue.CreatedAt, &issue.UpdatedAt); err != nil {
		t.Fatalf("read the base's issue: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	issue.CreatedBy, issue.Labels, issue.BlockedBy, issue.Advances = &alice, []string{}, []string{}, []model.IssueAdvance{}
	issue.Components = model.IssueComponents{Mode: "inherit", IDs: []string{}, Unknown: []string{}}
	issue.ExternalLinks = []model.ExternalLink{}
	appendBaseEvent(t, database, key, "", "issue.created", model.NewIssueEventPayload(issue, model.ReferenceChanges{}))
}

func referencedTargets(t *testing.T, database *store.Store, post, key, ask string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select distinct e.to_kind || ' ' || e.to_id from (
			select r.to_kind, r.to_id from refs r where r.from_kind = 'comment' and r.from_id = $1
			union all
			select b.to_kind, b.to_id from comment_block_refs b where b.comment_id = $1::uuid
		) e
		where (e.to_kind = 'issue' and e.to_id = $2) or (e.to_kind = 'ask' and e.to_id = $3)
		order by 1`, post, key, ask)
	if err != nil {
		t.Fatalf("read the references of post %s: %v", post, err)
	}
	targets, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the references of post %s: %v", post, err)
	}
	return targets
}

type backlinkCountReader struct {
	name string
	read func(path string) *httptest.ResponseRecorder
}

func issueBacklinkCounts(t *testing.T, reader backlinkCountReader, key, ask string) map[string][2]int {
	t.Helper()
	counts := map[string][2]int{}
	for version, path := range map[string]string{
		"v1": "/api/v1/issues/" + key,
		"v2": "/api/v2/issues/" + key + "?include=referenced_by_count,open_asks",
	} {
		response := reader.read(path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", path, reader.name, response.Code, response.Body.String())
		}
		read := apitest.DecodeBody[struct {
			ReferencedByCount *int                       `json:"referenced_by_count"`
			OpenAsks          []apitest.AskBacklinkCount `json:"open_asks"`
		}](t, response)
		if read.ReferencedByCount == nil {
			t.Fatalf("GET %s as %s answers no referenced_by_count: %s", path, reader.name, response.Body.String())
		}
		at := slices.IndexFunc(read.OpenAsks, func(open apitest.AskBacklinkCount) bool { return open.ID == ask })
		if at < 0 || read.OpenAsks[at].ReferencedByCount == nil {
			t.Fatalf("GET %s as %s answers no referenced_by_count of the open ask %s: %s", path, reader.name, ask, response.Body.String())
		}
		counts[version] = [2]int{*read.ReferencedByCount, *read.OpenAsks[at].ReferencedByCount}
	}
	return counts
}

// TestADirectPostCountsTowardNoReferencedByCount: a reference whose source is a post of no issue
// and no document, or the message of one, raises no referenced_by_count and is in no list of what
// references its target, for any reader, a reader of its conversation among them.
// Issue K, its ask A and a direct message to S naming both by their dispatch:// addresses are
// written as the release before this one stored them, and release 1's copy carries the message to
// a comment; a release-1 direct post to S names both and a document D; a release-1 reply in the
// carried conversation names K. Each post's references are drained. By SQL the test then writes a
// refs row to K from the carried message, since no build indexes a reference from a message with no
// issue, and links to K, A and D from a further post to S that lie in none of its blocks
// (apitest.SeedPostLink). Then K's referenced_by_count at v1 and v2, and A's among K's open_asks at
// each version, read as S, as alice, who wrote the posts, as T, a session outside the conversation,
// and as bob, a person outside it, live before and while a private project exists and once the kept
// count's worker has filled A's row, are each what they were before any post's references were
// written, where an issue comment naming K, A and D raised K's and A's by one; A's filled row holds
// that count. Before and while the private project exists, each list of what references K, A or D
// holds the issue comment and none of the posts for each of the four, and each total of such a list
// is the number of its rows. Inside the carried conversation the reply stays listed, as a reply to
// the carried post, for S and alice.
//
// Controls, each shown once: the count's arms counting a direct post's references, and bob's count
// of K rises; the issue arm counting a source message of no issue, and bob's count of K rises by
// the seeded row.
//
// Production changes that fail it: a list that holds a direct post for a reader of its
// conversation; one that leaves a post out only where one of its blocks holds the link; a total
// that counts a post its list leaves out; a read of the carried post that leaves out its replies.
func TestADirectPostCountsTowardNoReferencedByCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key := apitest.BrokerTestProject + "-1"
	var ask, historical string
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		writeBaseIssue(t, database, apitest.BrokerTestProject, key)
		if err := database.Pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Ship it?') returning id::text`,
			key).Scan(&ask); err != nil {
			t.Fatalf("write the base's ask: %v", err)
		}
		appendBaseEvent(t, database, key, "", "ask.opened", map[string]any{"id": ask})
		if err := database.Pool.QueryRow(ctx, `
			insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
			apitest.DirectText("The base's direct message naming dispatch://"+key+" and dispatch://"+key+"/ask/"+ask+"."),
			"session:"+apitest.DirectSession).Scan(&historical); err != nil {
			t.Fatalf("write the base's direct message to S: %v", err)
		}
	})
	rig := testserver.NewDirectPostRigOn(t, testserver.TestServerOptions{Store: database})
	var owner *string
	if err := rig.Database.Pool.QueryRow(ctx, `select direct_session_id from comments where id = $1 and issue_key is null and artifact_id is null`,
		historical).Scan(&owner); err != nil || owner == nil || *owner != apitest.DirectSession {
		t.Fatalf("the copy carried the base's direct message as a post owned by %v (%v), want a post of no issue and no document owned by %s", owner, err, apitest.DirectSession)
	}

	byToken := func(token string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return rig.AsSession(t, token, http.MethodGet, path, nil)
		}
	}
	s := backlinkCountReader{"S by its own token", byToken(rig.SessionToken(apitest.DirectSession, false))}
	outside := backlinkCountReader{"T, a session outside the conversation, by its own token", byToken(rig.SessionToken(apitest.StrangerSession, false))}
	bob := backlinkCountReader{"bob, a person outside the conversation", func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
	}}
	alice := backlinkCountReader{"alice, who wrote the posts", func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
	}}
	readers := []backlinkCountReader{s, alice, outside, bob}
	names := " dispatch://" + key + " and dispatch://" + key + "/ask/" + ask + "."
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Cited notes", "# Cited notes\n\nThe document the posts cite.\n")
	cites := " dispatch://" + apitest.BrokerTestProject + "/artifact/" + document.Slug + "."

	before := map[string]map[string][2]int{}
	for _, reader := range readers {
		before[reader.name] = issueBacklinkCounts(t, reader, key, ask)
	}
	issueComment := testserver.PostID(t, rig.AnsweredComment(t, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{"body": apitest.DirectText("An issue comment naming") + names + cites}))
	want := map[string]map[string][2]int{}
	for _, reader := range readers {
		want[reader.name] = issueBacklinkCounts(t, reader, key, ask)
		for version, counts := range want[reader.name] {
			if was := before[reader.name][version]; counts != [2]int{was[0] + 1, was[1] + 1} {
				t.Fatalf("%s's counts of %s and its ask at %s are %v after an issue comment names both, want each one more than %v", reader.name, key, version, counts, was)
			}
		}
	}
	if targets := referencedTargets(t, rig.Database, historical, key, ask); len(targets) != 0 {
		t.Fatalf("the carried post names %v before its references are drained, want nothing", targets)
	}

	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post naming")+names+cites)
	replied := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+apitest.DirectSession+"/comments",
		map[string]any{"body": apitest.DirectText("A reply in the carried conversation naming") + " dispatch://" + key + ".", "delivery": "steer", "reply_to": historical}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("alice's reply in the carried conversation: status=%d body=%s, want 201", replied.Code, replied.Body.String())
	}
	reply := testserver.PostID(t, replied)
	planted := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post whose text names nothing"))
	testserver.AwaitIntentsSettled(t, rig.Database, reply)
	testserver.ReconcileBlockIndexPass(t, (*api.ServerDepsForTest(rig.Served)))
	posts := map[string]string{"the carried post": historical, "the direct post": post, "the reply": reply}
	for what, id := range posts {
		named := []string{"ask " + ask, "issue " + key}
		if id == reply {
			named = []string{"issue " + key}
		}
		if targets := referencedTargets(t, rig.Database, id, key, ask); !slices.Equal(targets, named) {
			t.Errorf("%s's drained references name %v, want %v", what, targets, named)
		}
	}
	apitest.SeedExec(t, rig.Database, "the carried message's reference to K",
		`insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('message', $1, 'mentions', 'issue', $2)`, historical, key)
	for _, target := range [][2]string{{"issue", key}, {"ask", ask}, {"artifact", document.RefKey}} {
		apitest.SeedPostLink(t, rig.Database, planted, target[0], target[1])
	}
	posts["the post whose links lie in no block"] = planted

	requireCounts := func(when string) {
		t.Helper()
		for _, reader := range readers {
			for version, counts := range issueBacklinkCounts(t, reader, key, ask) {
				if counts != want[reader.name][version] {
					t.Errorf("%s: %s's counts of %s and of its ask at %s are %v, want %v, the counts without the posts",
						when, reader.name, key, version, counts, want[reader.name][version])
				}
			}
		}
	}
	read := func(when string, reader backlinkCountReader, path string) *httptest.ResponseRecorder {
		t.Helper()
		response := reader.read(path)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s as %s: status=%d body=%s", when, path, reader.name, response.Code, response.Body.String())
		}
		return response
	}
	listOfK, rowsOfK := "/issues/"+key+"/references", "?"+apitest.ReferenceRowsQuery("dispatch://"+key, "header").Encode()
	lists := []string{
		"/api/v1" + listOfK, "/api/v1" + listOfK + "?direction=in&limit=200",
		"/api/v2" + listOfK + "?relation=linked_from&limit=200", "/api/v2" + listOfK + "?relation=mentions_in&limit=200",
		"/api/v2/issues/" + key + "/reference-summary", "/api/v2/reference-rows" + rowsOfK + "&limit=200",
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		lists = append(lists, version+"/artifacts/"+document.ID+"/references")
		for _, target := range []string{key, key + "/ask/" + ask, apitest.BrokerTestProject + "/artifact/" + document.Slug} {
			lists = append(lists, version+"/references?to=dispatch://"+target)
		}
	}
	type countedList struct {
		Items             []any `json:"items"`
		Total             int   `json:"total"`
		More              bool  `json:"more"`
		Count             int   `json:"count"`
		ReferencedByCount int   `json:"referenced_by_count"`
	}
	requireLists := func(when string) {
		t.Helper()
		for _, reader := range readers {
			for _, path := range lists {
				body := read(when, reader, path).Body.String()
				if !strings.Contains(body, issueComment) {
					t.Errorf("%s: GET %s as %s lists no issue comment %s: %s", when, path, reader.name, issueComment, body)
				}
				for what, id := range posts {
					if strings.Contains(body, id) {
						t.Errorf("%s: GET %s as %s names %s %s: %s", when, path, reader.name, what, id, body)
					}
				}
			}
			linked := apitest.DecodeBody[countedList](t, read(when, reader, "/api/v1"+listOfK+"?direction=in&limit=200"))
			counted := apitest.DecodeBody[countedList](t, read(when, reader, "/api/v1"+listOfK+"?counts=only")).ReferencedByCount
			if linked.Total != len(linked.Items) || counted != len(linked.Items) {
				t.Errorf("%s: as %s, the page of what links to K holds %d rows, its total is %d and the count is %d, want each the number of rows",
					when, reader.name, len(linked.Items), linked.Total, counted)
			}
			drawn := apitest.DecodeBody[countedList](t, read(when, reader, "/api/v2/reference-rows"+rowsOfK+"&limit=200"))
			rowCount := apitest.DecodeBody[countedList](t, read(when, reader, "/api/v2/reference-row-count"+rowsOfK)).Count
			if drawn.More || rowCount != len(drawn.Items) {
				t.Errorf("%s: as %s, one page holds %d of K's reference rows, more %t, and their count is %d, want the number of rows on one whole page",
					when, reader.name, len(drawn.Items), drawn.More, rowCount)
			}
		}
		for _, reader := range []backlinkCountReader{s, alice} {
			for _, version := range []string{"/api/v1", "/api/v2"} {
				if body := read(when, reader, version+"/references?to=dispatch://"+rig.Issue+"/comment/"+historical).Body.String(); !strings.Contains(body, reply) {
					t.Errorf("%s: the read of the carried post at %s as %s lists no reply %s: %s", when, version, reader.name, reply, body)
				}
			}
		}
		named := []string{"ask " + ask, "issue " + key}
		if targets := referencedTargets(t, rig.Database, planted, key, ask); !slices.Equal(targets, named) {
			t.Errorf("%s: the links of post %s that lie in no block name %v, want %v", when, planted, targets, named)
		}
	}
	requireCounts("read live")
	requireLists("with no private project")

	rig.PrivateProject(t, "PRBC")
	apitest.SeedExec(t, rig.Database, "the filled session pairs", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, rig.Database, "S's act in the private project", `insert into session_projects (session_id, project_key) values ($1, 'PRBC')`, apitest.DirectSession)
	if _, err := access.TieSession(ctx, rig.Database.Pool, apitest.DirectSession, apitest.BrokerTestPerson, access.ProofHeld); err != nil {
		t.Fatalf("tie S to alice: %v", err)
	}
	requireCounts("read live while a private project exists")
	requireLists("while a private project exists")

	workerContext, stopWorker := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		(&refs.KeptCounts{Pool: rig.Database.Pool}).Run(workerContext, nil)
	}()
	defer func() { stopWorker(); <-stopped }()
	kept := testwait.Until(t, "the kept count's worker to fill ask "+ask+"'s row of backlink_counts, with no mark or pending row left",
		func() (int, bool) {
			var count int
			err := rig.Database.Pool.QueryRow(ctx, `
				select c.count from backlink_counts c
				where c.target_kind = 'ask' and c.target_id = $1
					and not exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = c.target_id)
					and not exists (select 1 from backlink_pending)`, ask).Scan(&count)
			return count, err == nil
		})
	if wantAsk := want[s.name]["v1"][1]; kept != wantAsk {
		t.Errorf("ask %s's filled row of backlink_counts holds %d, want %d, the count without the posts", ask, kept, wantAsk)
	}
	requireCounts("with the kept count filled, while a private project exists")
}
