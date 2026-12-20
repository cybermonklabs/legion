package importtest

//ci:builds packages/envoy ./cmd/intake-receiver TestTheReceiverImportsNoCIStoreOrGitHubClient goList reads the receiver's dependencies with go list -deps
//ci:builds packages/envoy ./cmd/listener TestTheListenerImportsNoIntakePackage goList reads the listener's dependencies with go list -deps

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

// envoyModule is this module's import path.
const envoyModule = "github.com/sjawhar/envoy"

// envoyRoot is the module's directory, packages/envoy, from this one.
var envoyRoot = filepath.Join("..", "..", "..")

// goList runs go list with args in the module's directory, as cmd/cipher's and cmd/listener's
// tests run it, with -mod=readonly added to the caller's GOFLAGS so the list reads go.mod and
// go.sum as they are, and answers each line it prints. A list that prints nothing fails the test:
// it enumerated nothing.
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

// internalUnder reports whether importPath is a package of the module's internal tree dir, or
// one below it.
func internalUnder(importPath, dir string) bool {
	return strings.HasPrefix(importPath, envoyModule+"/internal/"+dir+"/")
}

// contractExemptions are pure broker contracts, no broker implementation: oauthwire, used by the
// bus's connection proof, and the credential-request record with the DPoP proof and GitHub name
// shapes it reads, which the bus links through natscred's account session (cipherclient).
var contractExemptions = []string{
	envoyModule + "/internal/cipher/githubname",
	envoyModule + "/internal/cipher/oauthwire",
	envoyModule + "/internal/cipher/proof",
	envoyModule + "/internal/cipher/record",
}

// The receiver links no CI store, GitHub client, Dispatch or broker implementation.
// The pure cievidence contracts and the broker contracts (contractExemptions) are allowed but need
// not be imported.
func TestTheReceiverImportsNoCIStoreOrGitHubClient(t *testing.T) {
	t.Parallel()
	deps := goList(t, "-deps", "./cmd/intake-receiver")
	if !slices.Contains(deps, envoyModule+"/cmd/intake-receiver") {
		t.Fatalf("go list -deps ./cmd/intake-receiver did not name the receiver:\n%s", strings.Join(deps, "\n"))
	}
	refused := func(dep string) bool {
		switch {
		case slices.Contains(contractExemptions, dep):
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
