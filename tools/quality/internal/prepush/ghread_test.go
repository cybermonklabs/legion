package prepush

import (
	"os"
	"path/filepath"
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
