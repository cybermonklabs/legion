package natslayout_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// A server's tags name its step by the one tag under envoy-layout-: no such tag is no layout, one
// tag of a declared step is that step, and an unknown step or two step tags are refused naming the
// tags. Every tag without the prefix, the private-projects tag among them, is no step tag.
func TestTheStepComesFromTheServerTags(t *testing.T) {
	t.Parallel()
	t.Run("tags", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "envoy-layout-", natslayout.StepTagPrefix)
		require.Equal(t, "envoy-layout-session", natslayout.StepTag(natslayout.StepSession))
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
		{"session", []string{"envoy-layout-session"}, natslayout.StepSession},
		{"session-beside-private-projects", []string{natsgrant.PrivateProjectsServerTag, "envoy-layout-session"}, natslayout.StepSession},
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
		{"two-step-tags", []string{"envoy-layout-serving", "envoy-layout-session"}},
		{"one-step-twice", []string{"envoy-layout-session", "envoy-layout-session"}},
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
		"":        natslayout.StepNone,
		"session": natslayout.StepSession,
	} {
		got, err := natslayout.ParseStep(name)
		require.NoError(t, err, "ParseStep(%q)", name)
		require.Equal(t, want, got, "ParseStep(%q)", name)
	}
	for _, name := range []string{"serving", "containment", "Session", " session", "session ", "none"} {
		got, err := natslayout.ParseStep(name)
		require.ErrorContains(t, err, name, "ParseStep(%q) = %q", name, got)
		require.Equal(t, natslayout.StepNone, got)
	}
}
