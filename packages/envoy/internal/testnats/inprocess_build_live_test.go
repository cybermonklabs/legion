//go:build natslive

package testnats

import "testing"

func TestEveryInProcessServerAnnouncesHubImagesBuild(t *testing.T) {
	upstream, wantVersion := hubServerVersion(t)
	cluster := StartClusterConfig(t, 3, "")
	for i, uri := range cluster.URLs() {
		gotVersion, _ := ReadServerInfo(t, uri)
		if gotVersion != wantVersion {
			t.Fatalf("member %d announced version %q, want HubImage's %q (%s)", i, gotVersion, wantVersion, upstream)
		}
	}
}
