//go:build testhooks

package issues_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type branchCommitConfirmations struct {
	mu        sync.Mutex
	confirmed []string
}

func (c *branchCommitConfirmations) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if conn.PgConn().TxStatus() == 'T' && strings.Contains(data.SQL, "select on_branch, checked_at from branch_commits") {
		c.mu.Lock()
		c.confirmed = append(c.confirmed, data.Args[2].(string))
		c.mu.Unlock()
	}
	return ctx
}

func (c *branchCommitConfirmations) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func (c *branchCommitConfirmations) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	taken := c.confirmed
	c.confirmed = nil
	slices.Sort(taken)
	return taken
}

type mergedFamily struct {
	handler   http.Handler
	database  *store.Store
	served    *api.ServerForTest
	confirms  *branchCommitConfirmations
	issues    []string
	checks    []string
	passes    []string
	childRepo string
}

func newMergedFamily(t *testing.T) *mergedFamily {
	t.Helper()
	family := &mergedFamily{
		confirms: &branchCommitConfirmations{}, childRepo: apitest.CloseCheckRepo + "-second", checks: []string{"k7", "k8", "k9"},
	}
	merges := map[string]string{}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true, family.childRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == "main" || merges[base] == head {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	for index := range 3 {
		pass := strings.Repeat(string(rune('a'+index)), 40)
		merges[pass] = strings.Repeat(string(rune('1'+index)), 40)
		family.passes = append(family.passes, pass)
	}
	options.Tracer = family.confirms
	family.handler, family.database, _, family.served = testserver.NewRegisteredTestServer(t, options)

	parent := testserver.IssueInRepository(t, family.handler, "CLOSE", apitest.CloseCheckRepo, "The parent of two merged children").Key
	family.issues = []string{parent}
	for index, repo := range []string{apitest.CloseCheckRepo, family.childRepo} {
		response := apitest.CreateIssueRequest(t, family.handler, map[string]any{
			"project": "CLOSE", "title": []string{"The first child", "The second child"}[index],
			"spec": "A spec.\n", "parent": parent, "repo": repo, "force": true,
		})
		apitest.RequireTaken(t, "create a child", response, http.StatusCreated)
		family.issues = append(family.issues, apitest.DecodeBody[model.Issue](t, response).Key)
	}
	for index, issue := range family.issues {
		repo := apitest.CloseCheckRepo
		if index == 2 {
			repo = family.childRepo
		}
		check, pass := family.checks[index], family.passes[index]
		apitest.CloseCheckDocument(t, family.handler, issue, apitest.CiCheckBlock(check, `when="after_merge"`))
		apitest.WriteKnownMergeOnBase(t, family.database, repo, 12+index, merges[pass], issue, "main", merges[pass])
		testserver.RecordAfterMerge(t, family.handler, issue, check, "tester", "pass", pass)
		if stands := apitest.ReadAfterMerge(t, family.handler, issue)[check].PassStands; stands.Answer != "yes" {
			t.Fatalf("before the close the check of %s stands %+v, want yes", issue, stands)
		}
	}
	return family
}

func (f *mergedFamily) read(t *testing.T, ctx context.Context, issue string) *core.CloseCheckRead {
	t.Helper()
	read, err := f.served.ReadCloseChecks(ctx, issue, nil, false)
	if err != nil {
		t.Fatalf("read the checks of %s: %v", issue, err)
	}
	return read
}

func (f *mergedFamily) confirm(t *testing.T, issue string, read *core.CloseCheckRead) error {
	t.Helper()
	tx, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	_, err = f.served.ConfirmCloseCheckRead(t.Context(), tx, issue, read)
	return err
}

func TestAStateWriteConfirmsEachClosedIssuesOwnCommitsOnce(t *testing.T) {
	t.Parallel()
	f := newMergedFamily(t)
	f.confirms.take()
	var want []string
	for index, issue := range f.issues {
		if err := f.confirm(t, issue, f.read(t, t.Context(), issue)); err != nil {
			t.Fatalf("confirm the checks of %s alone: %v", issue, err)
		}
		own := f.confirms.take()
		if !slices.Contains(own, f.passes[index]) {
			t.Fatalf("%s alone confirms the commits %v, want its pass %s among them", issue, own, f.passes[index])
		}
		want = append(want, own...)
	}
	slices.Sort(want)

	response := apitest.DispatchRequest(t, f.handler, http.MethodPut, apitest.IssueStatePath(f.issues[0]),
		map[string]any{"state": "done", "include_children": true}, "alice")
	apitest.RequireTaken(t, "close the parent and its children", response, http.StatusOK)
	if got := f.confirms.take(); !slices.Equal(got, want) {
		t.Errorf("the write confirmed the commits %v, want each issue's own once: %v", got, want)
	}
	for _, issue := range f.issues {
		apitest.CloseCheckStatus(t, f.database, issue, "done", true)
	}
}

func TestAChangedBranchAnswerStalesOnlyTheIssueThatReadIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *mergedFamily)
	}{
		{"a commit left the branch", func(t *testing.T, f *mergedFamily) {
			apitest.SeedExec(t, f.database, "the second child's commit off the branch",
				`update branch_commits set on_branch = false, checked_at = now() where sha = $1`, f.passes[2])
		}},
		{"a repository's default branch is not read any more", func(t *testing.T, f *mergedFamily) {
			f.served.Branches.DefaultBranchOf(t.Context(), nil, nil, f.childRepo, time.Now().Add(delivery.BranchCommitStaleAfter))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newMergedFamily(t)
			ctx := core.ShareGitHubFacts(t.Context())
			reads := map[string]*core.CloseCheckRead{}
			for _, issue := range f.issues[1:] {
				reads[issue] = f.read(t, ctx, issue)
			}
			tc.change(t, f)
			if err := f.confirm(t, f.issues[1], reads[f.issues[1]]); err != nil {
				t.Errorf("the first child, which read nothing that changed: %v", err)
			}
			if err := f.confirm(t, f.issues[2], reads[f.issues[2]]); !errors.Is(err, core.ErrStaleCloseChecks) {
				t.Errorf("the second child, whose answer changed: %v, want %v", err, core.ErrStaleCloseChecks)
			}
		})
	}
}
