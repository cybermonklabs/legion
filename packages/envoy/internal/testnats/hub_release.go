//go:build natslive

package testnats

import "testing"

// requireReplacedRelease compares the commit as well as the version, because the stock release and
// the fork's announce the same version.
func requireReplacedRelease(t testing.TB, server, rawURL string) {
	t.Helper()
	linked, err := linkedReleaseOf(envoyGoMod, repositoryFile(t, envoyGoMod), repositoryFile(t, stampValueFile))
	if err != nil {
		t.Fatal(err)
	}
	version, commit := serverAnnounces(t, rawURL)
	if version != linked.version || commit != linked.commit[:7] {
		t.Fatalf("%s announces version %q and git_commit %q in its INFO; %s links nats-server v%s at %s",
			server, version, commit, envoyGoMod, linked.version, linked.commit)
	}
}
