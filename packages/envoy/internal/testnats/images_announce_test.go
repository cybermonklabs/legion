//go:build natslive

package testnats

import "testing"

func TestTheHubImageAnnouncesTheReplacedRelease(t *testing.T) {
	requireReplacedRelease(t, HubImage, StartHubImage(t, "port: 4222\n"))
}
