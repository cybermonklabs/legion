package natslayout_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// A server's tags name its step by the one tag under envoy-layout-: no such tag is no layout, one
// tag of a declared step is that step, and an unknown step or two step tags are refused naming the
// tags. Every tag without the prefix, the private-projects tag among them, is no step tag.
func TestTheStepComesFromTheServerTags(t *testing.T) {
	t.Parallel()
	t.Run("tags", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "envoy-layout-", natslayout.StepTagPrefix)
		require.Equal(t, "envoy-layout-first-hold", natslayout.StepTag(natslayout.StepFirstHold))
		require.Equal(t, "envoy-layout-containment", natslayout.StepTag(natslayout.StepContainment))
		require.Empty(t, natslayout.StepTag(natslayout.StepNone), "no layout carries no tag")
	})
	for _, row := range []struct {
		name string
		tags []string
		want natslayout.Step
	}{
		{"no-tags", nil, natslayout.StepNone},
		{"only-private-projects", []string{natsgrant.PrivateProjectsServerTag}, natslayout.StepNone},
		{"other-tags", []string{"zone-a", "envoy-layout"}, natslayout.StepNone},
		{"first-hold", []string{"envoy-layout-first-hold"}, natslayout.StepFirstHold},
		{"containment-beside-private-projects", []string{natsgrant.PrivateProjectsServerTag, "envoy-layout-containment"}, natslayout.StepContainment},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := natslayout.StepFromTags(row.tags)
			require.NoError(t, err, "StepFromTags(%q)", row.tags)
			require.Equal(t, row.want, got, "StepFromTags(%q)", row.tags)
		})
	}
	for _, row := range []struct {
		name string
		tags []string
	}{
		{"unknown-step", []string{"envoy-layout-serving"}},
		{"empty-step", []string{"envoy-layout-"}},
		{"two-step-tags", []string{"envoy-layout-first-hold", "envoy-layout-containment"}},
		{"one-step-twice", []string{"envoy-layout-first-hold", "envoy-layout-first-hold"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := natslayout.StepFromTags(row.tags)
			require.Error(t, err, "StepFromTags(%q) = %q", row.tags, got)
			for _, tag := range row.tags {
				require.ErrorContains(t, err, tag)
			}
			require.Equal(t, natslayout.StepNone, got)
		})
	}
}

// ParseStep takes each declared step's name and "" for no layout, and refuses any other name,
// naming it.
func TestParseStepRefusesAnUnknownStep(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]natslayout.Step{
		"":            natslayout.StepNone,
		"first-hold":  natslayout.StepFirstHold,
		"containment": natslayout.StepContainment,
	} {
		got, err := natslayout.ParseStep(name)
		require.NoError(t, err, "ParseStep(%q)", name)
		require.Equal(t, want, got, "ParseStep(%q)", name)
	}
	for _, name := range []string{"serving", "First-Hold", " first-hold", "first-hold ", "none"} {
		got, err := natslayout.ParseStep(name)
		require.ErrorContains(t, err, name, "ParseStep(%q) = %q", name, got)
		require.Equal(t, natslayout.StepNone, got)
	}
}
