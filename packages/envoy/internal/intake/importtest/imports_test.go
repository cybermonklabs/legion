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

// cipherContracts are the broker's pure contract packages that natscred links through its Cipher
// client (internal/cipherclient), not the receiver's own packages: the wire contract of the
// broker's OAuth endpoints (oauthwire), the proof a client signs (proof), the compact JWS reader
// that proof, record and the client share (jws), the credential-request record and its signature
// (record) and the shapes of GitHub's names that record checks (githubname). None holds a secret,
// a store or a server.
var cipherContracts = []string{
	envoyModule + "/internal/cipher/oauthwire",
	envoyModule + "/internal/cipher/proof",
	envoyModule + "/internal/cipher/jws",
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
