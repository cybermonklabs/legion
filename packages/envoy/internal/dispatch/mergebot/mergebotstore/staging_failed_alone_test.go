package mergebotstore

import (
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A unit that left failed_alone stays out as a whole while every layer is at its departed head,
// and comes back whole once any layer has a new head: the failure was the unit's, and a changed
// unit is other work. An own_failure departure stays keyed to its own head (the control). A bot
// that keys failed_alone on each layer's head alone keeps the unchanged layers out.
func TestFailedAloneExcludesTheUnitUntilALayerChanges(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	unit, other := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	for _, id := range []uuid.UUID{unit, other} {
		if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at) values('acme/widgets',$1,$1,'base','[]','[]','leaves',now())`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test)
		select 'acme/widgets',$1::uuid,n,'head-'||n,'','failed_alone',1,'//pkg:test' from unnest(array[1,3,4])n
		union all select 'acme/widgets',$2::uuid,9,'head-9','','own_failure',1,'//pkg:test'`, unit, other); err != nil {
		t.Fatal(err)
	}
	at := func(heads map[int]string) []mergebot.Member {
		var members []mergebot.Member
		for _, n := range slices.Sorted(maps.Keys(heads)) {
			members = append(members, mergebot.Member{Number: n, Head: heads[n]})
		}
		return members
	}
	for _, tc := range []struct {
		name  string
		heads map[int]string
		want  []int
	}{
		{"every layer at its departed head", map[int]string{1: "head-1", 3: "head-3", 4: "head-4", 9: "head-9"}, []int{1, 3, 4, 9}},
		{"the top layer at a new head", map[int]string{1: "head-1", 3: "head-3", 4: "head-4b", 9: "head-9"}, []int{9}},
		{"a layer below at a new head", map[int]string{1: "head-1", 3: "head-3b", 4: "head-4", 9: "head-9"}, []int{9}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := New(pool).ExcludedHeads(t.Context(), "acme/widgets", at(tc.heads))
			if err != nil || !slices.Equal(slices.Sorted(maps.Keys(got)), tc.want) {
				t.Fatalf("excluded %v, %v; want the heads of %v", got, err, tc.want)
			}
		})
	}
}
