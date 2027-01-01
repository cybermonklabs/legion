package quietlimit

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

func TestTheLimitForQuietCopiesGoesByTheServersBuild(t *testing.T) {
	t.Parallel()
	kept := natsversion.HubBuild{Version: "2.15.4-legion.7", GitCommit: "abc1234"}
	older := natsversion.HubBuild{Version: "2.15.4-legion.6", GitCommit: "def5678"}
	rule := natsversion.HubRule{
		Patched: []natsversion.HubBuild{kept, older},
		Marks: []natsversion.HubBuildMark{
			{Build: kept, Members: []string{"fix-numbered-old-block-get", Member}},
			{Build: older, Members: []string{"fix-numbered-old-block-get"}},
		},
	}
	for _, row := range []struct {
		name    string
		setting int
		build   natsversion.HubBuild
		limit   int
		held    bool
	}{
		{"a build with the member", 10_000, kept, 10_000, false},
		{"a listed build without the member", 10_000, older, 1, true},
		{"the version of a build with the member at another commit", 10_000, natsversion.HubBuild{Version: kept.Version, GitCommit: older.GitCommit}, 1, true},
		{"the version of a build with the member at no commit", 10_000, natsversion.HubBuild{Version: kept.Version}, 1, true},
		{"a release that no rule lists", 10_000, natsversion.HubBuild{Version: "2.16.0", GitCommit: "0123456"}, 1, true},
		{"a build that nobody could read", 10_000, natsversion.HubBuild{}, 1, true},
		{"a setting of one on a build with the member", 1, kept, 1, false},
		{"a setting of one on a build without it", 1, older, 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if limit, held := InForce(row.setting, rule, row.build); limit != row.limit || held != row.held {
				t.Errorf("%s: a setting of %d gives %d open quiet copies, held back %v, want %d, %v", row.name, row.setting, limit, held, row.limit, row.held)
			}
		})
	}
}
