package specpush

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specchange"
	"github.com/sjawhar/envoy/internal/dispatch/specstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time, under storetest.Main.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// specRepo is the repository CORE names as its spec source, on the branch main.
const specRepo = "acme/app"

// The commits of the fake repository, each a full 40-hex SHA.
const (
	commitMain     = "1000000000000000000000000000000000000000"
	commitApproved = "2000000000000000000000000000000000000000"
	commitSquash   = "3000000000000000000000000000000000000000"
	commitAgain    = "4000000000000000000000000000000000000000"
	commitWrites   = "5000000000000000000000000000000000000000"
	commitRemoves  = "6000000000000000000000000000000000000000"
	commitFault    = "7000000000000000000000000000000000000000" // + the row's digit
)

// seed is the change request whose approval writes the first approved spec of specRepo: two
// statements, the check of one, and three components, one of them an interface that joins two.
var seed = []string{
	"an-order-is-paid-once|:::requirement{#an-order-is-paid-once kind=\"behavior\" about=\"billing\"}\nAn order is paid once.\n:::\n",
	"a-bill-names-its-order|:::requirement{#a-bill-names-its-order kind=\"behavior\" about=\"billing\"}\nA bill names its order.\n:::\n",
	"a-second-payment-is-refused|:::check{#a-second-payment-is-refused statement=\"an-order-is-paid-once\" subject=\"code\" procedure=\"agent\"}\n" +
		"Claim: A second payment of one order is refused.\n\nProcedure: An agent pays one order two times.\n\nFailing example: A build that takes the second payment.\n:::\n",
	"billing|:::component{#billing name=\"Billing\"}\nIt takes the payment of each order.\n:::\n",
	"bank|:::component{#bank name=\"Bank\"}\nIt holds the money of the payments.\n:::\n",
	"ledger|:::component{#ledger name=\"Ledger\"}\nIt keeps the record of each payment.\n:::\n",
	"billing-to-bank|:::component{#billing-to-bank name=\"Billing to bank\" kind=\"interface\" joins=\"bank billing\"}\nBilling sends each payment to the bank.\n:::\n",
}

var person = model.Actor{Kind: "user", ID: "alice"}

// approve writes one approval of the change request of issue, each block `<id>|<block>`, into the
// approved spec of specRepo in CORE.
func approve(t *testing.T, database *store.Store, issue string, blocks ...string) {
	t.Helper()
	ctx := context.Background()
	var read []specchange.Block
	for _, block := range blocks {
		id, text, _ := strings.Cut(block, "|")
		read = append(read, specchange.Block{Address: issue + "/spec#" + id, Text: text})
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := specstore.Apply(ctx, tx, specstore.Input{Project: "CORE", Repo: specRepo, Issue: issue,
		Request: specchange.FromBlocks(issue, read), ChecksIncluded: true,
		Provenance: specstore.Provenance{Act: specstore.ActApproval, Issue: issue, Person: person}, Who: person}, specstore.RunNow(ctx, tx)); err != nil {
		t.Fatalf("approve %s: %v", issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// approvedFiles is the current approved spec of specRepo as the spec files print it: each current
// node's block, in the order of ids, in one file.
func approvedFiles(t *testing.T, database *store.Store, leaveOut ...string) map[string]string {
	t.Helper()
	approved, err := specstore.Approved(context.Background(), database.Pool, "CORE", specRepo)
	if err != nil {
		t.Fatalf("read the approved spec: %v", err)
	}
	var blocks []string
	for _, id := range slices.Sorted(maps.Keys(approved.Nodes)) {
		node := approved.Nodes[id]
		if node.Removed || slices.Contains(leaveOut, id) {
			continue
		}
		blocks = append(blocks, node.Versions[len(node.Versions)-1].Block)
	}
	return map[string]string{"spec.md": strings.Join(blocks, "\n")}
}

// fakeGitHub is the App surface the comparer reads: the installation and token of a repository,
// the subtree of .dispatch/spec at a commit, its blobs, and the merge base of a branch and a
// commit. A commit with no files has no .dispatch/spec, which GitHub answers 404. A blob's id is
// the digest of its content, so identical files share one, as git's do.
type fakeGitHub struct {
	t *testing.T

	mu       sync.Mutex
	commits  map[string]map[string]string // commit -> file name -> content
	bases    map[string]string            // "<branch>...<commit>" -> merge base
	requests []string
	blobs    int
	trees    int
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	return &fakeGitHub{t: t, commits: map[string]map[string]string{}, bases: map[string]string{}}
}

func (f *fakeGitHub) commit(sha string, files map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits[sha] = files
}

func (f *fakeGitHub) base(branch, sha, base string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bases[branch+"..."+sha] = base
}

// reads is the number of requests, tree reads and blob reads so far.
func (f *fakeGitHub) reads() (requests, trees, blobs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests), f.trees, f.blobs
}

func blobID(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:20])
}

func (f *fakeGitHub) handler() http.HandlerFunc {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":7,"app_slug":"dispatch-test","permissions":{"contents":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"token":"ghs_fake_spec","expires_at":"2999-01-01T00:00:00Z"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.trees++
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		if dir != Dir {
			f.t.Errorf("tree read %q is not the %s subtree", r.PathValue("ref"), Dir)
		}
		files, held := f.commits[commit]
		if !held || len(files) == 0 {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		digest := sha256.New()
		entries := []map[string]any{}
		for _, name := range slices.Sorted(maps.Keys(files)) {
			fmt.Fprintf(digest, "%s\x00%s\x00", name, files[name])
			entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": blobID(files[name]), "size": len(files[name])})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"sha": hex.EncodeToString(digest.Sum(nil))[:40], "truncated": false, "tree": entries}); err != nil {
			f.t.Errorf("encode tree: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.blobs++
		for _, files := range f.commits {
			for _, content := range files {
				if blobID(content) == r.PathValue("sha") {
					fmt.Fprintf(w, `{"content":%q,"encoding":"base64"}`, base64.StdEncoding.EncodeToString([]byte(content)))
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{range}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		base, held := f.bases[r.PathValue("range")]
		if !held {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"status":"ahead","merge_base_commit":{"sha":%q},"commits":[]}`, base)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		mux.ServeHTTP(w, r)
	}
}

// rig is a database whose project CORE names specRepo a spec source on main, with the seed's
// approved spec, a fake GitHub, and the comparer that reads it.
type rig struct {
	database *store.Store
	github   *fakeGitHub
	comparer *Comparer
}

func newRig(t *testing.T) *rig {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into spec_sources (project_key, repo, branch, created_by) values ('CORE', $1, 'main', '{"kind":"user","id":"alice"}')`, specRepo); err != nil {
		t.Fatalf("seed spec source: %v", err)
	}
	approve(t, database, "<issue 1>", seed...)
	fake := newFakeGitHub(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}, githubtest.Server(t, githubtest.Spec{Handle: fake.handler()}))
	if err != nil {
		t.Fatal(err)
	}
	return &rig{database: database, github: fake, comparer: NewComparer(database, client)}
}

// push hands the comparer a push of branch to specRepo at commit, in GitHub's case of the
// repository's name, and fails the test on its error.
func (r *rig) push(t *testing.T, branch, commit string) {
	t.Helper()
	if err := r.comparer.SpecPushed(context.Background(), "Acme/App", branch, commit); err != nil {
		t.Fatalf("push of %s at %s: %v", branch, commit, err)
	}
}

func (r *rig) read(t *testing.T, commit string) Comparison {
	t.Helper()
	comparison, err := Read(context.Background(), r.database.Pool, "CORE", specRepo, commit)
	if err != nil {
		t.Fatalf("read the comparison of %s: %v", commit, err)
	}
	return comparison
}

// The files of a change may hold only texts that the approved spec held (R2), and Dispatch compares
// them at each push of the change: v-two-specs's five never-held controls, each a push of a branch
// whose files hold one text that the approved spec never held, fail the comparison, and the
// problem names the node, its file and line, and the rule. The first holds a planted word in a
// statement. The files that hold the approved texts pass.
func TestAPushIsComparedAndEachTextTheApprovedSpecNeverHeldNamesItsNode(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	approved := approvedFiles(t, r.database)["spec.md"]
	r.github.commit(commitMain, map[string]string{"spec.md": approved})
	r.push(t, "main", commitMain)
	if comparison := r.read(t, commitMain); !comparison.Passes() || len(comparison.Problems) != 0 || len(comparison.Unparsed) != 0 {
		t.Fatalf("the files that hold each approved text read %+v, want a comparison that passes", comparison)
	}
	for i, row := range []struct {
		name, from, to, node, rule string
	}{
		{"a statement with one planted word", "An order is paid once.", "An order is paid PLANTED once.", "an-order-is-paid-once", "unapproved-text"},
		{"a statement the approved spec does not hold", "A bill names its order.\n:::\n",
			"A bill names its order.\n:::\n\n:::requirement{#a-refund-returns-the-payment kind=\"behavior\" about=\"billing\"}\nA refund returns the payment of an order.\n:::\n",
			"a-refund-returns-the-payment", "unapproved-id"},
		{"a check in a text never held", "A second payment of one order is refused.", "A second payment of one order is taken.", "a-second-payment-is-refused", "unapproved-text"},
		{"a component whose purpose was never held", "It takes the payment of each order.", "It takes the payments of each order.", "billing", "unapproved-text"},
		{"an interface whose joins were never held", `joins="bank billing"`, `joins="bank ledger"`, "billing-to-bank", "unapproved-text"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if !strings.Contains(approved, row.from) {
				t.Fatalf("the approved files hold no %q", row.from)
			}
			commit := commitFault[:39] + fmt.Sprint(i)
			r.github.commit(commit, map[string]string{"spec.md": strings.Replace(approved, row.from, row.to, 1)})
			r.github.base("main", commit, commitMain)
			r.push(t, "feature/"+fmt.Sprint(i), commit)
			comparison := r.read(t, commit)
			if comparison.Passes() {
				t.Fatalf("the comparison of %s passes; want it to fail on %s", row.name, row.node)
			}
			if len(comparison.Problems) != 1 {
				t.Fatalf("the comparison names %+v; want one problem, of %s", comparison.Problems, row.node)
			}
			problem := comparison.Problems[0]
			if problem.Node != row.node || problem.Rule != row.rule || problem.Pos.File != Dir+"/spec.md" || problem.Pos.Line < 1 {
				t.Errorf("the problem is %+v; want %s, %s, at a line of %s/spec.md", problem, row.node, row.rule, Dir)
			}
			if comparison.Base != commitMain || comparison.Branch != "feature/"+fmt.Sprint(i) {
				t.Errorf("the comparison is of %s from %s; want feature/%d from %s", comparison.Branch, comparison.Base, i, commitMain)
			}
		})
	}
}

// A squash commit lands on main with no comparison before it, since no branch held it: its push to
// the source's own branch is snapshotted all the same, as its own base, and its comparison reads.
// A build that skips the pushes of the source's branch fails here.
func TestASquashCommitOnTheSourceBranchGetsItsSnapshot(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.commit(commitSquash, approvedFiles(t, r.database))
	r.push(t, "main", commitSquash)
	comparison := r.read(t, commitSquash)
	if comparison.Base != commitSquash || comparison.Branch != "main" || !comparison.Passes() || len(comparison.Written) != 0 {
		t.Errorf("the squash commit reads %+v; want its own base, main, a comparison that passes and no statement written", comparison)
	}
}

// The statements a change writes are those whose text, parent, relations or checks differ between
// its base and its head, and that the head still holds: a statement the change removes from the
// files is no statement it writes (specgraph.Changes minus removed). A statement of the approved
// spec that the files leave out is named as not in the files.
func TestTheStatementsAChangeWritesAreItsChangesLessItsRemovals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.commit(commitMain, approvedFiles(t, r.database, "a-bill-names-its-order"))
	r.push(t, "main", commitMain)
	r.github.commit(commitWrites, approvedFiles(t, r.database))
	r.github.base("main", commitWrites, commitMain)
	r.push(t, "feature/writes", commitWrites)
	if writes := r.read(t, commitWrites); !writes.Passes() || !slices.Equal(writes.Written, []string{"a-bill-names-its-order"}) {
		t.Errorf("the change that adds a-bill-names-its-order reads %+v; want it to pass and write that statement alone", writes)
	}
	r.github.commit(commitRemoves, approvedFiles(t, r.database, "a-bill-names-its-order", "an-order-is-paid-once", "a-second-payment-is-refused"))
	r.github.base("main", commitRemoves, commitMain)
	r.push(t, "feature/removes", commitRemoves)
	removes := r.read(t, commitRemoves)
	if !removes.Passes() || len(removes.Written) != 0 {
		t.Errorf("the change that removes an-order-is-paid-once reads %+v; want it to pass and write no statement", removes)
	}
	if !slices.Contains(removes.NotCurrent, NotCurrent{Kind: "statement", ID: "an-order-is-paid-once", Current: 1}) {
		t.Errorf("the change that removes an-order-is-paid-once names %+v; want the statement not in the files", removes.NotCurrent)
	}
}

// The comparison is read at each read against the approved spec as it is then (R2, the later
// approval of v-two-specs): after the person approves a changed text, files that hold the earlier
// text still pass, and the statement reads as held at its earlier version.
func TestALaterApprovalLeavesTheEarlierTextPassingAndNotCurrent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.github.commit(commitApproved, approvedFiles(t, r.database))
	r.github.base("main", commitApproved, commitMain)
	r.github.commit(commitMain, approvedFiles(t, r.database))
	r.push(t, "feature/earlier", commitApproved)
	approve(t, r.database, "<issue 2>", "an-order-is-paid-once|:::requirement{#an-order-is-paid-once kind=\"behavior\" about=\"billing\" base=\"1\"}\nAn order is paid once, and a second payment is refused.\n:::\n")
	comparison := r.read(t, commitApproved)
	if !comparison.Passes() {
		t.Fatalf("the files with the earlier text read %+v after the later approval; want them to pass", comparison)
	}
	if want := (NotCurrent{Kind: "statement", ID: "an-order-is-paid-once", Held: 1, Current: 2}); !slices.Contains(comparison.NotCurrent, want) {
		t.Errorf("the comparison names %+v as not current; want %+v", comparison.NotCurrent, want)
	}
}

// A push of a repository that no project names a spec source of reads nothing from GitHub; a
// commit Dispatch holds no push of reads as no comparison, never as the empty tree; and a second
// commit whose spec files equal the first's reads its tree and no blob again.
func TestAPushReadsGitHubOnlyForASpecSourceAndEachBlobOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if err := r.comparer.SpecPushed(context.Background(), "acme/other", "main", commitMain); err != nil {
		t.Fatalf("a push of a repository that is no spec source: %v", err)
	}
	if requests, _, _ := r.github.reads(); requests != 0 {
		t.Errorf("a push of a repository that is no spec source made %d GitHub requests; want 0", requests)
	}
	if _, err := Read(context.Background(), r.database.Pool, "CORE", specRepo, commitMain); !errors.Is(err, ErrNoComparison) {
		t.Errorf("a read of a commit never pushed answers %v; want ErrNoComparison", err)
	}
	files := approvedFiles(t, r.database)
	r.github.commit(commitMain, files)
	r.push(t, "main", commitMain)
	_, trees, blobs := r.github.reads()
	if trees != 1 || blobs != 1 {
		t.Fatalf("the first push read %d trees and %d blobs; want 1 and 1", trees, blobs)
	}
	r.github.commit(commitAgain, files)
	r.push(t, "main", commitAgain)
	if _, trees, blobs := r.github.reads(); trees != 2 || blobs != 1 {
		t.Errorf("a second commit with the same spec files read %d trees and %d blobs in all; want 2 and 1", trees, blobs)
	}
	if comparison := r.read(t, commitAgain); !comparison.Passes() {
		t.Errorf("the second commit reads %+v; want a comparison that passes", comparison)
	}
}
