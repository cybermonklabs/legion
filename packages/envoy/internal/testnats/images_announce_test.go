//go:build natslive

package testnats

import "testing"

func TestTheHubImageAnnouncesTheReplacedRelease(t *testing.T) {
	version, commit := replacedRelease(t)
	announcedVersion, announcedCommit := serverAnnounces(t, StartHubImage(t, "port: 4222\n"))
	if announcedVersion != version || announcedCommit != commit[:7] {
		t.Errorf("%s's server announces version %q and git_commit %q in its INFO; %s links nats-server v%s at %s",
			HubImage, announcedVersion, announcedCommit, envoyGoMod, version, commit)
	}
}
