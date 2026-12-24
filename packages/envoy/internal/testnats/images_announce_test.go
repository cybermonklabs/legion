//go:build natslive

package testnats

import (
	"os"
	"strings"
	"testing"
)

const hubImageLoaded = "LEGION_TEST_NATS_HUB_IMAGE"

func TestTheHubImageAnnouncesTheReplacedRelease(t *testing.T) {
	version, commit := replacedRelease(t)
	announcedVersion, announcedCommit := serverAnnounces(t, startImage(t, hubImage(t), "port: 4222\n", nil))
	if announcedVersion != version || announcedCommit != commit[:7] {
		t.Errorf("%s's server announces version %q and git_commit %q in its INFO; %s requires nats-server v%s and replaces it with the fork at %s",
			HubImage, announcedVersion, announcedCommit, envoyGoMod, version, commit)
	}
}

func hubImage(t *testing.T) string {
	t.Helper()
	loaded := os.Getenv(hubImageLoaded)
	if loaded == "" {
		return HubImage
	}
	_, digest, ok := strings.Cut(HubImage, "@sha256:")
	if !ok || len(digest) < 8 {
		t.Fatalf("HubImage is %s, which names no sha256 digest", HubImage)
	}
	if !strings.Contains(loaded, digest[:8]) {
		t.Fatalf("%s names %s, the image this target loads, and its tag lacks %s, the start of HubImage's digest: load the pull of that digest", hubImageLoaded, loaded, digest[:8])
	}
	return loaded
}
