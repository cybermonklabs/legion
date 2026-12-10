package importtest

//ci:builds packages/envoy ./internal/intake/... ./cmd/intake-receiver ./cmd/intake-processor TestTheProcessorsPackagesImportNoInternalCipherOrDispatchPackage goList reads each intake package's imports with go list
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

// No package of the two programs, and none of the inventory command's, imports a package under
// internal/cipher/ or internal/dispatch/ (R1 and R13 of dispatch://INFRA-8421): cipherclient is
// their route to Cipher, and Dispatch is reached by its API. It reads the direct imports of each
// package under internal/intake/ and under cmd/intake-, so a package added later is held to it with
// no edit here.
func TestTheProcessorsPackagesImportNoInternalCipherOrDispatchPackage(t *testing.T) {
	t.Parallel()
	lines := goList(t, "-f", `{{.ImportPath}}{{range .Imports}},{{.}}{{end}}`, "./internal/intake/...", "./cmd/intake-...")
	listed := 0
	for _, line := range lines {
		fields := strings.Split(line, ",")
		listed++
		for _, imported := range fields[1:] {
			if internalUnder(imported, "cipher") || internalUnder(imported, "dispatch") {
				t.Errorf("%s imports %s, a package of Cipher's or Dispatch's internals", fields[0], imported)
			}
		}
	}
	for _, program := range []string{"cmd/intake-receiver", "cmd/intake-processor"} {
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, envoyModule+"/"+program+",") || line == envoyModule+"/"+program
		}) {
			t.Errorf("go list named no %s, so the rule did not read it", program)
		}
	}
	if listed == 0 {
		t.Fatal("go list named no intake package")
	}
}

// oauthwireExemption is the one package under internal/cipher/ the receiver links, by its full
// path: the bus's connection proof goes through internal/cipherclient (internal/bus, natscred),
// which reads oauthwire, a wire-contract package that imports nothing of the broker
// (dispatch://INFRA-8421/comment/43b7a3a5-09c3-41ab-b6fb-f5ba41d42161). The test fails once the
// receiver links it no more, so the exemption cannot outlive its reason.
const oauthwireExemption = envoyModule + "/internal/cipher/oauthwire"

// The receiver's binary links no CI evidence store, no GitHub client and no package of Dispatch
// or Cipher (R1 of dispatch://INFRA-8421): go list -deps ./cmd/intake-receiver names no
// internal/cistore, cievidence, internal/dispatch/..., internal/cipher/... but oauthwireExemption,
// github.com/google/go-github/... or internal/intake/github, and names oauthwireExemption.
func TestTheReceiverImportsNoCIStoreOrGitHubClient(t *testing.T) {
	t.Parallel()
	deps := goList(t, "-deps", "./cmd/intake-receiver")
	if !slices.Contains(deps, envoyModule+"/cmd/intake-receiver") {
		t.Fatalf("go list -deps ./cmd/intake-receiver did not name the receiver:\n%s", strings.Join(deps, "\n"))
	}
	refused := func(dep string) bool {
		switch {
		case dep == oauthwireExemption:
			return false
		case dep == envoyModule+"/internal/cistore", strings.HasPrefix(dep, envoyModule+"/internal/cistore/"),
			dep == envoyModule+"/cievidence", strings.HasPrefix(dep, envoyModule+"/cievidence/"),
			internalUnder(dep, "dispatch"), internalUnder(dep, "cipher"),
			strings.HasPrefix(dep, "github.com/google/go-github/"),
			dep == envoyModule+"/internal/intake/github":
			return true
		}
		return false
	}
	for _, dep := range deps {
		if refused(dep) {
			t.Errorf("the receiver links %s", dep)
		}
	}
	if !slices.Contains(deps, oauthwireExemption) {
		t.Errorf("the receiver no longer links %s: remove its exemption (oauthwireExemption)", oauthwireExemption)
	}
}

// The session listener links no package of webhook intake (R1 of dispatch://INFRA-8421), so a
// restart or a rollout of one has no effect on the other's code: go list -deps ./cmd/listener names
// no package under internal/intake/.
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
