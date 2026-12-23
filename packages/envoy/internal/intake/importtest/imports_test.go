package importtest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const envoyModule = "github.com/sjawhar/envoy"

var envoyRoot = filepath.Join("..", "..", "..")

func goList(t *testing.T, args ...string) []string {
	t.Helper()
	command := exec.Command("go", append([]string{"list"}, args...)...)
	command.Dir = testcheckout.In(t, envoyRoot)
	command.Env = append(os.Environ(), "GOFLAGS="+strings.TrimSpace(os.Getenv("GOFLAGS")+" -mod=readonly"))
	out, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list %s: %v: %s", strings.Join(args, " "), err, exit.Stderr)
		}
		t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
	}
	lines := strings.Fields(strings.TrimSpace(string(out)))
	if len(lines) == 0 {
		t.Fatalf("go list %s printed nothing, so the test read nothing", strings.Join(args, " "))
	}
	return lines
}

func internalUnder(importPath, dir string) bool {
	return strings.HasPrefix(importPath, envoyModule+"/internal/"+dir+"/")
}

var cipherContracts = []string{
	envoyModule + "/internal/cipher/oauthwire",
	envoyModule + "/internal/cipher/proof",
	envoyModule + "/internal/cipher/record",
	envoyModule + "/internal/cipher/githubname",
}

// The receiver links no CI store, GitHub client, Dispatch or broker implementation.
// The pure cievidence contract and the broker contracts above are allowed but need not be imported.
func TestTheReceiverImportsNoCIStoreOrGitHubClient(t *testing.T) {
	t.Parallel()
	deps := goList(t, "-deps", "./cmd/intake-receiver")
	if !slices.Contains(deps, envoyModule+"/cmd/intake-receiver") {
		t.Fatalf("go list -deps ./cmd/intake-receiver did not name the receiver:\n%s", strings.Join(deps, "\n"))
	}
	refused := func(dep string) bool {
		switch {
		case slices.Contains(cipherContracts, dep):
			return false
		case dep == envoyModule+"/internal/cistore", strings.HasPrefix(dep, envoyModule+"/internal/cistore/"),
			dep == envoyModule+"/cievidence/kvask", strings.HasPrefix(dep, envoyModule+"/cievidence/kvask/"),
			internalUnder(dep, "dispatch"), internalUnder(dep, "cipher"),
			strings.HasPrefix(dep, "github.com/google/go-github/"):
			return true
		}
		return false
	}
	for _, dep := range deps {
		if refused(dep) {
			t.Errorf("the receiver links %s", dep)
		}
	}
}

// The session listener links no package of webhook intake.
func TestTheListenerImportsNoIntakePackage(t *testing.T) {
	t.Parallel()
	deps := goList(t, "-deps", "./cmd/listener")
	if !slices.Contains(deps, envoyModule+"/cmd/listener") {
		t.Fatalf("go list -deps ./cmd/listener did not name the listener:\n%s", strings.Join(deps, "\n"))
	}
	for _, dep := range deps {
		if internalUnder(dep, "intake") {
			t.Errorf("the listener links %s", dep)
		}
	}
}
