package storetest

import (
	"slices"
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
			private, err := store.Private(t.Context())
			if want == rolelease.Unknown {
				if err == nil {
					t.Errorf("the list is %v while nobody can judge a project", private)
				}
				return
			}
			var wanted []string
			if want == rolelease.No {
				wanted = []string{"ACME"}
			}
			if err != nil || !slices.Equal(private, wanted) {
				t.Errorf("the list is %v (%v) after the project was said to be %v, want %v", private, err, said, wanted)
			}
		})
	}
	t.Run("a change is seen after a moment", func(t *testing.T) {
		store, set := open(t)
		for _, public := range []rolelease.Answer{rolelease.Yes, rolelease.No, rolelease.Yes, rolelease.Unknown} {
			set("ACME", public)
			testwait.Until(t, "the project to be read as it is now", func() (rolelease.Answer, bool) {
				got := store.Public(t.Context(), "ACME")
				return got, got == public
			})
		}
	})
}
