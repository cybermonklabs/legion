package storetest

import (
	"fmt"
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
// empty, Complete says that MarkOwner has put its marks right in it, and Leave that it never comes back either.
type MarkRig struct {
	Store    roleservice.Marks
	Set      func(name rolelease.MarkName, mark rolelease.Mark)
	Drop     func(name rolelease.MarkName)
	Lose     func()
	Complete func()
	Leave    func()
}

// TestMarks runs the cases of the store of suspend marks on a rig of its own for each.
func TestMarks(t *testing.T, open func(t *testing.T) MarkRig) {
	ofOwner, ofStranger := rolelease.MarkName{Owner: MarkOwner, Session: "ses_1"}, rolelease.MarkName{Owner: "owner-2", Session: "ses_1"}
	at := time.Now().UTC().Truncate(time.Second)
	stands := rolelease.Mark{Stands: rolelease.Yes, ID: "0123456789abcdef0123456789abcdef", SetAt: at}
	ended := rolelease.Mark{Stands: rolelease.No, ID: stands.ID, EndedAt: at.Add(time.Minute)}
	const other = "fedcba9876543210fedcba9876543210"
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
		"an end has the time at which the store took it": func(t *testing.T, r MarkRig) {
			older, last := at.Add(-time.Hour), time.Time{}
			for _, endedAt := range []time.Time{ended.EndedAt, older} {
				r.Set(ofOwner, stands)
				r.Set(ofOwner, rolelease.Mark{Stands: rolelease.No, ID: stands.ID, EndedAt: endedAt})
				read, err := r.Store.Read(t.Context(), ofOwner)
				all, listErr := r.Store.All(t.Context())
				if err != nil || listErr != nil || read.StoredAt.IsZero() || read.StoredAt.Before(last) || !read.StoredAt.Equal(all.Marks[ofOwner].StoredAt) {
					t.Errorf("the end of %v is read as %+v (%v) and listed as %+v (%v), after one taken at %v", endedAt, read, err, all.Marks[ofOwner], listErr, last)
				}
				last = read.StoredAt
			}
			if !last.After(older) {
				t.Errorf("the store took an end of %v at %v", older, last)
			}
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
		"an end is that of its own mark alone": func(t *testing.T, r MarkRig) {
			r.Set(ofOwner, stands)
			r.ends(t, ofOwner, stands.ID, false)
			r.Set(ofOwner, ended)
			r.ends(t, ofOwner, stands.ID, true)
			r.ends(t, ofOwner, other, false)
			r.Drop(ofOwner)
			r.ends(t, ofOwner, stands.ID, false)
			r.Set(ofOwner, spoiled)
			r.ends(t, ofOwner, stands.ID, false)
		},
		"each mark is over that does not stand once its owner never comes back": func(t *testing.T, r MarkRig) {
			second := rolelease.MarkName{Owner: MarkOwner, Session: "ses_2"}
			r.Set(ofOwner, stands)
			r.gone(t, ofOwner, false)
			r.Leave()
			r.gone(t, ofOwner, true)
			r.ends(t, ofOwner, stands.ID, false)
			r.ends(t, ofOwner, other, false)
			r.ends(t, second, other, true)
			r.ends(t, ofStranger, other, false)
			r.Set(ofOwner, ended)
			r.ends(t, ofOwner, other, true)
			r.Set(second, spoiled)
			r.ends(t, second, other, false)
			r.Lose()
			r.ends(t, second, other, false)
			r.Set(ofOwner, stands)
			r.gone(t, ofOwner, false)
			r.Leave()
			r.gone(t, ofOwner, true)
			r.Complete()
			r.gone(t, ofOwner, false)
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

func (r MarkRig) ends(t *testing.T, name rolelease.MarkName, id string, want bool) {
	t.Helper()
	r.each(t, name, func(mark rolelease.Mark) bool { return mark.Ends(id) == want }, fmt.Sprintf("that ends %s: %v", id, want))
}

func (r MarkRig) gone(t *testing.T, name rolelease.MarkName, want bool) {
	t.Helper()
	r.each(t, name, func(mark rolelease.Mark) bool { return mark.OwnerGone == want }, fmt.Sprintf("whose owner is gone: %v", want))
}

// each asks both readings of a mark. The list has none that is missing.
func (r MarkRig) each(t *testing.T, name rolelease.MarkName, is func(rolelease.Mark) bool, want string) {
	t.Helper()
	mark, err := r.Store.Read(t.Context(), name)
	if err != nil || !is(mark) {
		t.Errorf("the mark of %+v is read as %+v (%v), want one %s", name, mark, err, want)
	}
	all, err := r.Store.All(t.Context())
	if mark, listed := all.Marks[name]; err != nil || listed && !is(mark) {
		t.Errorf("the mark of %+v is listed as %+v (%v), want one %s", name, mark, err, want)
	}
}

func (r MarkRig) want(t *testing.T, listed map[rolelease.MarkName]rolelease.Mark, incomplete []string, others map[rolelease.MarkName]rolelease.Mark) {
	t.Helper()
	all, err := r.Store.All(t.Context())
	for name, mark := range all.Marks {
		mark.By, mark.StoredAt = nil, time.Time{}
		all.Marks[name] = mark
	}
	if err != nil || all.Marks == nil || !maps.Equal(all.Marks, listed) || !slices.Equal(all.Incomplete, incomplete) {
		t.Errorf("the marks are %+v (%v), want %+v without %v", all, err, listed, incomplete)
	}
	for _, each := range []map[rolelease.MarkName]rolelease.Mark{listed, others} {
		for name, want := range each {
			got, err := r.Store.Read(t.Context(), name)
			if got.By, got.StoredAt = nil, (time.Time{}); err != nil || got != want {
				t.Errorf("the mark of %+v is read as %+v (%v), want %+v", name, got, err, want)
			}
		}
	}
}
