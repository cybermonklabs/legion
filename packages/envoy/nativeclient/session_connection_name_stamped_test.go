//go:build natslive_stamped

package nativeclient_test

import (
	"os"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/buildversion"
)

// stampedCommit is the variable that holds the commit this test binary's link stamped into
// buildversion (-X github.com/sjawhar/envoy/internal/buildversion.commit=<commit>): the test reads
// the commit there, apart from the library, to know the name each connection must present.
const stampedCommit = "NATIVECLIENT_TEST_STAMPED_COMMIT"

// go-v-connection-build, case 1: a test binary with a whole commit stamped into buildversion, as
// the image build stamps it, names the build legion@<commit> (buildversion.ConnectionBuild), and
// the session's first connection, the one it dials again after the server kicked the first, and
// its new context's connection after ChangeScope each present the host's name, a space and that
// build in the server's /connz (heldConnectionNames), as clientConnectionName
// (packages/envoy-client/src/nats-connection.ts) writes the name for the same inputs. Catches: a
// library that names the build on its first connection alone, writes another separator or order,
// or reads the build from a copy of its own, which the stamp does not reach.
func TestGoVConnectionBuildAStampedBinaryNamesItsCommitOnEachConnection(t *testing.T) {
	t.Parallel()
	commit := os.Getenv(stampedCommit)
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(commit) {
		t.Fatalf("%s holds %q, not the whole commit the binary was stamped with", stampedCommit, commit)
	}
	build := "legion@" + commit
	if got := buildversion.ConnectionBuild(); got != build {
		t.Fatalf("buildversion.ConnectionBuild answers %q, want %q: this test binary is not stamped with %s", got, build, commit)
	}
	host := "nativeclient-" + t.Name()
	name := host + " " + build
	want := connectionNames{first: name, redial: name, moved: name}
	if got := heldConnectionNames(t, host); got != want {
		t.Fatalf("the server listed the session's connections as %+v, want each named %q", got, name)
	}
}
