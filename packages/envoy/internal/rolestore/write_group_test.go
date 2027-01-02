package rolestore_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const small = bus.RoleGroupSmall

type groupForm func(ctx context.Context, url string) (rolestore.GroupWrite, error)

type writerScene struct {
	*groupScene
	began uint64
}

func newWriterScene(t *testing.T, r *rig) *writerScene {
	t.Helper()
	return &writerScene{groupScene: newGroupScene(t, r), began: uint64(time.Now().Unix())}
}

func (s *writerScene) creates(record roles.Group) groupForm {
	return func(ctx context.Context, url string) (rolestore.GroupWrite, error) {
		return rolestore.CreateGroup(ctx, s.asWriter(s.T, url), small, record)
	}
}

func (s *writerScene) changes(change rolestore.GroupChange) groupForm {
	return func(ctx context.Context, url string) (rolestore.GroupWrite, error) {
		return rolestore.ChangeGroup(ctx, s.asWriter(s.T, url), small, change)
	}
}

func (s *writerScene) replaces(record roles.Group) groupForm {
	return func(ctx context.Context, url string) (rolestore.GroupWrite, error) {
		return rolestore.ReplaceGroup(ctx, s.asWriter(s.T, url), small, record)
	}
}

func (s *writerScene) each() map[string]groupForm {
	return map[string]groupForm{
		"create":  s.creates(onListener(0)),
		"change":  s.changes(rolestore.GroupChange{Side: roles.GroupListener, Roles: []string{}, RestoredAt: time.Now()}),
		"replace": s.replaces(onListener(0)),
	}
}

func (s *writerScene) wrote(what string, form groupForm, want roles.Group, second rolestore.GroupCopy) roles.Group {
	s.Helper()
	got, err := form(testwait.Context(s.T), s.cluster.URL())
	if err != nil {
		s.Fatalf("%s: %v", what, err)
	}
	want.Number = got.Record.Number
	if !got.Record.Equal(want) || got.Record.Number < s.began || got.Copy != second || (got.CopyError != nil) != (second == rolestore.CopyBehind) {
		s.Errorf("%s wrote %+v, want %+v with a number from %d on and the copy %d", what, got, want, s.began, second)
	}
	if stored := s.stored(firstBucket, small); stored != text(s.T, small, got.Record) {
		s.Errorf("%s: the first store holds %s, want %+v", what, stored, got.Record)
	}
	if second == rolestore.CopyWritten {
		s.holdBoth(what, small, text(s.T, small, got.Record))
	}
	return got.Record
}

func (s *writerScene) refuses(what string, form groupForm, url string, want error) {
	s.Helper()
	before := s.written()
	got, err := form(testwait.Context(s.T), url)
	if err == nil || want != nil && !errors.Is(err, want) || got.Record.Side != "" {
		s.Errorf("%s = %+v, %v; want a refusal (%v)", what, got, err, want)
	}
	if after := s.written(); after != before {
		s.Errorf("%s was refused, and the stores went from %d to %d", what, before, after)
	}
}

func TestAGroupsRecordIsWrittenOutsideAMove(t *testing.T) {
	r := start(t)
	t.Run("the first setup", func(t *testing.T) { firstSetup(t, r) })
	t.Run("a create where something is there", func(t *testing.T) { createOverSomething(t, r) })
	t.Run("a change", func(t *testing.T) { changeKeepsTheRest(t, r) })
	t.Run("a change that names the number", func(t *testing.T) { changeNamesTheNumber(t, r) })
	t.Run("a change where each store has a later time", func(t *testing.T) { changeKeepsTheLaterTimes(t, r) })
	t.Run("a change that would move a role", func(t *testing.T) { changeMovesNoRole(t, r) })
	t.Run("a change of the list where the places differ", func(t *testing.T) { changeWaitsForThePlaces(t, r) })
	t.Run("a change while a move is not finished", func(t *testing.T) { changeDuringAMove(t, r) })
	t.Run("a change where no record counts", func(t *testing.T) { changeOfNothing(t, r) })
	t.Run("a list after a loss", func(t *testing.T) { listAfterALoss(t, r) })
	t.Run("a change where a lower number lies over the highest", func(t *testing.T) { changeOverALowerNumber(t, r) })
	t.Run("a replace", func(t *testing.T) { replaceKeepsNothing(t, r) })
	t.Run("two writers at one moment", func(t *testing.T) { twoWriters(t, r) })
	t.Run("another writer is first in the second store", func(t *testing.T) { anotherIsFirstInTheSecond(t, r) })
	t.Run("the clocks differ", func(t *testing.T) { clocksDiffer(t, r) })
	t.Run("the second store does not take the write", func(t *testing.T) { secondStoreIsBehind(t, r) })
	t.Run("a store that cannot be read", func(t *testing.T) { storeCannotBeRead(t, r) })
	t.Run("a record of a later release", func(t *testing.T) { recordOfALaterRelease(t, r) })
	t.Run("a store that could lose a record", func(t *testing.T) { storeCouldLoseARecord(t, r) })
}

func firstSetup(t *testing.T, r *rig) {
	s := newWriterScene(t, r)
	rolestoretest.Delete(t, r.conn, groupsStream)
	rolestoretest.Delete(t, r.conn, copyStream)
	config := rolestoretest.Configs()[groupsStream]
	config.Metadata = map[string]string{topology.RoleGroupKeysMetadataKey: topology.RoleGroupKeysUnwritten}
	rolestoretest.Make(t, r.cluster, r.conn, config)
	record := roles.Group{Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}}
	written := s.wrote("a create before the second store is there", s.creates(record), record, rolestore.CopyMissing)
	if _, err := rolestore.CreateGroup(testwait.Context(t), r.asWriter(t, r.cluster.URL()), bus.RoleGroupRest, onListener(0)); err != nil {
		t.Fatal(err)
	}

	rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[copyStream])
	info, err := r.js.StreamInfo(groupsStream)
	if err != nil {
		t.Fatal(err)
	}
	delete(info.Config.Metadata, topology.RoleGroupKeysMetadataKey)
	testnats.UpdateStream(t, r.js, info.Config)
	s.opens()
	s.passes("once both stores are there", false)
	s.holdBoth("then", small, text(t, small, written))
}

func createOverSomething(t *testing.T, r *rig) {
	for what, puts := range map[string]func(s *writerScene, bucket string){
		"a record":                  func(s *writerScene, bucket string) { s.writes(bucket, small, onService(1)) },
		"a value that is no record": func(s *writerScene, bucket string) { s.put(s.T, bucket, small, []byte(`{"v":1}`)) },
		"an answer of the server":   func(s *writerScene, bucket string) { s.spoil(s.T, "KV_"+bucket, small, "an error") },
	} {
		for _, bucket := range bothBuckets {
			t.Run(what+" in "+bucket, func(t *testing.T) {
				s := newWriterScene(t, r)
				puts(s, bucket)
				s.refuses("a create", s.creates(onListener(0)), r.cluster.URL(), rolestore.ErrGroupExists)
			})
		}
	}
}

func changeKeepsTheRest(t *testing.T, r *rig) {
	s := newWriterScene(t, r)
	lost, restored := time.UnixMilli(1_798_000_000_123).UTC(), time.UnixMilli(1_798_000_500_456).UTC()
	ahead := s.began + 1000
	record := roles.Group{
		Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}, LeasesLostAt: lost, Number: ahead,
		Place: rolelease.Place{Number: 812, At: lost, Void: []string{strings.Repeat("2", 64), strings.Repeat("1", 64)}},
	}
	s.writesBoth(roles.Group{Side: roles.GroupListener, Number: 1})
	s.writes(firstBucket, small, record)
	s.opens()

	record.RestoredAt = restored
	if got := s.wrote("a change of one time", s.changes(rolestore.GroupChange{RestoredAt: restored}), record, rolestore.CopyWritten); got.Number != ahead+1 {
		t.Errorf("the number after %d is %d", ahead, got.Number)
	}
	record.Roles = []string{}
	s.wrote("a change that empties the list", s.changes(rolestore.GroupChange{Roles: []string{}}), record, rolestore.CopyWritten)
	record.Roles, record.LeasesLostAt = []string{"ACME.tester"}, restored
	s.wrote("a change of the list and of the other time that names the same side", s.changes(rolestore.GroupChange{Side: roles.GroupListener, Roles: record.Roles, LeasesLostAt: restored}), record, rolestore.CopyWritten)
	s.reads("under a service that runs", roleservice.SideListener, roleservice.SideListener, false)

	s.deletes(firstBucket, small)
	s.wrote("a change where the first store has lost the record", s.changes(rolestore.GroupChange{RestoredAt: restored}), record, rolestore.CopyWritten)
}

func changeNamesTheNumber(t *testing.T, r *rig) {
	s := newWriterScene(t, r)
	ahead := s.began + 1000
	record := onListener(ahead)
	s.writesBoth(onListener(1))
	s.writes(copyBucket, small, record)
	named := func(number uint64) groupForm { return s.changes(rolestore.GroupChange{Number: number}) }
	for _, low := range []uint64{1, s.began - 1, ahead} {
		s.refuses("a number that the record passes by itself", named(low), r.cluster.URL(), nil)
	}
	s.refuses("a number that no record can have", named(1<<53), r.cluster.URL(), nil)
	for _, number := range []uint64{ahead + 1, ahead + 1000} {
		if got := s.wrote("a change of the number", named(number), record, rolestore.CopyWritten); got.Number != number {
			t.Errorf("the record has the number %d, want %d", got.Number, number)
		}
	}
	for _, bucket := range bothBuckets {
		s.deletes(bucket, small)
	}
	s.refuses("a number that is in the past", s.changes(rolestore.GroupChange{Side: roles.GroupListener, Roles: []string{}, Number: s.began - 1}), r.cluster.URL(), nil)
	again := rolestore.GroupChange{Side: roles.GroupListener, Roles: []string{}, Number: ahead + 2000}
	if got := s.wrote("a whole record with its number", s.changes(again), record, rolestore.CopyWritten); got.Number != again.Number {
		t.Errorf("the whole record has the number %d, want %d", got.Number, again.Number)
	}
}

func changeKeepsTheLaterTimes(t *testing.T, r *rig) {
	early, late := time.UnixMilli(1_798_000_000_123).UTC(), time.UnixMilli(1_798_000_500_456).UTC()
	for _, newer := range bothBuckets {
		s := newWriterScene(t, r)
		for _, bucket := range bothBuckets {
			record := roles.Group{Side: roles.GroupListener, LeasesLostAt: early, RestoredAt: late, Number: 4}
			if bucket == newer {
				record = roles.Group{Side: roles.GroupListener, LeasesLostAt: late, RestoredAt: early, Number: 5}
			}
			s.writes(bucket, small, record)
		}
		want := roles.Group{Side: roles.GroupListener, LeasesLostAt: late, RestoredAt: late}
		s.wrote("a change of another field", s.changes(rolestore.GroupChange{Roles: []string{}, Number: s.began + 1000}), want, rolestore.CopyWritten)
		s.wrote("a change to earlier times", s.changes(rolestore.GroupChange{LeasesLostAt: early, RestoredAt: early}), want, rolestore.CopyWritten)
	}
}

func changeWaitsForThePlaces(t *testing.T, r *rig) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	young, old := now.Add(-71*time.Hour), now.Add(-73*time.Hour)
	at := func(record roles.Group, number uint64, at time.Time) roles.Group {
		record.Place = rolelease.Place{Number: number, At: at}
		return record
	}
	for what, row := range map[string]struct {
		small, rest roles.Group
		waits       bool
	}{
		"both have one place":                             {at(onListener(1), 5, young), at(onListener(1), 5, young), false},
		"two places, the later one younger than 72 hours": {at(onListener(1), 5, old), at(onListener(1), 9, young), true},
		"two places, both older than 72 hours":            {at(onListener(1), 5, old.Add(-time.Hour)), at(onListener(1), 9, old), false},
		"the small group alone has a place":               {at(onListener(1), 5, young), onListener(1), true},
		"the rest alone has a place":                      {onListener(1), at(onListener(1), 5, young), true},
		"two places, and both groups at the service":      {at(onService(1), 5, old), at(onService(1), 9, young), true},
	} {
		t.Run(what, func(t *testing.T) {
			s := newWriterScene(t, r)
			for _, bucket := range bothBuckets {
				s.writes(bucket, small, row.small)
				s.writes(bucket, bus.RoleGroupRest, row.rest)
			}
			list := rolestore.GroupChange{Roles: []string{"ACME.tester"}}
			if row.waits {
				s.refuses("another list", s.changes(list), r.cluster.URL(), nil)
				from := young.Add(72*time.Hour + time.Second - time.Nanosecond).Truncate(time.Second).Format(time.RFC3339)
				if _, err := s.changes(list)(testwait.Context(t), r.cluster.URL()); err == nil || !strings.Contains(err.Error(), from) {
					t.Errorf("the refusal is %v, want one that names %s", err, from)
				}
				list = rolestore.GroupChange{RestoredAt: now}
				row.small.RestoredAt = now
			}
			row.small.Roles = list.Roles
			s.wrote("a change that is taken", s.changes(list), row.small, rolestore.CopyWritten)
		})
	}
}

func listAfterALoss(t *testing.T, r *rig) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	young, old := now.Add(-71*time.Hour), now.Add(-73*time.Hour)
	at := func(record roles.Group, at time.Time) roles.Group {
		record.Place = rolelease.Place{Number: 5, At: at}
		return record
	}
	for what, row := range map[string]struct {
		first, second, rest roles.Group
		uncompared          bool
		from                time.Time
	}{
		"the other group has a young place":     {rest: at(onListener(1), young), uncompared: true, from: young.Add(72 * time.Hour)},
		"the other group has an old place":      {rest: at(onListener(1), old), uncompared: true},
		"no group has a place":                  {rest: onListener(1), uncompared: true},
		"the small group still has a young one": {first: at(onListener(4), young), second: at(onService(4), young), rest: onListener(1), uncompared: true, from: young.Add(72 * time.Hour)},
		"a record of the small group counts":    {first: at(onListener(4), young), second: at(onListener(4), young), rest: at(onListener(1), young)},
	} {
		t.Run(what, func(t *testing.T) {
			s := newWriterScene(t, r)
			for bucket, record := range map[string]roles.Group{firstBucket: row.first, copyBucket: row.second} {
				if s.writes(bucket, bus.RoleGroupRest, row.rest); record.Side != "" {
					s.writes(bucket, small, record)
				}
			}
			got, err := s.changes(rolestore.GroupChange{Side: roles.GroupListener, Roles: []string{}})(testwait.Context(t), r.cluster.URL())
			if err != nil || got.ListUncompared != row.uncompared || !got.OtherListFrom.Equal(row.from) {
				t.Errorf("ChangeGroup = %+v, %v; want the list uncompared: %t, and another one from %s on", got, err, row.uncompared, row.from)
			}
		})
	}
}

func changeMovesNoRole(t *testing.T, r *rig) {
	at := time.UnixMilli(1_798_000_000_000).UTC()
	list := rolestore.GroupChange{Roles: []string{"ACME.tester"}}
	for what, row := range map[string]struct {
		small, rest roles.Group
		change      rolestore.GroupChange
	}{
		"another side": {onListener(1), onListener(1), rolestore.GroupChange{Side: roles.GroupService}},
		"another list beside a group on the other side":      {onListener(1), onService(1), list},
		"another list beside a group that moves":             {onListener(1), roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: at, Number: 1}, list},
		"another list beside a group in the end of its move": {onService(1), roles.Group{Side: roles.GroupService, StartedAt: at, Number: 1}, list},
		"another list beside a group without a record":       {onListener(1), roles.Group{}, list},
	} {
		t.Run(what, func(t *testing.T) {
			s := newWriterScene(t, r)
			for _, bucket := range bothBuckets {
				s.writes(bucket, small, row.small)
				if row.rest.Side != "" {
					s.writes(bucket, bus.RoleGroupRest, row.rest)
				}
			}
			s.refuses("the change", s.changes(row.change), r.cluster.URL(), nil)
			again := rolestore.GroupChange{Side: row.small.Side, Roles: []string{}, RestoredAt: at}
			row.small.RestoredAt = at
			s.wrote("a change with the side and the list that the record has", s.changes(again), row.small, rolestore.CopyWritten)
		})
	}
}

func changeDuringAMove(t *testing.T, r *rig) {
	s := newWriterScene(t, r)
	at := time.UnixMilli(1_798_000_000_000).UTC()
	move := roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: at, Number: 3}
	last := roles.Group{Side: roles.GroupService, StartedAt: at, Number: 4}
	for _, record := range []roles.Group{move, last} {
		s.writesBoth(onService(1))
		s.writes(firstBucket, small, record)
		s.writes(copyBucket, small, record)
		s.refuses("a change of the side", s.changes(rolestore.GroupChange{Side: roles.GroupListener}), r.cluster.URL(), nil)
		s.refuses("a change of the list", s.changes(rolestore.GroupChange{Roles: []string{"ACME.tester"}}), r.cluster.URL(), nil)
	}
	last.LeasesLostAt = at
	s.wrote("a loss of the leases", s.changes(rolestore.GroupChange{LeasesLostAt: at}), last, rolestore.CopyWritten)
}

func changeOfNothing(t *testing.T, r *rig) {
	lost, restored := time.UnixMilli(1_798_000_000_123).UTC(), time.UnixMilli(1_798_000_500_456).UTC()
	one, two := strings.Repeat("1", 64), strings.Repeat("2", 64)
	for what, row := range map[string]struct {
		puts  func(s *writerScene)
		kept  time.Time
		place rolelease.Place
	}{
		"no record":     {puts: func(*writerScene) {}},
		"a spoiled one": {puts: func(s *writerScene) { s.put(s.T, firstBucket, small, []byte(`{"v":1}`)) }},
		"two that do not agree": {kept: lost, place: rolelease.Place{Number: 700, At: lost, Void: []string{one, two}}, puts: func(s *writerScene) {
			first, second := onService(4), onListener(4)
			first.LeasesLostAt = lost
			first.Place = rolelease.Place{Number: 812, At: restored, Void: []string{one}}
			second.Place = rolelease.Place{Number: 700, At: lost, Void: []string{two}}
			s.writes(firstBucket, small, first)
			s.writes(copyBucket, small, second)
		}},
	} {
		for list, named := range map[string][]string{"a list": {"ACME.reviewer"}, "an empty list": {}} {
			t.Run(what+", and "+list, func(t *testing.T) {
				s := newWriterScene(t, r)
				row.puts(s)
				s.refuses("the note of a loss", s.changes(rolestore.GroupChange{LeasesLostAt: restored}), r.cluster.URL(), nil)
				s.refuses("a list without a side", s.changes(rolestore.GroupChange{Roles: named}), r.cluster.URL(), nil)
				s.refuses("a side without a list", s.changes(rolestore.GroupChange{Side: roles.GroupListener}), r.cluster.URL(), nil)
				s.refuses("a side that moves", s.changes(rolestore.GroupChange{Side: roles.GroupMoving, Roles: named}), r.cluster.URL(), nil)
				whole := roles.Group{Side: roles.GroupListener, Roles: named, LeasesLostAt: row.kept, RestoredAt: restored, Place: row.place}
				s.wrote("a side, a list and a restore", s.changes(rolestore.GroupChange{Side: roles.GroupListener, Roles: named, RestoredAt: restored}), whole, rolestore.CopyWritten)
			})
		}
	}
	t.Run("two that do not agree, with more void copies than a record takes", func(t *testing.T) {
		s := newWriterScene(t, r)
		first, second := onService(4), onListener(4)
		first.Place, second.Place = rolelease.Place{Number: 700, At: lost}, rolelease.Place{Number: 700, At: lost}
		for i := range roles.GroupVoidMax {
			first.Place.Void = append(first.Place.Void, fmt.Sprintf("%064x", i))
			second.Place.Void = append(second.Place.Void, fmt.Sprintf("%064x", i+3))
		}
		s.writes(firstBucket, small, first)
		s.writes(copyBucket, small, second)
		whole := rolestore.GroupChange{Side: roles.GroupListener, Roles: []string{}}
		written, err := rolestore.ChangeGroup(testwait.Context(t), r.asWriter(t, r.cluster.URL()), small, whole)
		kept, all := written.Record.Place.Void, slices.Compact(slices.Sorted(slices.Values(slices.Concat(first.Place.Void, second.Place.Void))))
		if got := slices.Sorted(slices.Values(slices.Concat(kept, written.LeftOut))); err != nil || len(kept) != roles.GroupVoidMax || !slices.Equal(got, all) {
			t.Errorf("ChangeGroup keeps %d void copies and leaves out %q, %v; want %d kept, and each other one named", len(kept), written.LeftOut, err, roles.GroupVoidMax)
		}
	})
	s := newWriterScene(t, r)
	written, err := rolestore.ChangeGroup(testwait.Context(t), r.asWriter(t, r.cluster.URL()), bus.RoleGroupRest, rolestore.GroupChange{Side: roles.GroupService})
	if err != nil {
		t.Fatal(err)
	}
	s.holdBoth("a side for the group without a list", bus.RoleGroupRest, text(t, bus.RoleGroupRest, written.Record))
	s.writes(firstBucket, small, roles.Group{Side: roles.GroupService, StartedAt: lost, Number: 4})
	s.writes(copyBucket, small, onListener(4))
	s.refuses("a side and a list where one of two that do not agree comes from a move",
		s.changes(rolestore.GroupChange{Side: roles.GroupService, Roles: []string{}}), r.cluster.URL(), nil)
}

func changeOverALowerNumber(t *testing.T, r *rig) {
	lost := time.UnixMilli(1_798_000_000_123).UTC()
	place := rolelease.Place{Number: 812, At: lost, Void: []string{strings.Repeat("1", 64)}}
	highest := roles.Group{Side: roles.GroupService, LeasesLostAt: lost, Number: uint64(time.Now().Add(time.Hour).Unix()), Place: place}
	covered := func(t *testing.T, record roles.Group) *writerScene {
		s := newWriterScene(t, r)
		s.writes(firstBucket, small, record)
		s.writes(firstBucket, small, onListener(7))
		s.spoil(t, groupsStream, small, "an error")
		return s
	}
	t.Run("the highest is none of a move", func(t *testing.T) {
		s := covered(t, highest)
		whole := rolestore.GroupChange{Side: roles.GroupListener, Roles: []string{}}
		tooLow := whole
		tooLow.Number = highest.Number
		s.refuses("a number that was read already", s.changes(tooLow), r.cluster.URL(), nil)
		got := s.wrote("a side and a list", s.changes(whole), roles.Group{Side: roles.GroupListener, LeasesLostAt: lost, Place: place}, rolestore.CopyWritten)
		if got.Number != highest.Number+1 {
			t.Errorf("the record gets number %d, want %d: one more than the highest that the store has", got.Number, highest.Number+1)
		}
	})
	t.Run("the highest comes from a move", func(t *testing.T) {
		move := highest
		move.StartedAt = lost
		s := covered(t, move)
		s.refuses("a side and a list", s.changes(rolestore.GroupChange{Side: roles.GroupListener, Roles: []string{}}), r.cluster.URL(), nil)
	})
}

func disagree(s *writerScene) {
	s.writes(firstBucket, small, onService(4))
	s.writes(copyBucket, small, onListener(4))
}

func replaceKeepsNothing(t *testing.T, r *rig) {
	at := time.UnixMilli(1_798_000_000_000).UTC()
	record := roles.Group{Side: roles.GroupService, Roles: []string{"ACME.reviewer"}, RestoredAt: at}
	for what, puts := range map[string]func(s *writerScene){
		"nothing": func(*writerScene) {},
		"a good record": func(s *writerScene) {
			s.writesBoth(roles.Group{Side: roles.GroupListener, LeasesLostAt: at, Number: 9})
		},
		"a spoiled one":               func(s *writerScene) { s.put(s.T, firstBucket, small, []byte(`{"v":1}`)) },
		"answers of the server alone": func(s *writerScene) { s.spoil(s.T, groupsStream, small, "an error") },
		"two that do not agree":       disagree,
		"a move that was cut off": func(s *writerScene) {
			move := roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: at, Number: 3}
			s.writes(firstBucket, small, move)
			s.writes(copyBucket, small, move)
		},
	} {
		t.Run(what, func(t *testing.T) {
			s := newWriterScene(t, r)
			puts(s)
			s.wrote("a replace", s.replaces(record), record, rolestore.CopyWritten)
		})
	}
	s := newWriterScene(t, r)
	for what, form := range map[string]func(roles.Group) groupForm{"create": s.creates, "replace": s.replaces} {
		s.refuses(what+" of a record that moves", form(roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: at}), r.cluster.URL(), nil)
		s.refuses(what+" of a record with a start", form(roles.Group{Side: roles.GroupService, StartedAt: at}), r.cluster.URL(), nil)
	}
}

func twoWriters(t *testing.T, r *rig) {
	for what, row := range map[string]struct {
		form  string
		first roles.Group
		want  error
	}{
		"create":                            {form: "create", want: rolestore.ErrGroupExists},
		"change":                            {form: "change", first: onListener(1)},
		"change that writes a whole record": {form: "change"},
		"replace":                           {form: "replace", first: onListener(1)},
	} {
		t.Run(what, func(t *testing.T) {
			s := newWriterScene(t, r)
			if row.first.Side != "" {
				s.writesBoth(row.first)
			}
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+firstBucket+"."+small)
			held, late := make(chan struct{}), make(chan error, 1)
			relay.HoldNext(held)
			form := s.each()[row.form]
			ctx := testwait.Context(t)
			go func() {
				_, err := form(ctx, relay.URL())
				late <- err
			}()
			testwait.Eventually(t, "the late writer's write to be under way", func() bool { return relay.Sent() == 1 })
			won, err := form(ctx, r.cluster.URL())
			if err != nil {
				t.Fatal(err)
			}
			close(held)
			if err := testwait.Receive(t, "the answer to the late writer", late); err == nil || row.want != nil && !errors.Is(err, row.want) {
				t.Errorf("the late writer hears %v, want a refusal (%v)", err, row.want)
			}
			s.holdBoth("then", small, text(t, small, won.Record))
		})
	}
}

func anotherIsFirstInTheSecond(t *testing.T, r *rig) {
	for what, row := range map[string]struct {
		brings func(ours roles.Group) roles.Group
		want   rolestore.GroupCopy
		fails  bool
	}{
		"the same record":     {brings: func(ours roles.Group) roles.Group { return ours }, want: rolestore.CopyWritten},
		"an older record":     {brings: func(roles.Group) roles.Group { return onListener(2) }, want: rolestore.CopyBehind},
		"a newer record":      {brings: func(ours roles.Group) roles.Group { return onListener(ours.Number + 1) }, fails: true},
		"another of its rank": {brings: func(ours roles.Group) roles.Group { return onService(ours.Number) }, fails: true},
	} {
		t.Run(what, func(t *testing.T) {
			s := newWriterScene(t, r)
			s.writesBoth(onListener(1))
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+copyBucket+"."+small)
			held := make(chan struct{})
			relay.HoldNext(held)
			type answer struct {
				got rolestore.GroupWrite
				err error
			}
			late := make(chan answer, 1)
			ctx := testwait.Context(t)
			go func() {
				got, err := s.changes(rolestore.GroupChange{RestoredAt: time.Now()})(ctx, relay.URL())
				late <- answer{got, err}
			}()
			testwait.Eventually(t, "the write into the second store to be under way", func() bool { return relay.Sent() == 1 })
			ours, err := roles.DecodeGroup(small, []byte(s.stored(firstBucket, small)))
			if err != nil {
				t.Fatal(err)
			}
			s.writes(copyBucket, small, row.brings(ours))
			close(held)
			a := testwait.Receive(t, "the answer", late)
			if (a.err != nil) != row.fails || a.got.Copy != row.want || (a.got.CopyError != nil) != (row.want == rolestore.CopyBehind) {
				t.Errorf("the writer hears %+v, %v; want the copy %d, and an error %t", a.got, a.err, row.want, row.fails)
			}
			if row.fails != (a.got.Record.Side == "") {
				t.Errorf("the writer hears of the record %+v", a.got.Record)
			}
		})
	}
}

func clocksDiffer(t *testing.T, r *rig) {
	s := newWriterScene(t, r)
	s.writesBoth(onListener(1))
	for ahead, takes := range map[time.Duration]bool{11 * time.Second: false, -11 * time.Second: false, 9 * time.Second: true, -9 * time.Second: true} {
		before := s.written()
		_, err := rolestore.ChangeGroupAt(testwait.Context(t), r.asWriter(t, r.cluster.URL()), func() time.Time { return time.Now().Add(ahead) },
			small, rolestore.GroupChange{RestoredAt: time.Now()})
		if (err == nil) != takes || (s.written() != before) != takes {
			t.Errorf("a change by a clock that is %s ahead: %v, and the stores went from %d to %d; want it taken %t", ahead, err, before, s.written(), takes)
		}
	}
}

func secondStoreIsBehind(t *testing.T, r *rig) {
	s := newWriterScene(t, r)
	s.writesBoth(onListener(1))
	s.opens()
	failing := testnats.AnswerStoreFailure(t, r.conn)
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+copyBucket+"."+small)
	relay.Misdirect(0, 1, failing)
	restored := onListener(0)
	restored.RestoredAt = time.UnixMilli(1_798_000_000_000).UTC()
	form := s.changes(rolestore.GroupChange{RestoredAt: restored.RestoredAt})
	written := s.wrote("a change", func(ctx context.Context, _ string) (rolestore.GroupWrite, error) { return form(ctx, relay.URL()) }, restored, rolestore.CopyBehind)
	s.reads("before the pass", roleservice.SideListener, roleservice.SideListener, true)
	s.passes("then", false)
	s.holdBoth("after the pass", small, text(t, small, written))

	unopened := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+copyStream)
	unopened.Misdirect(0, 1000, failing)
	s.wrote("a change while the copy cannot be opened", func(ctx context.Context, _ string) (rolestore.GroupWrite, error) { return form(ctx, unopened.URL()) }, restored, rolestore.CopyBehind)
	s.deletes(firstBucket, small)
	for _, form := range []string{"create", "change"} {
		s.refuses("a "+form+" while the copy cannot be opened", s.each()[form], unopened.URL(), nil)
	}
}

func storeCannotBeRead(t *testing.T, r *rig) {
	failing := testnats.AnswerStoreFailure(t, r.conn)
	for _, bucket := range bothBuckets {
		s := newWriterScene(t, r)
		s.writes(bucket, small, onService(1))
		for what, form := range s.each() {
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET.KV_"+bucket)
			relay.Misdirect(0, 100, failing)
			s.refuses(what+" over a record of "+bucket+" that the server does not return", form, relay.URL(), bus.ErrUnreadableSubject)
		}
	}
	s := newWriterScene(t, r)
	s.writes(copyBucket, small, onService(1))
	rolestoretest.Delete(t, r.conn, groupsStream)
	for what, form := range s.each() {
		if got, err := form(testwait.Context(t), r.cluster.URL()); err == nil {
			t.Errorf("%s without a first store = %+v", what, got)
		}
	}
	if stored := s.stored(copyBucket, small); stored != text(t, small, onService(1)) {
		t.Errorf("without a first store the second one holds %s", stored)
	}
	rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[groupsStream])
}

func recordOfALaterRelease(t *testing.T, r *rig) {
	for _, bucket := range bothBuckets {
		s := newWriterScene(t, r)
		s.put(t, bucket, small, []byte(`{"v":3,"side":"service"}`))
		for what, form := range s.each() {
			s.refuses(what+" over a record of a later release in "+bucket, form, r.cluster.URL(), roles.ErrNewerGroup)
		}
	}
}

func storeCouldLoseARecord(t *testing.T, r *rig) {
	for _, stream := range []string{groupsStream, copyStream} {
		s := newWriterScene(t, r)
		config := rolestoretest.Configs()[stream]
		config.MaxMsgsPerSubject = 1
		rolestoretest.Delete(t, r.conn, stream)
		rolestoretest.Make(t, r.cluster, r.conn, config)
		for what, form := range s.each() {
			s.refuses(what+" where "+stream+" keeps one value", form, r.cluster.URL(), nil)
		}
		r.lose(t, stream)
	}
}
