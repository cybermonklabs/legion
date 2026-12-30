package storetest

import (
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// TestMarks runs the cases of the suspend marks. open gives a store in which no mark is missing, with a
// function that sets the mark of a session. A mark that is Unknown can be missing.
func TestMarks(t *testing.T, open func(t *testing.T) (store roleservice.Marks, set func(session string, mark rolelease.Mark))) {
	const session, other, lane = "ses_1", "ses_2", native.OwnerWakePrefix + "owner-1"
	standing := rolelease.Mark{
		Stands: rolelease.Yes, Number: 7, Actor: "actor-1", Binding: 3, Lane: lane,
		Sees: native.Visibility{Known: true, Projects: []string{"ACME", "INFRA"}},
	}
	blind := rolelease.Mark{Stands: rolelease.Yes, Number: 1, Actor: "actor-2", Lane: lane}
	ended := rolelease.Mark{Stands: rolelease.No, EndedAt: time.UnixMilli(1_798_387_200_123).UTC()}
	none := rolelease.Mark{Stands: rolelease.No}
	for name, c := range map[string]struct {
		set  []rolelease.Mark
		want rolelease.Mark
	}{
		"a session that was never marked":           {want: none},
		"a mark stands":                             {set: []rolelease.Mark{standing}, want: standing},
		"nobody knows which projects a mark sees":   {set: []rolelease.Mark{blind}, want: blind},
		"a mark has ended":                          {set: []rolelease.Mark{standing, ended}, want: ended},
		"a session is marked again":                 {set: []rolelease.Mark{standing, ended, blind}, want: blind},
		"nobody knows whether the session has one":  {set: []rolelease.Mark{{}}},
		"nobody knows any longer whether it stands": {set: []rolelease.Mark{standing, ended, {}}},
	} {
		t.Run(name, func(t *testing.T) {
			store, set := open(t)
			set(other, blind)
			for _, mark := range c.set {
				set(session, mark)
			}
			unknown := c.want.Stands == rolelease.Unknown
			got, err := store.Read(t.Context(), session)
			if (err != nil && !unknown) || !reflect.DeepEqual(got, c.want) {
				t.Errorf("the mark is read as %+v (%v), want %+v", got, err, c.want)
			}
			all, err := store.Standing(t.Context())
			if unknown {
				if err == nil {
					t.Errorf("%v stand, and one can be missing", slices.Sorted(maps.Keys(all)))
				}
				return
			}
			want := map[string]rolelease.Mark{other: blind}
			if c.want.Stands == rolelease.Yes {
				want[session] = c.want
			}
			if err != nil || !reflect.DeepEqual(all, want) {
				t.Errorf("the standing marks are %+v (%v), want %+v", all, err, want)
			}
		})
	}
}
