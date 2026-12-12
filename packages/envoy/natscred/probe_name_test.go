package natscred_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
)

// A renewal probe names the word probe after its connection's client name and before the build
// internal/bus names after it, so every word after the build stays where it was: the build is the
// last word once bus.SelectionTTLWord and a trailing privacy-required are taken off
// (bus.CutConnectionBuild reads the probe's client name, probe included), SelectionTTLWord is still
// named, and privacy-required is still last. A name with no build, a test binary's, takes probe at
// its end, as before. Run with the probe name the keeper used before, the name and probe again,
// each stamped row fails: privacy-required is no longer last and the build no longer reads.
func TestARenewalProbeNamesItsConnectionsBuildAndMarksInTheirOrder(t *testing.T) {
	t.Parallel()
	const build = "legion@0123456789abcdef0123456789abcdef01234567"
	for _, row := range []struct{ name, want, client string }{
		{
			name:   "envoy-listener-m1 " + build + " " + bus.SelectionTTLWord + bus.PrivacyRequiredSuffix,
			want:   "envoy-listener-m1 probe " + build + " " + bus.SelectionTTLWord + bus.PrivacyRequiredSuffix,
			client: "envoy-listener-m1 probe" + bus.PrivacyRequiredSuffix,
		},
		{
			name:   "envoy-listener-m1 " + build + " " + bus.SelectionTTLWord,
			want:   "envoy-listener-m1 probe " + build + " " + bus.SelectionTTLWord,
			client: "envoy-listener-m1 probe",
		},
		{
			name:   "legion-daemon ACME " + build,
			want:   "legion-daemon ACME probe " + build,
			client: "legion-daemon ACME probe",
		},
	} {
		got := natscred.ProbeName(row.name)
		if got != row.want {
			t.Errorf("the probe of %q is named %q, want %q", row.name, got, row.want)
			continue
		}
		if client, cut := bus.CutConnectionBuild(got); !cut || client != row.client {
			t.Errorf("bus.CutConnectionBuild(%q) = %q, %v; want %q, true: the probe's build is not read where every connection's is", got, client, cut, row.client)
		}
	}
	for name, want := range map[string]string{"daemon": "daemon probe", "": "probe"} {
		if got := natscred.ProbeName(name); got != want {
			t.Errorf("the probe of %q, which names no build, is named %q, want %q", name, got, want)
		}
	}
}
