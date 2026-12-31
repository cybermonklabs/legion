package rolestore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// each is the three forms, of which each would write if nothing were in its way.
func (s *writerScene) each() map[string]groupForm {
	return map[string]groupForm{
		"create":  s.creates(onListener(0)),
		"change":  s.changes(rolestore.GroupChange{RestoredAt: time.Now()}),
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
	before := s.lastOfBoth()
	got, err := form(testwait.Context(s.T), url)
	if err == nil || want != nil && !errors.Is(err, want) || got.Record.Side != "" {
		s.Errorf("%s = %+v, %v; want a refusal (%v)", what, got, err, want)
	}
	if after := s.lastOfBoth(); after != before {
		s.Errorf("%s was refused, and the stores went from %d to %d", what, before, after)
	}
}

func TestAGroupsRecordIsWrittenOutsideAMove(t *testing.T) {
	r := start(t)
	t.Run("the first setup", func(t *testing.T) { firstSetup(t, r) })
	t.Run("a create where something is there", func(t *testing.T) { createOverSomething(t, r) })
	t.Run("a change", func(t *testing.T) { changeKeepsTheRest(t, r) })
	t.Run("a change while a move is not finished", func(t *testing.T) { changeDuringAMove(t, r) })
	t.Run("a change where no record counts", func(t *testing.T) { changeOfNothing(t, r) })
	t.Run("a replace", func(t *testing.T) { replaceKeepsNothing(t, r) })
	t.Run("two writers at one moment", func(t *testing.T) { twoWriters(t, r) })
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
	record := roles.Group{Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}, LeasesLostAt: lost, Number: ahead}
	s.writesBoth(roles.Group{Side: roles.GroupListener, Number: 1})
	s.writes(firstBucket, small, record)
	s.opens()

	record.RestoredAt = restored
	if got := s.wrote("a change of one time", s.changes(rolestore.GroupChange{RestoredAt: restored}), record, rolestore.CopyWritten); got.Number != ahead+1 {
		t.Errorf("the number after %d is %d", ahead, got.Number)
	}
	record.Roles = []string{}
	s.wrote("a change that empties the list", s.changes(rolestore.GroupChange{Roles: []string{}}), record, rolestore.CopyWritten)
	record.Side, record.LeasesLostAt = roles.GroupService, restored
	s.wrote("a change of the side and of the other time", s.changes(rolestore.GroupChange{Side: roles.GroupService, LeasesLostAt: restored}), record, rolestore.CopyWritten)
	s.reads("under a service that runs", roleservice.SideService, roleservice.SideListener, false)

	s.deletes(firstBucket, small)
	s.wrote("a change where the first store has lost the record", s.changes(rolestore.GroupChange{RestoredAt: restored}), record, rolestore.CopyWritten)
}

func changeDuringAMove(t *testing.T, r *rig) {
	s := newWriterScene(t, r)
	at := time.UnixMilli(1_798_000_000_000).UTC()
	move := roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: at, Number: 3}
	s.writes(firstBucket, small, move)
	s.writes(copyBucket, small, move)
	s.refuses("a change of the side", s.changes(rolestore.GroupChange{Side: roles.GroupService}), r.cluster.URL(), nil)
	s.refuses("a change of the list", s.changes(rolestore.GroupChange{Roles: []string{}}), r.cluster.URL(), nil)
	last := roles.Group{Side: roles.GroupService, StartedAt: at, Number: 4}
	s.writes(firstBucket, small, last)
	s.writes(copyBucket, small, last)
	s.refuses("a change of the side before the last step of a move", s.changes(rolestore.GroupChange{Side: roles.GroupListener}), r.cluster.URL(), nil)
	move = last
	move.LeasesLostAt = at
	s.wrote("a loss of the leases", s.changes(rolestore.GroupChange{LeasesLostAt: at}), move, rolestore.CopyWritten)
}

func changeOfNothing(t *testing.T, r *rig) {
	for what, puts := range map[string]func(s *writerScene){
		"no record":             func(*writerScene) {},
		"a spoiled one":         func(s *writerScene) { s.put(s.T, firstBucket, small, []byte(`{"v":1}`)) },
		"two that do not agree": disagree,
	} {
		t.Run(what, func(t *testing.T) {
			s := newWriterScene(t, r)
			puts(s)
			s.refuses("a change", s.changes(rolestore.GroupChange{Side: roles.GroupListener}), r.cluster.URL(), nil)
		})
	}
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
		first roles.Group
		want  error
	}{"create": {want: rolestore.ErrGroupExists}, "change": {first: onListener(1)}, "replace": {first: onListener(1)}} {
		t.Run(what, func(t *testing.T) {
			s := newWriterScene(t, r)
			if row.first.Side != "" {
				s.writesBoth(row.first)
			}
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+firstBucket+"."+small)
			held, late := make(chan struct{}), make(chan error, 1)
			relay.HoldNext(held)
			form := s.each()[what]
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

func clocksDiffer(t *testing.T, r *rig) {
	s := newWriterScene(t, r)
	s.writesBoth(onListener(1))
	for ahead, takes := range map[time.Duration]bool{11 * time.Second: false, -11 * time.Second: false, 9 * time.Second: true, -9 * time.Second: true} {
		before := s.lastOfBoth()
		_, err := rolestore.ChangeGroupAt(testwait.Context(t), r.asWriter(t, r.cluster.URL()), func() time.Time { return time.Now().Add(ahead) },
			small, rolestore.GroupChange{RestoredAt: time.Now()})
		if (err == nil) != takes || (s.lastOfBoth() != before) != takes {
			t.Errorf("a change by a clock that is %s ahead: %v, and the stores went from %d to %d; want it taken %t", ahead, err, before, s.lastOfBoth(), takes)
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
	form := s.changes(rolestore.GroupChange{Side: roles.GroupService})
	written := s.wrote("a change", func(ctx context.Context, _ string) (rolestore.GroupWrite, error) { return form(ctx, relay.URL()) }, onService(0), rolestore.CopyBehind)
	s.reads("before the pass", roleservice.SideService, roleservice.SideListener, true)
	s.passes("then", false)
	s.holdBoth("after the pass", small, text(t, small, written))

	unopened := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+copyStream)
	unopened.Misdirect(0, 1000, failing)
	form = s.changes(rolestore.GroupChange{Side: roles.GroupListener})
	s.wrote("a change while the copy cannot be opened", func(ctx context.Context, _ string) (rolestore.GroupWrite, error) { return form(ctx, unopened.URL()) }, onListener(0), rolestore.CopyBehind)
	s.deletes(firstBucket, small)
	s.refuses("a create while the copy cannot be opened", s.creates(onListener(0)), unopened.URL(), nil)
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
		s.put(t, bucket, small, []byte(`{"v":2,"side":"service"}`))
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
