package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestAVectorIsOfAReplacedHistory(t *testing.T) {
	t.Parallel()
	const old, server, page crdt.ClientID = 1, 2, 3
	retired := map[crdt.ClientID]struct{}{old: {}}
	for _, test := range []struct {
		name       string
		page, room crdt.StateVector
		want       bool
	}{
		{"both hold nothing", nil, nil, false},
		{"the page holds nothing", nil, crdt.StateVector{server: 4}, false},
		{"the room holds nothing", crdt.StateVector{old: 4}, nil, false},
		{"both name one client", crdt.StateVector{server: 2}, crdt.StateVector{server: 4}, false},
		{"the page also holds an edit it has not sent", crdt.StateVector{server: 4, page: 1}, crdt.StateVector{server: 4}, false},
		{"they share no client, and none is recorded", crdt.StateVector{page: 4}, crdt.StateVector{server: 4}, true},
		{"the page holds both histories", crdt.StateVector{server: 4, old: 4}, crdt.StateVector{server: 4}, true},
		{"the room holds the recorded client too", crdt.StateVector{server: 4, old: 4}, crdt.StateVector{server: 4, old: 4}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := ofReplacedHistory(test.page, test.room, retired); got != test.want {
				t.Fatalf("a page at %v and a room at %v: of a replaced history = %t, want %t", test.page, test.room, got, test.want)
			}
		})
	}
}
