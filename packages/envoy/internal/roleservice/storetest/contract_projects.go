package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

// TestProjects runs the cases of the projects. open gives a store in which every project is public, with a
// function that says otherwise. A project that is Unknown is one that Dispatch says nothing about.
func TestProjects(t *testing.T, open func(t *testing.T) (store roleservice.Projects, set func(project string, public rolelease.Answer))) {
	for name, said := range map[string][]rolelease.Answer{
		"a project that nobody made private": nil,
		"a private project":                  {rolelease.No},
		"a project that turned public":       {rolelease.No, rolelease.Yes},
		"a project that nobody can judge":    {rolelease.Unknown},
	} {
		t.Run(name, func(t *testing.T) {
			store, set := open(t)
			want := rolelease.Yes
			for _, public := range said {
				set("ACME", public)
				want = public
			}
			if got := store.Public(t.Context(), "ACME"); got != want {
				t.Errorf("the project is read as %d, want %d", got, want)
			}
			if got := store.AllPublic(t.Context()); got != want {
				t.Errorf("every project together is read as %d, want %d", got, want)
			}
		})
	}
	t.Run("another project is private", func(t *testing.T) {
		store, set := open(t)
		set("SECRET", rolelease.No)
		if own, every := store.Public(t.Context(), "ACME"), store.AllPublic(t.Context()); own != rolelease.Yes || every != rolelease.No {
			t.Errorf("the project is read as %d and every project together as %d, want %d and %d", own, every, rolelease.Yes, rolelease.No)
		}
	})
	t.Run("a change is seen after a moment", func(t *testing.T) {
		store, set := open(t)
		for _, public := range []rolelease.Answer{rolelease.Yes, rolelease.No, rolelease.Yes, rolelease.Unknown} {
			set("ACME", public)
			testwait.Until(t, "the project, and every project together, to be read as it is now", func() ([]rolelease.Answer, bool) {
				got := []rolelease.Answer{store.Public(t.Context(), "ACME"), store.AllPublic(t.Context())}
				return got, got[0] == public && got[1] == public
			})
		}
	})
}
