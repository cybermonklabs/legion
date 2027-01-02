package records_test

import (
	"encoding/json"
	"maps"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/records"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/slice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	rights = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	write  = "0123456789abcdef0123456789abcdef"
	before = "abcdef0123456789abcdef0123456789"
)

func scope(t *testing.T, member string, projects ...string) json.RawMessage {
	t.Helper()
	of := native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, BindingGeneration: 1, OnBehalfOf: "person:alex@example.com", Member: member}
	if len(projects) > 0 {
		of.Scope, of.Projects = native.RoleScopeNamed, projects
	}
	body, err := json.Marshal(of)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func at(n uint64) *uint64 { return &n }

func TestAStoredEntryIsReadAsRouteAndTheSliceNeedIt(t *testing.T) {
	list := listentry.List{ContextID: rights, Scope: scope(t, native.TokenMemberFull, "ALPHA"), ListID: "list-a", TakenOff: map[string][]string{}}
	for name, row := range map[string]struct {
		set    func(*listentry.List)
		want   route.ListEntry
		origin slice.ListOrigin
	}{
		"a list that repeats an older one": {
			func(l *listentry.List) {
				l.Topics, l.CameBy, l.FirstSeq, l.FirstWrite, l.RestsOn = []string{"notifications.team.build"}, at(7), at(30), before, at(30)
			},
			route.ListEntry{Kind: route.EntryList, Topics: []string{"notifications.team.build"}, Change: 7, FirstSeq: 30},
			slice.ListOrigin{FirstWrite: before, RestsOn: 30},
		},
		"the list of a moved session": {
			func(l *listentry.List) {
				l.Topics, l.CameBy, l.From = []string{}, at(8), &listentry.Position{LogID: "log-before", LogSeq: 12}
			},
			route.ListEntry{Kind: route.EntryList, Topics: []string{}, Change: 8},
			slice.ListOrigin{From: look.Known{LogID: "log-before", Seq: 12}},
		},
		"its own end": {
			func(l *listentry.List) { l.Topics, l.CameBy, l.Ended = []string{}, at(7), "session" },
			route.ListEntry{Kind: route.EntryOwnEnd, Topics: []string{}, Change: 7}, slice.ListOrigin{},
		},
		"the end by a move": {
			func(l *listentry.List) { l.Topics, l.CameBy, l.LeftBy, l.Ended = []string{}, at(7), at(9), "move" },
			route.ListEntry{Kind: route.EntryMoveBackEnd, Topics: []string{}, Change: 7}, slice.ListOrigin{},
		},
		"a handover": {
			func(l *listentry.List) { l.Handover = &listentry.HandoverTo{To: "ses_b", Since: 1, OfList: 8} },
			route.ListEntry{Kind: route.EntryHandover, Successor: "ses_b"}, slice.ListOrigin{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			entry := listentry.Entry{Write: write, Count: 17, WriteBefore: before, Before: 20, List: list}
			entry.List.TakenOff = maps.Clone(list.TakenOff)
			row.set(&entry.List)
			header, body, err := listentry.Encode(entry)
			if err != nil {
				t.Fatal(err)
			}
			got, err := records.Decoder{}.DecodeList(native.SessionListPrefix+"ses_a", header, body)
			if err != nil {
				t.Fatal(err)
			}
			if got.Rights.Context() != rights || !reflect.DeepEqual(got.Rights.Projects(), []string{"ALPHA"}) {
				t.Errorf("the rights are those of %q with %v", got.Rights.Context(), got.Rights.Projects())
			}
			got.Rights = nil
			row.want.Session, row.want.WriteID, row.want.WriteBefore, row.origin.Before = "ses_a", write, before, 20
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("the entry is %+v, want %+v", got, row.want)
			}
			origin, err := records.Decoder{}.ListOrigin("", header, body)
			if err != nil || origin != row.origin {
				t.Errorf("its origin is %+v %v, want %+v", origin, err, row.origin)
			}
		})
	}
}

func TestTheRightsOfAnEntryOpenWhatItsScopeNames(t *testing.T) {
	for _, member := range []string{native.TokenMemberFull, native.TokenMemberLimited} {
		header, body, err := listentry.Encode(listentry.Entry{Write: write, Count: 1, List: listentry.List{
			ContextID: rights, Scope: scope(t, member, "ALPHA"), Topics: []string{}, ListID: "list-a", TakenOff: map[string][]string{}, CameBy: at(1),
		}})
		if err != nil {
			t.Fatal(err)
		}
		entry, err := records.Decoder{}.DecodeList(native.SessionListPrefix+"ses_a", header, body)
		if err != nil {
			t.Fatal(err)
		}
		of := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"ALPHA"}, BindingGeneration: 1, OnBehalfOf: "person:alex@example.com", Member: member}
		want := visible.ReaderOf("ses_a", of)
		if got := records.ReaderOf("ses_a", entry.Rights); !reflect.DeepEqual(got, want) {
			t.Errorf("a %s member reads as %+v, want %+v", member, got, want)
		}
	}
}
