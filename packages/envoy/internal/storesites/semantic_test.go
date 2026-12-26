package storesites

import (
	"slices"
	"testing"
)

func TestMatchingFoldedObjectLinkPreservesDifferentBucketKeys(t *testing.T) {
	const call = "(github.com/nats-io/nats.go.ObjectStore).GetBytes"
	receiver := SiteKey{Package: "example", Function: "read", Call: call, Store: "OBJ_A", Ordinal: 0}
	otherBucket := SiteKey{Package: "example", Function: "read", Call: call, Store: "OBJ_B", Ordinal: 0}
	sameBucket := SiteKey{Package: "example", Function: "read", Call: call, Store: "OBJ_A", Ordinal: 1}
	laterReceiver := SiteKey{Package: "example", Function: "read", Call: call, Store: "OBJ_A", Ordinal: 1}
	laterOtherBucket := SiteKey{Package: "example", Function: "read", Call: call, Store: "OBJ_B", Ordinal: 1}
	firstLink := SiteKey{Package: "example", Function: "read", Call: call, Store: "OBJ_A", Ordinal: 2}
	secondLink := SiteKey{Package: "example", Function: "read", Call: call, Store: "OBJ_A", Ordinal: 3}
	for _, row := range []struct {
		name    string
		reads   int
		entries []Site
		want    [][]SiteKey
	}{
		{
			name:  "existing different bucket",
			reads: 1,
			entries: []Site{
				{SiteKey: receiver, Verbs: []Verb{VerbMsgGet}},
				{SiteKey: otherBucket, Verbs: []Verb{VerbInfo, VerbMsgGet}},
			},
			want: [][]SiteKey{{receiver}, {otherBucket}},
		},
		{
			name:  "same bucket alias keeps different bucket key",
			reads: 1,
			entries: []Site{
				{SiteKey: receiver, Verbs: []Verb{VerbMsgGet}},
				{SiteKey: otherBucket, Verbs: []Verb{VerbInfo, VerbMsgGet}},
				{SiteKey: sameBucket, Verbs: []Verb{VerbInfo, VerbMsgGet}},
			},
			want: [][]SiteKey{{receiver}, {otherBucket, sameBucket}},
		},
		{
			name:  "later legacy assignments stay reserved",
			reads: 2,
			entries: []Site{
				{SiteKey: receiver, Verbs: []Verb{VerbMsgGet}},
				{SiteKey: otherBucket, Verbs: []Verb{VerbInfo, VerbMsgGet}},
				{SiteKey: laterReceiver, Verbs: []Verb{VerbMsgGet}},
				{SiteKey: laterOtherBucket, Verbs: []Verb{VerbInfo, VerbMsgGet}},
				{SiteKey: firstLink, Verbs: []Verb{VerbInfo, VerbMsgGet}},
				{SiteKey: secondLink, Verbs: []Verb{VerbInfo, VerbMsgGet}},
			},
			want: [][]SiteKey{{receiver}, {otherBucket, firstLink}, {laterReceiver}, {laterOtherBucket, secondLink}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var sites []Obligation
			for read := range row.reads {
				origin := Origin{Path: "reads.go", Line: read + 1, Column: 1}
				sites = append(sites,
					Obligation{Function: "read", Call: call, Store: "OBJ_A", Folded: true, Verbs: []Verb{VerbMsgGet}, Role: RoleObjectReceiver, NativeAPI: "github.com/nats-io/nats.go", Origin: origin},
					Obligation{Function: "read", Call: call, Verbs: []Verb{VerbInfo, VerbMsgGet}, Role: RoleObjectLink, NativeAPI: "github.com/nats-io/nats.go", Origin: origin})
			}
			Allocate(sites)
			matches, matched, _ := Match(sites, row.entries)
			if len(matches) != len(row.want) || len(matched) != len(row.entries) {
				t.Fatalf("matching dimensions = %v, %v", matches, matched)
			}
			for i, indices := range matches {
				var keys []SiteKey
				for _, index := range indices {
					keys = append(keys, row.entries[index].SiteKey)
				}
				if !slices.Equal(keys, row.want[i]) {
					t.Errorf("%s keys = %v, want %v", sites[i].Role, keys, row.want[i])
				}
			}
			for i, used := range matched {
				if !used {
					t.Errorf("register key %s is unmatched", row.entries[i].SiteKey)
				}
			}
		})
	}
}
