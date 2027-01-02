//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
)

// keptPublisher keeps each run the writer hands it and answers it posted, so a pass of the writer
// settles its marks without a GitHub of its own.
type keptPublisher struct {
	mu    sync.Mutex
	posts []mergewindow.HeadPost
}

func (p *keptPublisher) Publish(_ context.Context, _ *pgxpool.Conn, _ string, posts []mergewindow.HeadPost) (mergewindow.PublishOutcome, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.posts = append(p.posts, posts...)
	return mergewindow.PublishOutcome{Complete: true}, nil
}

// postedAt answers the last run the writer handed the publisher at head.
func (p *keptPublisher) postedAt(t *testing.T, head string) mergewindow.HeadPost {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := len(p.posts) - 1; i >= 0; i-- {
		if p.posts[i].Head == head {
			return p.posts[i]
		}
	}
	t.Fatalf("the writer posted no run at %s; it posted %+v", head, p.posts)
	return mergewindow.HeadPost{}
}

// writerCarryRig is the carry rig of results_carry_test.go, #70 of apitest.CarryIssue at FormerA
// with the checks k1 and k2, and the verification writer of its repository, which reads the
// server's own records through the route's reader.
type writerCarryRig struct {
	*testserver.MarksRig
	writer    *verification.Writer
	publisher *keptPublisher
}

func newWriterCarryRig(t *testing.T) writerCarryRig {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	r := &testserver.MarksRig{Handler: handler, Database: database}
	r.Project(t, apitest.MarksProject, apitest.MarksOwnRepo)
	r.FileIssue(t, apitest.MarksProject, 1)
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+apitest.CarryIssue, "verification.md", apitest.TwoChecks)
	testserver.HoldRole(t, r.Handler, apitest.CarryIssue, "tester", apitest.CarrySession)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	publisher := &keptPublisher{}
	return writerCarryRig{MarksRig: r, publisher: publisher, writer: &verification.Writer{AppID: 1, Pool: database.Pool,
		Reader: delivery.NewVerificationReader(deps), Publisher: publisher,
		Repos: verification.RepoEntries{{Repo: apitest.MarksOwnRepo, Project: apitest.MarksProject}}}}
}

// storedK1 owes the writer the issue, runs one pass of it, and answers k1's counted records in
// the newest decision the writer stored for #70 at head.
func (r writerCarryRig) storedK1(t *testing.T, head string) []verificationCounted {
	t.Helper()
	ctx := t.Context()
	if _, err := r.Database.Pool.Exec(ctx, `insert into verification_owed (issue_key) values ($1)`, apitest.CarryIssue); err != nil {
		t.Fatalf("owe the writer %s: %v", apitest.CarryIssue, err)
	}
	lease, err := r.Database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the writer's connection: %v", err)
	}
	defer lease.Release()
	r.writer.PassForTest(ctx, lease)
	var raw []byte
	if err := r.Database.Pool.QueryRow(ctx, `
		select counted from verification_decisions where lower(repo) = lower($1) and number = 70 and head_sha = $2
		order by revision desc limit 1`, apitest.MarksOwnRepo, head).Scan(&raw); err != nil {
		t.Fatalf("read the writer's stored decision of #70 at %s: %v", head, err)
	}
	var counted []verificationCounted
	if err := json.Unmarshal(raw, &counted); err != nil {
		t.Fatalf("read the stored counted records %s: %v", raw, err)
	}
	var k1 []verificationCounted
	for _, record := range counted {
		if record.Kind == "check" && record.ID == "k1" {
			k1 = append(k1, record)
		}
	}
	return k1
}

// TestTheWritersDecisionNamesTheSourceCommitOfACarriedResult carries k1's pass from FormerA to
// #70's new head FormerB with the carry route that dispatch result --carried-from calls. The
// decision the writer stores at FormerB counts that result at FormerB and names FormerA as its
// source, carried by an agent (spec R31, R41), from the result's carried_from.
func TestTheWritersDecisionNamesTheSourceCommitOfACarriedResult(t *testing.T) {
	t.Parallel()
	r := newWriterCarryRig(t)
	r.CarrySourceResult(t, apitest.FormerA, "pass")
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	if res := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB)); res.Code != http.StatusCreated {
		t.Fatalf("carry = HTTP %d %s, want 201", res.Code, res.Body)
	}
	k1 := r.storedK1(t, apitest.FormerB)
	want := verificationCarried{From: apitest.FormerA, Answer: "agent"}
	if len(k1) != 1 || k1[0].Commit != apitest.FormerB || k1[0].Carried == nil || *k1[0].Carried != want {
		t.Fatalf("the writer's decision at %s counts k1 as %+v; want one result at %s carried as %+v", apitest.FormerB, k1, apitest.FormerB, want)
	}
}

// TestTheWritersPostedRunCountsACarriedPass passes k1 at FormerA, moves #70's head to FormerB,
// records k1's carry to FormerB with the carry route and a new pass of k2 there. The run the
// writer posts at FormerB counts both check results and names no missing check: the carried
// pass stands at FormerB as a result recorded there (spec R41).
func TestTheWritersPostedRunCountsACarriedPass(t *testing.T) {
	t.Parallel()
	r := newWriterCarryRig(t)
	r.CarrySourceResult(t, apitest.FormerA, "pass")
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	if res := apitest.BearerRequest(t, r.Handler, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB)); res.Code != http.StatusCreated {
		t.Fatalf("carry = HTTP %d %s, want 201", res.Code, res.Body)
	}
	apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k2", "pass", apitest.FormerB, map[string]any{
		"run": "bun test k2.test.ts", "surface": "api",
	}))
	if k1 := r.storedK1(t, apitest.FormerB); len(k1) != 1 || k1[0].Carried == nil {
		t.Fatalf("the writer's decision at %s counts k1 as %+v; want the carried result", apitest.FormerB, k1)
	}
	posted := r.publisher.postedAt(t, apitest.FormerB)
	if !strings.Contains(posted.Summary, "counted 2 check results") || strings.Contains(posted.Summary, "missing check") {
		t.Fatalf("the run posted at %s reads %q; want it to count k1's carried pass and k2's pass, and name no missing check", apitest.FormerB, posted.Summary)
	}
}

// TestTheWritersDecisionTakesLookalikeTextAsAnOrdinaryPass records, through the ordinary results
// route, a pass of k1 at FormerB whose observed text reads as a carry's line. The decision the
// writer stores at FormerB counts it as an ordinary pass that names no source commit: a carry is
// read from the result's carried_from alone, never from its text.
func TestTheWritersDecisionTakesLookalikeTextAsAnOrdinaryPass(t *testing.T) {
	t.Parallel()
	r := newWriterCarryRig(t)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "pass", apitest.FormerB, map[string]any{
		"run": "bun test source.test.ts", "surface": "api", "observed": "carried from " + apitest.FormerA + ": " + apitest.CarryReason,
	}))
	k1 := r.storedK1(t, apitest.FormerB)
	if len(k1) != 1 || k1[0].Commit != apitest.FormerB || k1[0].Carried != nil {
		t.Fatalf("the writer's decision at %s counts k1 as %+v; want one ordinary pass at %s that names no source", apitest.FormerB, k1, apitest.FormerB)
	}
}
