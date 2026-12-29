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
		{"containment", []string{"envoy-layout-containment"}, natslayout.StepContainment},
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
		{"two-step-tags", []string{"envoy-layout-serving", "envoy-layout-containment"}},
		{"one-step-twice", []string{"envoy-layout-containment", "envoy-layout-containment"}},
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
		"containment": natslayout.StepContainment,
	} {
		got, err := natslayout.ParseStep(name)
		require.NoError(t, err, "ParseStep(%q)", name)
		require.Equal(t, want, got, "ParseStep(%q)", name)
	}
	for _, name := range []string{"serving", "Containment", " containment", "containment ", "none"} {
		got, err := natslayout.ParseStep(name)
		require.ErrorContains(t, err, name, "ParseStep(%q) = %q", name, got)
		require.Equal(t, natslayout.StepNone, got)
	}
}

// The tag closed alone closes a hub, beside a step's tag or without one, and it leaves the step as it
// is. No tag that only holds the word closes one, and the step tag of no declared step stays refused
// beside it.
func TestTheClosedTagIsNoStep(t *testing.T) {
	t.Parallel()
	require.Equal(t, "closed", natslayout.ClosedHubTag)
	for _, row := range []struct {
		name   string
		tags   []string
		step   natslayout.Step
		closed bool
	}{
		{"no-tags", nil, natslayout.StepNone, false},
		{"step-alone", []string{"envoy-layout-containment"}, natslayout.StepContainment, false},
		{"closed-alone", []string{"closed"}, natslayout.StepNone, true},
		{"closed-after-the-step", []string{"envoy-layout-containment", "closed"}, natslayout.StepContainment, true},
		{"closed-before-the-step", []string{"closed", natsgrant.PrivateProjectsServerTag, "envoy-layout-containment"}, natslayout.StepContainment, true},
		{"words-that-hold-it", []string{"closed-hub", "envoy-closed", "envoy-layout-containment"}, natslayout.StepContainment, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.closed, natslayout.ClosedFromTags(row.tags), "ClosedFromTags(%q)", row.tags)
			step, err := natslayout.StepFromTags(row.tags)
			require.NoError(t, err, "StepFromTags(%q)", row.tags)
			require.Equal(t, row.step, step, "StepFromTags(%q)", row.tags)
		})
	}
	_, err := natslayout.StepFromTags([]string{"closed", "envoy-layout-closed"})
	require.ErrorContains(t, err, "envoy-layout-closed")
}
