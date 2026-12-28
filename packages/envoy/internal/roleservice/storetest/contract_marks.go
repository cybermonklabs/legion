package storetest

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// MarkOwner sets marks on the stack of each MarkRig.
const MarkOwner = "owner-1"

// MarkRig is an empty store of suspend marks in which MarkOwner is complete. Set writes a mark that stands or one
// that ended, and bytes that are no mark for a spoiled one. Drop takes a mark away. Lose makes the store again,
// empty, and Complete says that MarkOwner has put its marks right in it.
type MarkRig struct {
	Store    roleservice.Marks
	Set      func(name rolelease.MarkName, mark rolelease.Mark)
	Drop     func(name rolelease.MarkName)
	Lose     func()
	Complete func()
}

// TestMarks runs the cases of the store of suspend marks on a rig of its own for each.
func TestMarks(t *testing.T, open func(t *testing.T) MarkRig) {
	ofOwner, ofStranger := rolelease.MarkName{Owner: MarkOwner, Session: "ses_1"}, rolelease.MarkName{Owner: "owner-2", Session: "ses_1"}
	at := time.Now().UTC().Truncate(time.Second)
	stands := rolelease.Mark{Stands: rolelease.Yes, ID: "0123456789abcdef0123456789abcdef", SetAt: at}
	ended := rolelease.Mark{Stands: rolelease.No, ID: stands.ID, EndedAt: at.Add(time.Minute)}
	none, unknown, spoiled := rolelease.Mark{Stands: rolelease.No}, rolelease.Mark{}, rolelease.Mark{Spoiled: true}
	type marks = map[rolelease.MarkName]rolelease.Mark
	for name, run := range map[string]func(t *testing.T, r MarkRig){
		"nobody is suspended": func(t *testing.T, r MarkRig) {
			r.want(t, marks{}, nil, marks{ofOwner: none, ofStranger: none})
		},
		"a mark counts under its own owner": func(t *testing.T, r MarkRig) {
			r.Set(ofOwner, stands)
			r.Set(rolelease.MarkName{Owner: MarkOwner, Session: "ses_2"}, ended)
			r.want(t, marks{ofOwner: stands, {Owner: MarkOwner, Session: "ses_2"}: ended}, nil, marks{ofStranger: none})
		},
		"a mark ends": func(t *testing.T, r MarkRig) {
			r.Set(ofOwner, stands)
			r.Set(ofOwner, ended)
			r.want(t, marks{ofOwner: ended}, nil, nil)
		},
		"a mark goes": func(t *testing.T, r MarkRig) {
			r.Set(ofOwner, stands)
			r.Drop(ofOwner)
			r.want(t, marks{}, nil, marks{ofOwner: none})
		},
		"a mark that is spoiled": func(t *testing.T, r MarkRig) {
			r.Set(ofOwner, spoiled)
			r.want(t, marks{ofOwner: spoiled}, nil, nil)
		},
		"after a loss a missing mark is unknown until its owner is complete": func(t *testing.T, r MarkRig) {
			r.Set(ofOwner, stands)
			r.Lose()
			r.want(t, marks{}, []string{MarkOwner}, marks{ofOwner: unknown, ofStranger: none})
			r.Set(ofOwner, stands)
			r.want(t, marks{ofOwner: stands}, []string{MarkOwner}, marks{{Owner: MarkOwner, Session: "ses_2"}: unknown})
			r.Complete()
			r.want(t, marks{ofOwner: stands}, nil, marks{{Owner: MarkOwner, Session: "ses_2"}: none})
		},
	} {
		t.Run(name, func(t *testing.T) { run(t, open(t)) })
	}
}

func (r MarkRig) want(t *testing.T, listed map[rolelease.MarkName]rolelease.Mark, incomplete []string, others map[rolelease.MarkName]rolelease.Mark) {
	t.Helper()
	all, err := r.Store.All(t.Context())
	if err != nil || all.Marks == nil || !maps.Equal(all.Marks, listed) || !slices.Equal(all.Incomplete, incomplete) {
		t.Errorf("the marks are %+v (%v), want %+v without %v", all, err, listed, incomplete)
	}
	for _, each := range []map[rolelease.MarkName]rolelease.Mark{listed, others} {
		for name, want := range each {
			if got, err := r.Store.Read(t.Context(), name); err != nil || got != want {
				t.Errorf("the mark of %+v is read as %+v (%v), want %+v", name, got, err, want)
			}
		}
	}
}
