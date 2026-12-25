//go:build natslive

package nativeclient_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/buildversion"
)

// go-v-connection-build, case 2: an ordinary test binary, with no commit stamped into buildversion
// and none that Go recorded, names no build (buildversion.ConnectionBuild answers ""), so the
// session's first connection, the one it dials again after the server kicked the first, and its
// new context's connection after ChangeScope each present the host's name alone in the server's
// /connz (heldConnectionNames). Catches: a library that writes a build of its own where the binary
// names none.
func TestGoVConnectionBuildAnUnstampedBinaryNamesEachConnectionByTheHostAlone(t *testing.T) {
	t.Parallel()
	if build := buildversion.ConnectionBuild(); build != "" {
		t.Fatalf("this test binary names the build %q, so it is no binary of case 2, which names none", build)
	}
	host := "nativeclient-" + t.Name()
	want := connectionNames{first: host, redial: host, moved: host}
	if got := heldConnectionNames(t, host); got != want {
		t.Fatalf("the server listed the session's connections as %+v, want each named %q alone", got, host)
	}
}
