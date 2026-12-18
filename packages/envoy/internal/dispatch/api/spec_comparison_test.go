package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specchange"
	"github.com/sjawhar/envoy/internal/dispatch/specstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// specComparisonRead is GET /api/v1/projects/{key}/spec/{owner}/{repo}/comparison's answer.
type specComparisonRead struct {
	Project  string `json:"project"`
	Repo     string `json:"repo"`
	Commit   string `json:"commit"`
	Branch   string `json:"branch"`
	Base     string `json:"base"`
	Passes   bool   `json:"passes"`
	Unparsed []struct {
		Node string `json:"node"`
	} `json:"unparsed"`
	Problems []struct {
		File   string `json:"file"`
		Line   int    `json:"line"`
		Node   string `json:"node"`
		Rule   string `json:"rule"`
		Detail string `json:"detail"`
	} `json:"problems"`
	NotCurrent []struct {
		Kind    string `json:"kind"`
		ID      string `json:"id"`
		Held    int    `json:"held"`
		Current int    `json:"current"`
	} `json:"not_current"`
	Removed []string `json:"removed"`
	Written []string `json:"written"`
}

// The fixture of the comparison route: the repository CORE names a spec source, a change pushed
// to a feature branch, and the commit of main it is compared from.
const (
	comparedRepo = "acme/app"
	comparedHead = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	comparedBase = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

// approveSpecBlocks writes one approval of a change request into the approved spec of repo in
// project, as specstore.Apply writes a person's approval: the request of one issue whose blocks
// are blocks, each `<id>|<block>`.
func approveSpecBlocks(t *testing.T, database *store.Store, project, repo string, blocks ...string) {
	t.Helper()
	ctx := context.Background()
	issue := project + "-1"
	var read []specchange.Block
	for _, block := range blocks {
		id, text, _ := strings.Cut(block, "|")
		read = append(read, specchange.Block{Address: issue + "/spec#" + id, Text: text})
	}
	person := model.Actor{Kind: "user", ID: "alice"}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := specstore.Apply(ctx, tx, specstore.Input{Project: project, Repo: repo, Request: specchange.FromBlocks(issue, read), ChecksIncluded: true,
		Provenance: specstore.Provenance{Act: specstore.ActApproval, Issue: issue, Person: person}, Who: person}, specstore.RunNow(ctx, tx)); err != nil {
		t.Fatalf("approve the change request of %s: %v", issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// storeSpecPush stores, as the comparer stores a push (internal/dispatch/specpush), the spec files
// of commit with files, and the push of commit to branch of repo for project from base.
func storeSpecPush(t *testing.T, database *store.Store, project, repo, commit, branch, base string, files map[string]string) {
	t.Helper()
	ctx := context.Background()
	named := map[string]string{}
	for name, content := range files {
		sum := sha256.Sum256([]byte(content))
		blob := hex.EncodeToString(sum[:20])
		named[name] = blob
		if _, err := database.Pool.Exec(ctx, `insert into spec_blobs (repo, blob_sha, content) values ($1, $2, $3) on conflict do nothing`, repo, blob, []byte(content)); err != nil {
			t.Fatalf("store a blob: %v", err)
		}
	}
	encoded, err := json.Marshal(named)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into spec_snapshots (repo, commit_sha, tree_sha, files) values ($1, $2, 'tree', $3) on conflict do nothing`, repo, commit, encoded); err != nil {
		t.Fatalf("store the snapshot of %s: %v", commit, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into spec_pushes (project_key, repo, commit_sha, branch, source_branch, base_sha) values ($1, $2, $3, $4, 'main', $5) on conflict do nothing`,
		project, repo, commit, branch, base); err != nil {
		t.Fatalf("store the push of %s: %v", commit, err)
	}
}

// approvedSpecFiles is the current approved spec of repo in project as the spec files print it:
// each node's current document, in the order of ids, in one file.
func approvedSpecFiles(t *testing.T, database *store.Store, project, repo string) map[string]string {
	t.Helper()
	approved, err := specstore.Approved(context.Background(), database.Pool, project, repo)
	if err != nil {
		t.Fatalf("read the approved spec: %v", err)
	}
	var documents []string
	for _, id := range slices.Sorted(maps.Keys(approved.Nodes)) {
		if node := approved.Nodes[id]; !node.Removed {
			documents = append(documents, node.Versions[len(node.Versions)-1].Document)
		}
	}
	return map[string]string{"spec.yaml": strings.Join(documents, "")}
}

// The reviewer of a change reads Dispatch's comparison of its files with the approved spec by the
// commit or by the pull request whose head it is: a statement with one word that the approved
// spec never held fails the comparison, which names the statement, its file and line and the
// rule. A commit Dispatch holds no push of is 404 SPEC_COMPARISON_NOT_FOUND, never a comparison
// of no file; a pull request Dispatch holds no head of is 404 PULL_REQUEST_NOT_FOUND; and a read
// that names neither or both is 400 COMPARISON_INPUT.
func TestTheReviewerReadsTheComparisonOfAPushByCommitOrPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := newArchitectureSourceServer(t, specSourceFake(comparedRepo))
	createReferenceAPIProject(t, handler, "CORE")
	if response := dispatchRequest(t, handler, http.MethodPut, specSourcePath("CORE", comparedRepo), map[string]any{"branch": "main"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("name %s a spec source of CORE: status=%d body=%s", comparedRepo, response.Code, response.Body.String())
	}
	approveSpecBlocks(t, database, "CORE", comparedRepo,
		"an-order-is-paid-once|:::requirement{#an-order-is-paid-once kind=\"behavior\"}\nAn order is paid once.\n:::\n")
	approved := approvedSpecFiles(t, database, "CORE", comparedRepo)["spec.yaml"]
	if !strings.Contains(approved, "An order is paid once.") {
		t.Fatalf("the approved spec file holds no statement an-order-is-paid-once:\n%s", approved)
	}
	storeSpecPush(t, database, "CORE", comparedRepo, comparedBase, "main", comparedBase, map[string]string{"spec.yaml": approved})
	storeSpecPush(t, database, "CORE", comparedRepo, comparedHead, "feature/paid", comparedBase,
		map[string]string{"spec.yaml": strings.Replace(approved, "An order is paid once.", "An order is paid PLANTED once.", 1)})
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) values ($1, 7, $2, 'feature/paid', 'main', 'open')`,
		comparedRepo, comparedHead); err != nil {
		t.Fatalf("store the head of pull request 7: %v", err)
	}

	for _, query := range []string{"commit=" + comparedHead, "pull_request=7"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/spec/"+comparedRepo+"/comparison?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the comparison by %s: status=%d body=%s", query, response.Code, response.Body.String())
		}
		read := decodeBody[specComparisonRead](t, response)
		if read.Passes || read.Commit != comparedHead || read.Base != comparedBase || read.Branch != "feature/paid" || read.Project != "CORE" || read.Repo != comparedRepo {
			t.Errorf("the comparison by %s reads %+v; want a failing comparison of %s from %s on feature/paid", query, read, comparedHead, comparedBase)
		}
		if len(read.Problems) != 1 || read.Problems[0].Node != "an-order-is-paid-once" || read.Problems[0].Rule != "unapproved-text" ||
			read.Problems[0].File != ".dispatch/spec/spec.yaml" || read.Problems[0].Line < 1 {
			t.Errorf("the comparison by %s names %+v; want one unapproved-text problem of an-order-is-paid-once in .dispatch/spec/spec.yaml", query, read.Problems)
		}
		if read.Unparsed == nil || read.NotCurrent == nil || read.Removed == nil || read.Written == nil {
			t.Errorf("the comparison by %s answers a null list: %s; want [] for an empty one", query, response.Body.String())
		}
	}

	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/spec/"+comparedRepo+"/comparison?commit="+comparedBase, nil, "alice"); response.Code != http.StatusOK ||
		!decodeBody[specComparisonRead](t, response).Passes {
		t.Errorf("the comparison of the base, whose files hold each approved text: status=%d body=%s; want 200 and a comparison that passes", response.Code, response.Body.String())
	}
	for _, refusal := range []struct {
		query, code string
		status      int
	}{
		{"commit=" + strings.Repeat("c", 40), "SPEC_COMPARISON_NOT_FOUND", http.StatusNotFound},
		{"pull_request=99", "PULL_REQUEST_NOT_FOUND", http.StatusNotFound},
		{"", "COMPARISON_INPUT", http.StatusBadRequest},
		{"commit=" + comparedHead + "&pull_request=7", "COMPARISON_INPUT", http.StatusBadRequest},
		{"pull_request=seven", "COMPARISON_INPUT", http.StatusBadRequest},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/spec/"+comparedRepo+"/comparison?"+refusal.query, nil, "alice")
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code != refusal.status || body.Code != refusal.code {
			t.Errorf("the read ?%s: status=%d body=%s; want %d %s", refusal.query, response.Code, response.Body.String(), refusal.status, refusal.code)
		}
	}
}
