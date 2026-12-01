package prepush

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A step's gh is read-only: GitHub's REST API by GET, and GraphQL queries; any other gh command,
// method or mutation is refused before it reaches GitHub.
func TestStepGHIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("query.json", `{"query":"query PriorityPulls { repository(owner: \"o\", name: \"r\") { id } }","variables":{}}`)
	write("mutation.json", `{"query":"mutation { addLabelsToLabelable(input: {}) { clientMutationId } }"}`)
	write("spaced.json", `{"query":"  # a comment\n mutation M { x }"}`)
	for _, args := range [][]string{
		{"api", "repos/o/r/pulls?state=open"},
		{"api", "-X", "GET", "repos/o/r/pulls", "-f", "state=open"},
		{"api", "--method=GET", "repos/o/r/actions/variables"},
		{"api", "graphql", "--input", "query.json"},
		{"api", "graphql", "-f", "query=query Q { viewer { login } }"},
		{"api", "repos/o/r/releases/tags/v1", "--paginate", "--jq", ".name"},
	} {
		if err := readOnlyGH(args, dir); err != nil {
			t.Errorf("gh %v is refused: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"pr", "create"},
		{"auth", "token"},
		{"api", "-X", "POST", "repos/o/r/labels"},
		{"api", "--method", "DELETE", "repos/o/r/git/refs/heads/x"},
		{"api", "repos/o/r/labels", "-f", "name=x"},
		{"api", "repos/o/r/labels", "--input", "query.json"},
		{"api", "graphql", "--input", "mutation.json"},
		{"api", "graphql", "--input", "spaced.json"},
		{"api", "graphql", "-f", "query=mutation { x }"},
		{"api", "graphql", "--input", "-"},
	} {
		if err := readOnlyGH(args, dir); err == nil {
			t.Errorf("gh %v is accepted", args)
		}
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
	stop, err := serveGH(context.Background(), socket, "true", nil)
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
