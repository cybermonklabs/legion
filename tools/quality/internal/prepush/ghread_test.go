package prepush

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const shimRepo = "acme/repo"

// graphqlRequest is a request body for gh api graphql --input, as the scripts write it.
func graphqlRequest(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A step's gh is an allowlist of the calls the repository's CI scripts make: gh api, a read of the
// run's own repository in one of their shapes, GitHub's rate limits, or a GraphQL query that is
// one of the query files the tool ships. Each allowed call is built again from its checked parts.
func TestStepGHAllowsOnlyTheScriptsShapes(t *testing.T) {
	dir := t.TempDir()
	query, err := os.ReadFile(filepath.Join("graphql", "PriorityPulls.graphql"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, body []byte) string {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	good := write("good.json", graphqlRequest(t, map[string]any{"operationName": "PriorityPulls", "query": string(query), "variables": map[string]any{"owner": "acme", "repo": "repo", "after": nil}}))
	// The same query, its whitespace and comments moved: it is the same document.
	respaced := write("respaced.json", graphqlRequest(t, map[string]any{"query": "# a comment\n" + strings.Join(strings.Fields(string(query)), "\n\t,  "), "variables": map[string]any{}}))
	for _, tc := range []struct {
		args []string
		want []string
		jq   string
	}{
		{[]string{"api", "rate_limit", "--jq", ".resources.core"}, []string{"api", "rate_limit"}, ".resources.core"},
		{[]string{"api", "repos/acme/repo/releases/tags/legion-v9.0.0"}, []string{"api", "repos/acme/repo/releases/tags/legion-v9.0.0"}, ""},
		{[]string{"api", "repos/acme/repo/compare/abc1234...def5678?per_page=100", "--paginate"}, []string{"api", "repos/acme/repo/compare/abc1234...def5678?per_page=100", "--paginate"}, ""},
		{[]string{"api", "repos/acme/repo/commits/abcdef1234567?per_page=100", "--paginate"}, []string{"api", "repos/acme/repo/commits/abcdef1234567?per_page=100", "--paginate"}, ""},
		{[]string{"api", "repos/acme/repo/pulls/7/files?per_page=100", "--paginate"}, []string{"api", "repos/acme/repo/pulls/7/files?per_page=100", "--paginate"}, ""},
		{[]string{"api", "-H", "Accept: application/vnd.github.raw", "repos/acme/repo/contents/a/b.go?ref=main"}, []string{"api", "repos/acme/repo/contents/a/b.go?ref=main", "-H", "Accept: application/vnd.github.raw"}, ""},
		{[]string{"api", "graphql", "--input", good}, []string{"api", "graphql", "--input", "-"}, ""},
		{[]string{"api", "graphql", "--input=" + respaced}, []string{"api", "graphql", "--input", "-"}, ""},
	} {
		req, err := parseGHCall(tc.args, dir, nil, shimRepo)
		if err != nil {
			t.Errorf("gh %v is refused: %v", tc.args, err)
			continue
		}
		if !slices.Equal(req.argv, tc.want) || req.jq != tc.jq {
			t.Errorf("gh %v runs as %v with jq %q, want %v with %q", tc.args, req.argv, req.jq, tc.want, tc.jq)
		}
	}
	// --input - reads the step's standard input, once, as the request.
	req, err := parseGHCall([]string{"api", "graphql", "--input", "-"}, dir, graphqlRequest(t, map[string]any{"query": string(query)}), shimRepo)
	if err != nil || !bytes.Contains(req.stdin, []byte("PriorityPulls")) {
		t.Errorf("--input - gives %+v, %v", req, err)
	}
}

// Every other call is refused: a write, the three routes by which a GraphQL mutation could pass a
// pattern match, a read of the caller's environment through jq or a template, another host, and
// any command but gh api.
func TestStepGHRefusesEverythingElse(t *testing.T) {
	dir := t.TempDir()
	query, err := os.ReadFile(filepath.Join("graphql", "PriorityPulls.graphql"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, body []byte) string {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	mutation := "mutation M { addLabelsToLabelable(input: {labelableId: \"x\", labelIds: [\"y\"]}) { clientMutationId } }"
	write("m.graphql", []byte(mutation))
	twoOps := write("two.json", graphqlRequest(t, map[string]any{"query": string(query) + "\n" + mutation, "operationName": "M"}))
	fragment := write("fragment.json", graphqlRequest(t, map[string]any{"query": "fragment F on PullRequest { number }\n" + mutation}))
	renamed := write("renamed.json", graphqlRequest(t, map[string]any{"query": string(query), "operationName": "M"}))
	extra := write("extra.json", graphqlRequest(t, map[string]any{"query": string(query), "extensions": map[string]any{}}))
	good := write("good.json", graphqlRequest(t, map[string]any{"query": string(query)}))
	queryThenMutation := write("query-then-mutation.json", graphqlRequest(t, map[string]any{"query": string(query) + "\n" + mutation}))
	for _, args := range [][]string{
		{"api", "graphql", "-F", "query=@m.graphql"},
		{"api", "graphql", "-f", "query=" + string(query) + "\n" + mutation, "-f", "operationName=M"},
		{"api", "graphql", "--input", twoOps},
		{"api", "graphql", "--input", fragment},
		{"api", "graphql", "--input", renamed},
		{"api", "graphql", "--input", extra},
		{"api", "graphql", "--input", good, "-F", "query=@m.graphql"},
		{"api", "graphql", "--input", queryThenMutation},
		{"api", "repos/acme/repo/contents/https://evil.example/x"},
		{"api", "rate_limit", "-t", "{{.}}"},
		{"api", "rate_limit", "--hostname", "evil.example"},
		{"api", "http://127.0.0.1:9/x"},
		{"api", "https://api.github.com/repos/acme/repo/pulls"},
		{"api", "/repos/acme/repo/pulls/7/files?per_page=100"},
		{"api", "repos/other/repo/releases/tags/v1"},
		{"api", "repos/acme/repo/labels", "-f", "name=x"},
		{"api", "-X", "POST", "repos/acme/repo/releases/tags/v1"},
		{"api", "--method=DELETE", "repos/acme/repo/releases/tags/v1"},
		{"api", "repos/acme/repo/releases/tags/v1", "--verbose"},
		{"api", "repos/acme/repo/releases/tags/v1", "-H", "Authorization: token x"},
		{"api", "repos/acme/repo/releases/tags/v1", "--jq", ".name"},
		{"api", "rate_limit", "--paginate", "--jq", "."},
		{"pr", "create"},
		{"auth", "token"},
		{"api"},
	} {
		if req, err := parseGHCall(args, dir, nil, shimRepo); err == nil {
			t.Errorf("gh %v is accepted as %v", args, req.argv)
		}
	}
}

// The jq expression a step passes runs here, as gh runs it, but with no environment: env and
// $ENV are empty, so a step cannot read the caller's token through it.
func TestStepJQReadsNoEnvironment(t *testing.T) {
	t.Setenv("GH_TOKEN", "the-caller-s-token")
	var out bytes.Buffer
	if err := evaluateJQ([]byte(`{"a":"<b>","n":2,"x":1.5}`), &out, `env.GH_TOKEN, $ENV.GH_TOKEN, .a, .n, .x, {a}`); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "\n\n<b>\n2\n1.50\n{\"a\":\"\\u003cb\\u003e\"}\n"; got != want {
		t.Fatalf("jq printed %q, want %q", got, want)
	}
}

// The shim reads a step's standard input only for --input -: a step's loop over a file on its
// stdin calls the shim once for each line, as it calls gh.
func TestStepGHLeavesStdinToTheStep(t *testing.T) {
	fake := fakeGH(t, map[string]string{"rate_limit": `{"a":1}`})
	dir, socket, err := ghSocket()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	stop, err := serveGH(context.Background(), socket, fake, nil, shimRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "gh")); err != nil {
		t.Fatal(err)
	}
	lines := filepath.Join(t.TempDir(), "tags")
	if err := os.WriteFile(lines, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `while IFS= read -r tag; do gh api rate_limit --jq .a > /dev/null || exit 1; echo "$tag"; done < "$1"`, "loop", lines)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), GHEnv+"="+socket)
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "one\ntwo\n" {
		t.Fatalf("the loop printed %q, %v; want both lines", out, err)
	}
}

// Each script's GraphQL query is one of the query files the tool ships: a script that changes its
// query fails here, not in a local run.
func TestTheShippedQueriesAreTheScripts(t *testing.T) {
	heredoc := regexp.MustCompile(`(?s)read -r -d '' \w+ <<\s*'GRAPHQL' \|\| true\n(.*?)\nGRAPHQL\n`)
	found := 0
	for _, script := range []string{"check-pr-text.sh", "priority-conflicts.sh"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot(t), ".github", "scripts", script))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range heredoc.FindAllSubmatch(raw, -1) {
			found++
			if _, err := allowedDocument(string(m[1]), ""); err != nil {
				t.Errorf("%s: its query is no shipped query file: %v", script, err)
			}
		}
	}
	if found != 3 {
		t.Fatalf("found %d GraphQL queries in the scripts, want 3 (PrText, ThreadComments, PriorityPulls)", found)
	}
}

// The socket a run's gh shim reaches stays within a socket path's length however long TMPDIR is
// (a run inside another run's step has a long one), in a directory only this user can read.
func TestTheGHSocketFitsALongTMPDIR(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("a-long-directory-name/", 6))
	if err := os.MkdirAll(long, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", long)
	dir, socket, err := ghSocket()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if len(socket) > 100 {
		t.Fatalf("the socket %s is %d bytes long", socket, len(socket))
	}
	stop, err := serveGH(context.Background(), socket, "true", nil, shimRepo)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the socket's directory is %v, %v; want 0700", info.Mode(), err)
	}
}

// A run whose TMPDIR is long, as a run inside another run's step has, starts its gh shim's socket.
func TestARunWithALongTMPDIRReadsGitHub(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("a-long-directory-name/", 6))
	if err := os.MkdirAll(long, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", long)
	co := runCheckout(t, "  lint:\n    needs: changes\n    runs-on: x\n    steps:\n      # prepush: check\n      - name: Lint\n        run: echo lint\n")
	var stdout, stderr bytes.Buffer
	if _, err := Run(context.Background(), runOptions(t, co, ""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
}
