package rolestore_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	storesDiffer      = "envoy_role_service_group_stores_differ"
	unreadableRecords = "envoy_role_service_unreadable_records_total"
	firstBucket       = bus.RoleGroupsBucket
	copyBucket        = bus.RoleGroupsCopyBucket
)

var (
	bothBuckets = []string{firstBucket, copyBucket}
	bothGroups  = []string{bus.RoleGroupSmall, bus.RoleGroupRest}
)

type groupScene struct {
	*testing.T
	*rig
	seen     *rolestore.Seen
	registry *metrics.Registry
	signals  *roleservice.Signals
	log      *logtest.Buffer
	stores   roleservice.Stores
	engine   *roleservice.Engine
}

func newGroupScene(t *testing.T, r *rig) *groupScene {
	t.Helper()
	r.empty(t, groupsStream, copyStream)
	return newProcess(t, r)
}

func newProcess(t *testing.T, r *rig) *groupScene {
	registry := metrics.New()
	return &groupScene{T: t, rig: r, seen: rolestore.NewSeen(time.Now), registry: registry, signals: roleservice.NewSignals(registry), log: new(logtest.Buffer)}
}

func (s *groupScene) tries(url string) error {
	s.Helper()
	stores, end, err := rolestore.Open(testwait.Context(s.T), s.client(s.T, url), s.calls, s.seen, s.signals, slog.New(slog.NewTextHandler(s.log, nil)))
	if err != nil {
		return err
	}
	s.Cleanup(end)
	s.stores, s.engine = stores, engineOn(stores, s.signals)
	return nil
}

func (s *groupScene) opens() {
	s.Helper()
	if err := s.tries(s.cluster.URL()); err != nil {
		s.Fatal(err)
	}
}

func (s *groupScene) writes(bucket, key string, record roles.Group) {
	s.Helper()
	rolestoretest.PutGroup(s.T, s.conn, bucket, key, record)
}

func (s *groupScene) writesBoth(record roles.Group) {
	s.Helper()
	for _, bucket := range bothBuckets {
		for _, key := range bothGroups {
			s.writes(bucket, key, record)
		}
	}
}

func (s *groupScene) reads(when string, small, rest roleservice.Side, differ bool) roleservice.Groups {
	s.Helper()
	stored := s.written()
	got, err := s.stores.Groups.Read(testwait.Context(s.T))
	if err != nil || got.Small.Side != small || got.Rest.Side != rest || got.StoreTime.IsZero() {
		s.Errorf("%s: the groups are %+v (%v), want the sides %d and %d", when, got, err, small, rest)
	}
	s.alarms(when, differ)
	s.wroteNothing(when, "the read", stored)
	return got
}

func (s *groupScene) alarms(when string, differ bool) {
	s.Helper()
	want := storesDiffer + " 0\n"
	if differ {
		want = storesDiffer + " 1\n"
	}
	if text := string(s.registry.Text(storesDiffer)); !strings.Contains(text, want) {
		s.Errorf("%s: the signal says %q, want %q", when, text, want)
	}
}

func (s *groupScene) wroteNothing(when, what string, before [2]uint64) {
	s.Helper()
	if after := s.written(); after != before {
		s.Errorf("%s: %s wrote: the streams went from %v to %v", when, what, before, after)
	}
}

func (s *groupScene) passes(when string, differ bool) {
	s.Helper()
	if err := s.engine.Pass(testwait.Context(s.T)); err != nil {
		s.Errorf("%s: the minute pass: %v", when, err)
	}
	s.alarms(when+", at the end of the pass", differ)
}

func (s *groupScene) passesInVain(when string) {
	s.Helper()
	before := s.written()
	if err := s.stores.Groups.MakeWhole(testwait.Context(s.T)); err != nil {
		s.Errorf("%s: the minute pass: %v", when, err)
	}
	s.wroteNothing(when, "the pass", before)
}

func (s *groupScene) stored(bucket, key string) string {
	s.Helper()
	newest, err := s.js.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return ""
	}
	if err != nil {
		s.Fatal(err)
	}
	return string(newest.Data)
}

func (s *groupScene) holdBoth(when, key, want string) {
	s.Helper()
	for _, bucket := range bothBuckets {
		if got := s.stored(bucket, key); got != want {
			s.Errorf("%s: %s of %s is %q, want %q", when, key, bucket, got, want)
		}
	}
}

func (s *groupScene) waitsForAPerson(when, key string, waits bool) {
	s.Helper()
	if said := strings.Contains(s.log.Lines("change-group"), "key="+key+" "); said != waits {
		s.Errorf("%s: the log says %q, want it to name change-group for %s: %t", when, s.log.String(), key, waits)
	}
}

func (s *groupScene) writesAgain(key string, side roles.GroupSide, number uint64) roles.Group {
	s.Helper()
	change := rolestore.GroupChange{Side: side, Number: number}
	if key == bus.RoleGroupSmall {
		change.Roles = []string{}
	}
	written, err := rolestore.ChangeGroup(testwait.Context(s.T), s.asWriter(s.T, s.cluster.URL()), key, change)
	if err != nil || written.Copy != rolestore.CopyWritten {
		s.Fatalf("ChangeGroup of %s = %+v (%v), want it in both stores", key, written, err)
	}
	return written.Record
}

func (s *groupScene) written() (last [2]uint64) {
	s.Helper()
	for i, stream := range []string{groupsStream, copyStream} {
		info, err := s.js.StreamInfo(stream)
		switch {
		case err == nil:
			last[i] = info.State.LastSeq
		case !errors.Is(err, nats.ErrStreamNotFound):
			s.Fatal(err)
		}
	}
	return last
}

func (s *groupScene) deletes(bucket, key string) {
	s.Helper()
	if err := s.js.PurgeStream("KV_"+bucket, &nats.StreamPurgeRequest{Subject: "$KV." + bucket + "." + key}); err != nil {
		s.Fatal(err)
	}
}

func (s *groupScene) logged(bucket, key string, words ...string) {
	s.Helper()
	for line := range strings.Lines(s.log.Lines(" why=")) {
		named := strings.Contains(line, "level=ERROR") && strings.Contains(line, "bucket="+bucket+" ") && strings.Contains(line, "key="+key+" ")
		for _, word := range words {
			named = named && strings.Contains(line, word)
		}
		if named {
			return
		}
	}
	s.Errorf("the log says %q, want an error that names %s of %s, why, and %q", s.log.String(), key, bucket, words)
}

func (s *groupScene) removesNewest(bucket, key string) {
	s.Helper()
	newest, err := s.js.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
	if err != nil {
		s.Fatal(err)
	}
	if err := s.js.DeleteMsg("KV_"+bucket, newest.Sequence); err != nil {
		s.Fatal(err)
	}
}

func TestAStopThatLastsTooLongIsGivenUp(t *testing.T) {
	r := start(t)
	at := time.UnixMilli(1_798_000_000_000).UTC()
	place := rolelease.Place{Number: 7, At: at}
	stop := roles.Group{
		Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: at, LeasesLostAt: at, Number: 3, Goal: roles.GroupService, Read: []uint64{9}, Place: place,
	}
	back := roles.Group{Side: roles.GroupListener, LeasesLostAt: at, Number: 4, Place: place}
	opened := roles.Group{Side: roles.GroupService, StartedAt: at, LeasesLostAt: at, Number: 4, Goal: roles.GroupService, Place: place}
	for what, row := range map[string]struct {
		number uint64
		known  time.Duration
		want   roles.Group
	}{
		"its second is not over":    {3, time.Second - 1, stop},
		"its second is over":        {3, time.Second, back},
		"it has another number now": {2, time.Minute, stop},
	} {
		t.Run(what, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(stop)
			s.opens()
			if err := s.stores.GiveUpStop(testwait.Context(t), contracts.CutoffSmall, row.number, row.known); err != nil {
				t.Fatal(err)
			}
			s.holdBoth(what, bus.RoleGroupSmall, text(t, bus.RoleGroupSmall, row.want))
			s.holdBoth(what, bus.RoleGroupRest, text(t, bus.RoleGroupRest, stop))
		})
	}
	t.Run("the mover opens the other side first", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(stop)
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+firstBucket+"."+bus.RoleGroupSmall)
		held, late := make(chan struct{}), make(chan error, 1)
		relay.HoldNext(held)
		if err := s.tries(relay.URL()); err != nil {
			t.Fatal(err)
		}
		ctx := testwait.Context(t)
		go func() { late <- s.stores.GiveUpStop(ctx, contracts.CutoffSmall, 3, time.Second) }()
		testwait.Eventually(t, "the write that gives the stop up to be under way", func() bool { return relay.Sent() == 1 })
		s.writes(firstBucket, bus.RoleGroupSmall, opened)
		close(held)
		if err := testwait.Receive(t, "the answer to the late write", late); err != nil {
			t.Errorf("another writer was first, and the service hears %v", err)
		}
		for bucket, want := range map[string]roles.Group{firstBucket: opened, copyBucket: stop} {
			if got := s.stored(bucket, bus.RoleGroupSmall); got != text(t, bus.RoleGroupSmall, want) {
				t.Errorf("bucket %s holds %s, want %+v", bucket, got, want)
			}
		}
	})
	t.Run("the first store has lost the record", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(stop)
		s.deletes(firstBucket, bus.RoleGroupSmall)
		s.opens()
		if err := s.stores.GiveUpStop(testwait.Context(t), contracts.CutoffSmall, 3, time.Minute); err != nil {
			t.Error(err)
		}
		for bucket, want := range map[string]string{firstBucket: "", copyBucket: text(t, bus.RoleGroupSmall, stop)} {
			if got := s.stored(bucket, bus.RoleGroupSmall); got != want {
				t.Errorf("bucket %s holds %q, want %q", bucket, got, want)
			}
		}
	})
	t.Run("the first store is gone", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(stop)
		s.opens()
		rolestoretest.Delete(t, r.conn, groupsStream)
		defer rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[groupsStream])
		if err := s.stores.GiveUpStop(testwait.Context(t), contracts.CutoffSmall, 3, time.Minute); err != nil {
			t.Error(err)
		}
		if got := s.stored(copyBucket, bus.RoleGroupSmall); got != text(t, bus.RoleGroupSmall, stop) {
			t.Errorf("the second store holds %s, want the stop", got)
		}
	})
}

func TestTheStartTimeOfADeadMoveLeavesBothRecords(t *testing.T) {
	r := start(t)
	at := time.UnixMilli(1_798_000_000_000).UTC()
	began := func(ago time.Duration) roles.Group {
		return roles.Group{
			Side: roles.GroupService, StartedAt: time.Now().Add(-ago).UTC().Truncate(time.Millisecond), LeasesLostAt: at, RestoredAt: at,
			Number: 3, Goal: roles.GroupListener, Place: rolelease.Place{Number: 7, At: at},
		}
	}
	dead, young, opened := began(61*time.Minute), began(59*time.Minute), began(61*time.Minute)
	opened.Goal = opened.Side
	ended := dead
	ended.StartedAt, ended.Goal, ended.Number = time.Time{}, "", 4
	for what, row := range map[string]struct{ move, want roles.Group }{
		"it began more than an hour ago":   {dead, ended},
		"it began less than an hour ago":   {young, young},
		"it has opened its goal and waits": {opened, opened},
	} {
		t.Run(what, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(row.move)
			s.opens()
			if err := s.stores.EndDeadMove(testwait.Context(t), contracts.CutoffSmall); err != nil {
				t.Fatal(err)
			}
			s.holdBoth(what, bus.RoleGroupSmall, text(t, bus.RoleGroupSmall, row.want))
			s.holdBoth(what, bus.RoleGroupRest, text(t, bus.RoleGroupRest, row.move))
		})
	}
	t.Run("the first store has lost the record", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(dead)
		s.deletes(firstBucket, bus.RoleGroupSmall)
		s.opens()
		if err := s.stores.EndDeadMove(testwait.Context(t), contracts.CutoffSmall); err != nil {
			t.Error(err)
		}
		for bucket, want := range map[string]string{firstBucket: "", copyBucket: text(t, bus.RoleGroupSmall, dead)} {
			if got := s.stored(bucket, bus.RoleGroupSmall); got != want {
				t.Errorf("bucket %s holds %q, want %q", bucket, got, want)
			}
		}
	})
}

func onService(number uint64) roles.Group {
	return roles.Group{Side: roles.GroupService, Number: number}
}

func onListener(number uint64) roles.Group {
	return roles.Group{Side: roles.GroupListener, Number: number}
}

func text(t *testing.T, key string, record roles.Group) string {
	t.Helper()
	value, err := roles.EncodeGroup(key, record)
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func TestTheGroupsWithTwoStores(t *testing.T) {
	r := start(t)
	t.Run("one store loses a record", func(t *testing.T) { oneStoreLosesARecord(t, r) })
	t.Run("both stores lose a record", func(t *testing.T) { bothStoresLoseARecord(t, r) })
	t.Run("no store has a good record", func(t *testing.T) { noGoodRecordIsLeft(t, r) })
	t.Run("no record was written", func(t *testing.T) { noRecordWasWritten(t, r) })
	t.Run("the newest record is lost", func(t *testing.T) { newestRecordIsLost(t, r) })
	t.Run("the rest alone stops", func(t *testing.T) { theRestAloneStops(t, r) })
	t.Run("a refused record is explained", func(t *testing.T) { aRefusedRecordIsExplained(t, r) })
	t.Run("a spoiled value lies over the newest record", func(t *testing.T) { newestRecordIsCovered(t, r) })
	t.Run("the stores hold two records", func(t *testing.T) { storesHoldTwoRecords(t, r) })
	t.Run("the minute pass", func(t *testing.T) { passCopiesAsItIs(t, r) })
	t.Run("nobody may serve", func(t *testing.T) { nobodyMayServe(t, r) })
	t.Run("a store is away", func(t *testing.T) { oneStoreIsAway(t, r) })
	t.Run("a store gives no answer", func(t *testing.T) { oneStoreIsSilent(t, r) })
	t.Run("a spoiled value lies over a record", func(t *testing.T) { recordIsCovered(t, r) })
	t.Run("a spoiled value lies over a record that nobody may follow", func(t *testing.T) { coveredRecordIsLeftAlone(t, r) })
	t.Run("a lower number lies over a higher one", func(t *testing.T) { lowerNumberLiesOver(t, r) })
	t.Run("a store has the wrong settings", func(t *testing.T) { oneStoreIsUnfit(t, r) })
	t.Run("the records are not written yet", func(t *testing.T) { recordsAreUnwritten(t, r) })
}

func oneStoreLosesARecord(t *testing.T, r *rig) {
	for damage, does := range map[string]func(s *groupScene, bucket, key string){
		"is deleted": func(s *groupScene, bucket, key string) { s.deletes(bucket, key) },
		"is spoiled in all kept values": func(s *groupScene, bucket, key string) {
			for range rolestore.KeptValues {
				s.spoil(s.T, "KV_"+bucket, key, "an error")
			}
		},
		"is served older": func(s *groupScene, bucket, key string) { s.removesNewest(bucket, key) },
		"is served older under a spoiled value": func(s *groupScene, bucket, key string) {
			s.removesNewest(bucket, key)
			s.spoil(s.T, "KV_"+bucket, key, "an error")
		},
		"is no whole record": func(s *groupScene, bucket, key string) {
			s.put(s.T, bucket, key, []byte(`{"v":1,"side":"listener"}`))
		},
		"has no number": func(s *groupScene, bucket, key string) { s.put(s.T, bucket, key, []byte(noNumber)) },
	} {
		for _, bucket := range bothBuckets {
			for _, key := range bothGroups {
				t.Run(key+" of "+bucket+" "+damage, func(t *testing.T) {
					s := newGroupScene(t, r)
					s.writesBoth(onListener(1))
					s.writesBoth(onService(2))
					s.opens()
					s.reads("at first", roleservice.SideService, roleservice.SideService, false)
					does(s, bucket, key)
					s.reads("then", roleservice.SideService, roleservice.SideService, true)
					s.logged(bucket, key)
					s.passes("after it", false)
					s.waitsForAPerson("after the pass", key, false)
					s.holdBoth("after the pass", key, text(t, key, onService(2)))
				})
			}
		}
	}
}

func bothStoresLoseARecord(t *testing.T, r *rig) {
	for name, forget := range map[string]bool{"in a process that has read them": false, "in a process that has read nothing": true} {
		for _, key := range bothGroups {
			t.Run(key+" "+name, func(t *testing.T) {
				s := newGroupScene(t, r)
				s.writesBoth(onService(1))
				s.opens()
				s.reads("at first", roleservice.SideService, roleservice.SideService, false)
				for _, bucket := range bothBuckets {
					s.deletes(bucket, key)
				}
				if forget {
					s.seen = rolestore.NewSeen(time.Now)
					s.opens()
				}
				small := roleservice.SideService
				if key == bus.RoleGroupSmall {
					small = roleservice.SideMissing
				}
				s.reads("then", small, roleservice.SideMissing, true)
				s.logged(firstBucket, key)
				s.logged(copyBucket, key)
				s.passesInVain("then")
				s.waitsForAPerson("after the pass", key, true)
				s.writesAgain(key, roles.GroupService, 0)
				s.reads("in the end", roleservice.SideService, roleservice.SideService, false)
			})
		}
	}
}

func noGoodRecordIsLeft(t *testing.T, r *rig) {
	for _, key := range bothGroups {
		for name, does := range map[string]func(s *groupScene, bucket string){
			"each record is spoiled": func(s *groupScene, bucket string) {
				for range rolestore.KeptValues {
					s.spoil(s.T, "KV_"+bucket, key, "an error")
				}
			},
			"no record has a number": func(s *groupScene, bucket string) {
				for range rolestore.KeptValues {
					s.put(s.T, bucket, key, []byte(noNumber))
				}
			},
		} {
			t.Run(key+", "+name, func(t *testing.T) {
				s := newGroupScene(t, r)
				s.writesBoth(onService(1))
				for _, bucket := range bothBuckets {
					does(s, bucket)
				}
				s.opens()
				if got, err := s.stores.Groups.Read(testwait.Context(t)); err == nil {
					t.Errorf("the groups are %+v, want an error", got)
				}
				s.alarms("then", true)
				s.logged(firstBucket, key, "stop=unread")
				s.logged(copyBucket, key, "stop=unread")
				s.passesInVain("then")
				s.waitsForAPerson("after the pass", key, true)
				s.writesAgain(key, roles.GroupListener, 0)
				small, rest := roleservice.SideListener, roleservice.SideService
				if key == bus.RoleGroupRest {
					small, rest = rest, small
				}
				s.reads("in the end", small, rest, false)
			})
		}
	}
}

func noRecordWasWritten(t *testing.T, r *rig) {
	s := newGroupScene(t, r)
	s.opens()
	s.reads("with two empty stores", roleservice.SideMissing, roleservice.SideMissing, true)
	for _, bucket := range bothBuckets {
		for _, key := range bothGroups {
			s.logged(bucket, key, "stop=missing", "remembered=0")
		}
	}
	rolestoretest.Delete(t, r.conn, groupsStream)
	rolestoretest.Make(t, r.cluster, r.conn, unwritten())
	s.log = new(logtest.Buffer)
	stores, end, err := rolestore.Open(testwait.Context(t), s.client(t, r.cluster.URL()), s.calls, s.seen, s.signals, slog.New(slog.NewTextHandler(s.log, nil)))
	if err == nil {
		end()
		t.Fatalf("the service opens %+v while somebody installs the first store", stores)
	}
	if got, err := s.stores.Groups.Read(testwait.Context(t)); !errors.Is(err, rolestore.ErrGroupsUnwritten) {
		t.Errorf("a service that runs reads %+v (%v), want that the first store is not written yet", got, err)
	}
	s.alarms("while somebody installs the first store", false)
	s.put(t, copyBucket, bus.RoleGroupRest, []byte(laterRelease))
	if got, err := s.stores.Groups.Read(testwait.Context(t)); !errors.Is(err, rolestore.ErrGroupsUnwritten) {
		t.Errorf("with a record of a later release in the copy it reads %+v (%v), want that the first store is not written yet", got, err)
	}
	s.alarms("with a record of a later release in the copy", true)
	s.deletes(copyBucket, bus.RoleGroupRest)
	for _, key := range bothGroups {
		s.writes(firstBucket, key, onListener(1))
	}
	r.marksWritten(t)
	s.reads("with the first two records", roleservice.SideListener, roleservice.SideListener, true)
	r.lose(t, groupsStream)
}

func theRestAloneStops(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	t.Run("a lower number lies over the newest record, and a spoiled value over both", func(t *testing.T) {
		s := newGroupScene(t, r)
		for _, group := range bothGroups {
			s.writes(firstBucket, group, onService(8))
		}
		s.writes(firstBucket, key, onListener(7))
		s.spoil(t, groupsStream, key, "an error")
		s.opens()
		s.reads("at first", roleservice.SideService, roleservice.SideMissing, true)
		s.logged(firstBucket, key, "stop=older", "number=7", "remembered=8")
	})
	t.Run("the record is deleted in the middle of a read that gave it", func(t *testing.T) {
		s := newGroupScene(t, r)
		for _, group := range bothGroups {
			s.writes(firstBucket, group, onService(8))
		}
		s.spoil(t, groupsStream, key, "an error")
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+groupsStream)
		if err := s.tries(relay.URL()); err != nil {
			t.Fatal(err)
		}
		relay.PassThenDrop(3, 1)
		type found struct {
			roleservice.Groups
			err error
		}
		reads := make(chan found, 1)
		go func() {
			got, err := s.stores.Groups.Read(testwait.Context(t))
			reads <- found{got, err}
		}()
		testwait.Until(t, "the read to wait for the value after the record", func() (int, bool) { return relay.Sent(), relay.Sent() > 3 })
		s.deletes(firstBucket, key)
		if got := testwait.Receive(t, "the end of the read", reads); got.err != nil || got.Small.Side != roleservice.SideService || got.Rest.Side != roleservice.SideMissing {
			t.Errorf("the groups are %+v (%v), want the small one at the service and nobody for the rest", got.Groups, got.err)
		}
		s.logged(firstBucket, key, "stop=older", "number=0", "remembered=8", "it has no record")
		if text := string(s.registry.Text(unreadableRecords)); !strings.Contains(text, unreadableRecords+" 0\n") {
			t.Errorf("the signal says %q, want that an empty store adds nothing", text)
		}
	})
}

func aRefusedRecordIsExplained(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	byHand := strings.Replace(text(t, key, onService(9)), `"number":9`, `"number":0`, 1)
	if !strings.Contains(byHand, `"number":0`) {
		t.Fatalf("UNKNOWN: the record %s still has its number", byHand)
	}
	for over, good := range map[string]bool{"a good one": true, "nothing": false} {
		t.Run("over "+over, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onService(1))
			if !good {
				s.deletes(firstBucket, key)
			}
			for range 2 {
				s.put(t, firstBucket, key, []byte(byHand))
			}
			s.opens()
			s.reads("then", roleservice.SideService, roleservice.SideService, true)
			s.logged(firstBucket, key, "it has no number")
		})
	}
}

func newestRecordIsLost(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	for i, bucket := range bothBuckets {
		t.Run("it was in "+bucket+" alone", func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(1))
			s.writes(bucket, key, onService(2))
			s.opens()
			s.reads("at first", roleservice.SideListener, roleservice.SideService, true)
			s.deletes(bucket, key)
			s.opens()
			s.reads("over the next connection", roleservice.SideListener, roleservice.SideMissing, true)
			s.logged(bucket, key, "stop=older", "remembered=2", "it has no record")
			s.logged(bothBuckets[1-i], key, "number=1", "remembered=2")
			s.passesInVain("then")
			s.waitsForAPerson("after the pass", key, true)
			if text := string(s.registry.Text(unreadableRecords)); strings.Contains(text, unreadableRecords+" 0\n") {
				t.Errorf("the signal says %q, want that it counted the older records", text)
			}
			s.writes(firstBucket, key, onListener(3))
			if got := s.reads("with a higher number", roleservice.SideListener, roleservice.SideListener, true); got.Small.Number != 1 || got.Rest.Number != 3 {
				t.Errorf("the groups have the numbers %d and %d, want 1 and 3", got.Small.Number, got.Rest.Number)
			}
			s.passes("with a higher number", false)
			s.holdBoth("with a higher number", key, text(t, key, onListener(3)))
		})
	}
}

const (
	noNumber     = `{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null}`
	unknownField = `{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null,"number":9,"note":"x"}`
	laterRelease = `{"v":3,"side":"listener"}`
)

func newestRecordIsCovered(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	for over, covers := range map[string]func(s *groupScene, bucket string){
		"an answer of the server":        func(s *groupScene, bucket string) { s.spoil(s.T, "KV_"+bucket, key, "an error") },
		"a record without a number":      func(s *groupScene, bucket string) { s.put(s.T, bucket, key, []byte(noNumber)) },
		"a record with an unknown field": func(s *groupScene, bucket string) { s.put(s.T, bucket, key, []byte(unknownField)) },
	} {
		for where, buckets := range map[string][]string{firstBucket: {firstBucket}, copyBucket: {copyBucket}, "both stores": bothBuckets} {
			t.Run(over+", in "+where, func(t *testing.T) {
				s := newGroupScene(t, r)
				s.writesBoth(onListener(7))
				for _, bucket := range buckets {
					s.writes(bucket, key, onService(8))
					covers(s, bucket)
				}
				s.opens()
				s.reads("in a process that starts then", roleservice.SideListener, roleservice.SideService, true)
				for _, bucket := range buckets {
					s.logged(bucket, key, "number=8", "a value that is no record lies over the last good one")
				}
				s.passes("after it", false)
				s.holdBoth("after the pass", key, text(t, key, onService(8)))
			})
		}
	}
}

func storesHoldTwoRecords(t *testing.T, r *rig) {
	noted := time.Now().Add(-time.Hour).Truncate(time.Millisecond).UTC()
	move := roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: noted, Number: 2}
	after := roles.Group{Side: roles.GroupService, LeasesLostAt: noted, RestoredAt: noted.Add(time.Minute), Number: 2}
	for name, c := range map[string]struct {
		first, second, want roles.Group
		side                roleservice.Side
	}{
		"the later one begins a move, in the first store alone":       {move, onListener(1), move, roleservice.SideMoving},
		"the later one notes a loss and a restore, in the copy alone": {onListener(1), after, after, roleservice.SideService},
	} {
		t.Run(name, func(t *testing.T) {
			const key = bus.RoleGroupRest
			s := newGroupScene(t, r)
			s.writesBoth(onListener(1))
			s.writes(firstBucket, key, c.first)
			s.writes(copyBucket, key, c.second)
			s.opens()
			if got := s.reads("then", roleservice.SideListener, c.side, true); !got.Rest.LeasesLostAt.Equal(c.want.LeasesLostAt) || !got.Rest.RestoredAt.Equal(c.want.RestoredAt) {
				t.Errorf("the times are those of %+v, want those of %+v", got.Rest, c.want)
			}
			s.passes("then", false)
			s.holdBoth("after the pass", key, text(t, key, c.want))
			s.passesInVain("a minute later")
		})
	}
}

func passCopiesAsItIs(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	t.Run("a text that is spelled otherwise", func(t *testing.T) {
		for _, bucket := range bothBuckets {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(1))
			var spaced bytes.Buffer
			if err := json.Indent(&spaced, []byte(text(t, key, onService(2))), "", " "); err != nil {
				t.Fatal(err)
			}
			s.put(t, bucket, key, spaced.Bytes())
			s.opens()
			s.passes("after it", false)
			s.holdBoth("after the pass", key, spaced.String())
		}
	})
	t.Run("over a store whose records are spoiled while the pass reads them", func(t *testing.T) {
		for _, bucket := range bothBuckets {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(7))
			s.writesBoth(onService(8))
			s.spoil(t, "KV_"+bucket, key, "an error")
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET.KV_"+bucket)
			if err := s.tries(relay.URL()); err != nil {
				t.Fatal(err)
			}
			const untilNumber8 = 4
			relay.PassThenDrop(untilNumber8, 1000)
			passed := make(chan error, 1)
			go func() { passed <- s.stores.Groups.MakeWhole(testwait.Context(t)) }()
			testwait.Until(t, "the read to be cut off after number 8", func() (int, bool) { return relay.Sent(), relay.Sent() > untilNumber8 })
			for range rolestore.KeptValues {
				s.spoil(t, "KV_"+bucket, key, "an error")
			}
			relay.Arm(0)
			if err := testwait.Receive(t, "the end of the pass", passed); err != nil {
				t.Error(err)
			}
			s.holdBoth("after the pass", key, text(t, key, onService(8)))
		}
	})
	t.Run("with a clock that is an hour ahead", func(t *testing.T) {
		s := newGroupScene(t, r)
		ahead := func() time.Time { return time.Now().Add(time.Hour) }
		s.seen = rolestore.NewSeen(ahead)
		s.writesBoth(onListener(4))
		s.writes(firstBucket, key, onService(5))
		s.opens()
		stores := storetest.NewWorldOn(ahead).Stores()
		stores.Groups = s.stores.Groups
		if err := roleservice.New(stores, roleservice.Options{Now: ahead, Logger: slog.New(slog.DiscardHandler), Signals: s.signals}).Pass(testwait.Context(t)); err == nil {
			t.Error("a pass with a wrong clock is whole")
		}
		s.holdBoth("after the pass", key, text(t, key, onService(5)))
	})
	t.Run("while nobody can read the other group", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(onService(1))
		s.writes(firstBucket, key, onService(2))
		for _, bucket := range bothBuckets {
			for range rolestore.KeptValues {
				s.spoil(t, "KV_"+bucket, bus.RoleGroupSmall, "an error")
			}
		}
		s.opens()
		if err := s.engine.Pass(testwait.Context(t)); err == nil {
			t.Error("a pass is whole although nobody can say who serves the small group")
		}
		s.holdBoth("after the pass", key, text(t, key, onService(2)))
	})
	t.Run("and another write comes first", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(onListener(4))
		s.writes(firstBucket, key, onService(5))
		operators := onListener(6)
		relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+copyBucket+"."+key, func(data []byte) ([]byte, error) {
			if s.stored(copyBucket, key) != text(t, key, operators) {
				s.writes(copyBucket, key, operators)
			}
			return data, nil
		})
		if err := s.tries(relay.URL()); err != nil {
			t.Fatal(err)
		}
		if err := s.stores.Groups.MakeWhole(testwait.Context(t)); err != nil {
			t.Errorf("a write that comes second is an error: %v", err)
		}
		if first, second := s.stored(firstBucket, key), s.stored(copyBucket, key); first != text(t, key, onService(5)) || second != text(t, key, operators) {
			t.Errorf("the first store holds %s and the copy %s, want the copy as the other writer left it", first, second)
		}
	})
}

func nobodyMayServe(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	started, restored := onService(3), onService(3)
	started.StartedAt = time.Now().Truncate(time.Millisecond)
	restored.RestoredAt = started.StartedAt
	for name, c := range map[string]struct {
		first, second string
		later         bool
	}{
		"two sides under one number":                 {first: text(t, key, onService(3)), second: text(t, key, onListener(3))},
		"one side under one number with two stories": {first: text(t, key, onService(3)), second: text(t, key, restored)},
		"a move began under one number":              {first: text(t, key, started), second: text(t, key, onService(3))},
		"a later release wrote the first store":      {first: laterRelease, second: text(t, key, onService(3)), later: true},
		"a later release wrote the copy":             {first: text(t, key, onService(3)), second: `{"v":3,"side":"listener","what":"else"}`, later: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onService(1))
			s.put(t, firstBucket, key, []byte(c.first))
			s.put(t, copyBucket, key, []byte(c.second))
			s.opens()
			s.reads("then", roleservice.SideService, roleservice.SideMissing, true)
			s.logged(firstBucket, key)
			s.logged(copyBucket, key)
			s.passesInVain("then")
			s.waitsForAPerson("after the pass", key, !c.later)
		})
	}
}

func oneStoreIsAway(t *testing.T, r *rig) {
	for _, bucket := range bothBuckets {
		stream := "KV_" + bucket
		t.Run("the service starts without "+stream, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onService(1))
			rolestoretest.Delete(t, r.conn, stream)
			s.opens()
			s.reads("at first", roleservice.SideService, roleservice.SideService, true)
			for _, key := range bothGroups {
				s.logged(bucket, key)
			}
			s.passes("while it is away", true)
			if _, err := r.js.StreamInfo(stream); !errors.Is(err, nats.ErrStreamNotFound) {
				t.Errorf("the service made %s (%v)", stream, err)
			}
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
			s.reads("once it is there again and empty", roleservice.SideService, roleservice.SideService, true)
			if text := string(s.registry.Text(unreadableRecords)); !strings.Contains(text, unreadableRecords+" 0\n") {
				t.Errorf("the signal says %q, want that an empty store adds nothing", text)
			}
			for _, key := range bothGroups {
				s.logged(bucket, key, "it has no record")
			}
			s.passes("once it is there again", false)
			for _, key := range bothGroups {
				s.holdBoth("after the pass", key, text(t, key, onService(1)))
			}
		})
		t.Run(stream+" is made again under a service that runs", func(t *testing.T) {
			s := newGroupScene(t, r)
			for number := range uint64(4) {
				s.writesBoth(onService(number + 1))
			}
			s.opens()
			s.reads("at first", roleservice.SideService, roleservice.SideService, false)
			r.lose(t, stream)
			if got := s.reads("while it is empty", roleservice.SideService, roleservice.SideService, true); got.Small.Number != 4 || got.Rest.Number != 4 {
				t.Errorf("the groups are %+v, want the number 4 for both", got)
			}
			s.passes("while it is empty", false)
			for _, key := range bothGroups {
				s.holdBoth("after the pass", key, text(t, key, onService(4)))
			}
		})
	}
	t.Run("the service does not start without both", func(t *testing.T) {
		s := newGroupScene(t, r)
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Delete(t, r.conn, stream)
		}
		err := s.tries(r.cluster.URL())
		if err == nil || !strings.Contains(err.Error(), firstBucket) || !strings.Contains(err.Error(), copyBucket) {
			t.Errorf("Open says %v, want an error that names both buckets", err)
		}
		for _, stream := range []string{groupsStream, copyStream} {
			if info, err := r.js.StreamInfo(stream); err == nil {
				t.Errorf("Open made %s", info.Config.Name)
			}
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
		}
	})
}

func oneStoreIsSilent(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	failing := testnats.AnswerStoreFailure(t, r.conn)
	for i, silent := range bothBuckets {
		other := bothBuckets[1-i]
		for name, c := range map[string]struct {
			its, others uint64
			remembers   bool
		}{
			"and has the higher number":                        {its: 2, others: 1},
			"and has the higher number, which was read before": {its: 2, others: 1, remembers: true},
			"and has the only record":                          {its: 2},
			"and has the only record, which was read before":   {its: 2, remembers: true},
			"and has the lower number":                         {its: 1, others: 2},
			"and has no record":                                {others: 2},
		} {
			t.Run(silent+" "+name, func(t *testing.T) {
				s := newGroupScene(t, r)
				s.writesBoth(onListener(1))
				for bucket, number := range map[string]uint64{silent: c.its, other: c.others} {
					switch number {
					case 0:
						s.deletes(bucket, key)
					case 2:
						s.writes(bucket, key, onService(2))
					}
				}
				relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO.KV_"+silent)
				if err := s.tries(relay.URL()); err != nil {
					t.Fatal(err)
				}
				if c.remembers {
					s.reads("before it is silent", roleservice.SideListener, roleservice.SideService, true)
				}
				relay.Misdirect(0, 1000, failing)
				s.passesInVain("while it fails after it gave its record")
				s.waitsForAPerson("while it fails", key, false)
				relay.Arm(0)
				s.passes("once it answers", false)
				s.holdBoth("once it answers", key, text(t, key, onService(2)))
			})
		}
		t.Run(silent+" from the first question on", func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(1))
			s.writes(silent, key, onService(2))
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET.KV_"+silent)
			if err := s.tries(relay.URL()); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				relay.Arm(1000)
			} else {
				relay.Misdirect(0, 1000, failing)
			}
			s.passesInVain("while it is silent")
			relay.Arm(0)
			s.passes("once it answers", false)
			s.holdBoth("once it answers", key, text(t, key, onService(2)))
		})
	}
}

func recordIsCovered(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	failing := testnats.AnswerStoreFailure(t, r.conn)
	for i, bucket := range bothBuckets {
		other := bothBuckets[1-i]
		for name, c := range map[string]struct {
			own, others, want string
			under, over       string
			side              roleservice.Side
			missing, silent   bool
			lost              bool
		}{
			"and both stores have that record":          {own: text(t, key, onService(8)), others: text(t, key, onService(8)), lost: i == 0, side: roleservice.SideService},
			"and over another one under its number":     {under: text(t, key, onListener(8)), own: text(t, key, onService(8)), others: text(t, key, onService(8)), side: roleservice.SideService},
			"and the other store has an earlier one":    {own: text(t, key, onService(8)), others: text(t, key, onListener(7)), side: roleservice.SideService},
			"and the other store has a later one":       {own: text(t, key, onListener(7)), others: text(t, key, onService(8)), want: text(t, key, onService(8)), side: roleservice.SideService},
			"and the other store is missing":            {own: text(t, key, onService(8)), missing: true, side: roleservice.SideService},
			"and the other store gives no answer":       {own: text(t, key, onService(8)), others: text(t, key, onService(8)), silent: true, side: roleservice.SideService},
			"and a later release wrote that record":     {own: laterRelease, others: text(t, key, onService(8)), side: roleservice.SideMissing},
			"of a later release, which has no number":   {own: laterRelease, over: noNumber, others: text(t, key, onService(8)), side: roleservice.SideMissing},
			"and both stores have two under one number": {own: text(t, key, onService(8)), others: text(t, key, onListener(8)), side: roleservice.SideMissing},
		} {
			t.Run(name+", in "+bucket, func(t *testing.T) {
				s := newGroupScene(t, r)
				s.writesBoth(onService(6))
				s.put(t, other, key, []byte(c.others))
				if c.under != "" {
					s.put(t, bucket, key, []byte(c.under))
				}
				s.put(t, bucket, key, []byte(c.own))
				if c.over != "" {
					s.put(t, bucket, key, []byte(c.over))
				} else {
					s.spoil(t, "KV_"+bucket, key, "an error")
				}
				if c.missing {
					rolestoretest.Delete(t, r.conn, "KV_"+other)
					t.Cleanup(func() { rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()["KV_"+other]) })
				}
				puts := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+bucket+"."+key)
				others := testnats.StartUnansweredRelayOn(t, puts.URL(), "$JS.API.STREAM.INFO.KV_"+other)
				if err := s.tries(others.URL()); err != nil {
					t.Fatal(err)
				}
				if c.silent {
					others.Misdirect(0, 1000, failing)
				}
				s.reads("under the spoiled value", roleservice.SideService, c.side, true)
				s.logged(bucket, key)
				if c.lost {
					spoiled := s.stored(bucket, key)
					puts.Arm(1000)
					if err := s.stores.Groups.MakeWhole(testwait.Context(t)); err == nil {
						t.Error("a pass whose write gets no answer is whole")
					}
					puts.Arm(0)
					if got := s.stored(bucket, key); got != spoiled {
						t.Fatalf("%s holds %q after a write that did not come there", bucket, got)
					}
					s.reads("after a write without an answer", roleservice.SideService, c.side, true)
				}
				if err := s.stores.Groups.MakeWhole(testwait.Context(t)); err != nil {
					t.Error(err)
				}
				if got, want := s.stored(bucket, key), cmp.Or(c.want, c.own); got != want {
					t.Errorf("after the pass %s holds %q, want %q", bucket, got, want)
				}
				const replaced = "envoy_role_service_foreign_messages_total"
				if text := string(s.registry.Text(replaced)); !strings.Contains(text, replaced+" 1\n") {
					t.Errorf("the signal says %q, want the one replaced value", text)
				}
				s.reads("after the pass", roleservice.SideService, c.side, c.missing || c.silent || c.side == roleservice.SideMissing)
				s.passesInVain("a minute later")
			})
		}
	}
}

func lowerNumberLiesOver(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	for i, bucket := range bothBuckets {
		other := bothBuckets[1-i]
		scene := func(t *testing.T, others roles.Group) *groupScene {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(6))
			s.writes(bucket, key, onService(8))
			s.writes(bucket, key, onListener(7))
			s.writes(other, key, others)
			s.spoil(t, "KV_"+bucket, key, "an error")
			s.opens()
			return s
		}
		t.Run("in "+bucket+", and the other store has the higher one", func(t *testing.T) {
			s := scene(t, onService(8))
			s.reads("then", roleservice.SideListener, roleservice.SideService, true)
			s.passes("after it", false)
			s.holdBoth("after the pass", key, text(t, key, onService(8)))
		})
		t.Run("in "+bucket+", and the other store has the lower one too", func(t *testing.T) {
			s := scene(t, onListener(7))
			if got, err := s.stores.Groups.Read(testwait.Context(t)); err == nil {
				t.Errorf("the groups are %+v, want an error", got)
			}
			s.passesInVain("then")
			s.waitsForAPerson("after the pass", key, true)
			s.writesAgain(key, roles.GroupService, 0)
			s.reads("in the end", roleservice.SideListener, roleservice.SideService, false)
		})
	}
}

func coveredRecordIsLeftAlone(t *testing.T, r *rig) {
	const key = bus.RoleGroupSmall
	failing := testnats.AnswerStoreFailure(t, r.conn)
	for i, bucket := range bothBuckets {
		other := bothBuckets[1-i]
		t.Run("since the process has read a higher number, in "+bucket, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(7))
			s.writes(bucket, key, onService(8))
			s.opens()
			s.reads("at first", roleservice.SideService, roleservice.SideListener, true)
			s.removesNewest(bucket, key)
			s.spoil(t, "KV_"+bucket, key, "an error")
			s.reads("with the older record under a spoiled one", roleservice.SideMissing, roleservice.SideMissing, true)
			s.passesInVain("with the older record under a spoiled one")
			s.waitsForAPerson("then", key, true)
			s.logged(bucket, key, "stop=older", "remembered=8")
			rolestoretest.Delete(t, r.conn, "KV_"+other)
			s.passesInVain("and without the other store")
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()["KV_"+other])
		})
		t.Run("since a later one is listed and cannot be read, in "+bucket, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(5))
			s.writes(bucket, key, onListener(6))
			s.writes(bucket, key, onService(7))
			s.spoil(t, "KV_"+bucket, key, "an error")
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET.KV_"+bucket)
			if err := s.tries(relay.URL()); err != nil {
				t.Fatal(err)
			}
			relay.Misdirect(2, 1000, failing)
			s.passesInVain("while the leader does not return it")
			relay.Arm(0)
			s.passes("once it does", false)
			s.holdBoth("once it does", key, text(t, key, onService(7)))
		})
		t.Run("since another call has read a later one meanwhile, in "+bucket, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(7))
			s.spoil(t, "KV_"+bucket, key, "an error")
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO.KV_"+other)
			if err := s.tries(relay.URL()); err != nil {
				t.Fatal(err)
			}
			next := &groupScene{T: t, rig: r, seen: s.seen, signals: s.signals, registry: s.registry, log: s.log}
			next.opens()
			release := make(chan struct{})
			relay.HoldNext(release)
			passed := make(chan error, 1)
			go func() { passed <- s.stores.Groups.MakeWhole(testwait.Context(t)) }()
			testwait.Until(t, "the pass to have its records", func() (int, bool) { return relay.Sent(), relay.Sent() > 0 })
			s.writes(other, key, onService(8))
			next.reads("while the pass goes on", roleservice.SideService, roleservice.SideListener, true)
			before := s.written()
			close(release)
			if err := testwait.Receive(t, "the end of the pass", passed); err != nil {
				t.Error(err)
			}
			s.wroteNothing("with what it read before", "the pass", before)
			s.passes("at the next pass", false)
			s.holdBoth("after the next pass", key, text(t, key, onService(8)))
		})
	}
}

func oneStoreIsUnfit(t *testing.T, r *rig) {
	for _, stream := range []string{groupsStream, copyStream} {
		t.Run(stream, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onService(1))
			s.opens()
			config := rolestoretest.Configs()[stream]
			config.MaxMsgsPerSubject = 1
			rolestoretest.Delete(t, r.conn, stream)
			rolestoretest.Make(t, r.cluster, r.conn, config)
			s.reads("then", roleservice.SideService, roleservice.SideService, true)
			s.passesInVain("then")
			r.lose(t, stream)
			s.passes("with the right settings", false)
			s.reads("with the right settings", roleservice.SideService, roleservice.SideService, false)
		})
	}
}

func unwritten() nats.StreamConfig {
	config := rolestoretest.Configs()[groupsStream]
	config.Metadata = map[string]string{topology.RoleGroupKeysMetadataKey: topology.RoleGroupKeysUnwritten}
	return config
}

func (r *rig) marksWritten(t *testing.T) {
	t.Helper()
	info, err := r.js.StreamInfo(groupsStream)
	if err != nil {
		t.Fatal(err)
	}
	delete(info.Config.Metadata, topology.RoleGroupKeysMetadataKey)
	testnats.UpdateStream(t, r.js, info.Config)
}

func recordsAreUnwritten(t *testing.T, r *rig) {
	for name, keeps := range map[string]int64{"": rolestore.KeptValues, "and another setting is wrong": 1} {
		t.Run(name, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onService(1))
			s.opens()
			rolestoretest.Delete(t, r.conn, groupsStream)
			config := unwritten()
			config.MaxMsgsPerSubject = keeps
			rolestoretest.Make(t, r.cluster, r.conn, config)
			wrong := onListener(9)
			wrong.LeasesLostAt = time.Now().Truncate(time.Millisecond)
			for _, key := range bothGroups {
				s.writes(firstBucket, key, wrong)
			}
			s.reads("under a service that runs", roleservice.SideService, roleservice.SideService, true)
			s.passesInVain("under a service that runs")
			next := &groupScene{T: t, rig: r, seen: s.seen, signals: s.signals, registry: s.registry, log: s.log}
			for _, word := range []string{topology.RoleGroupKeysMetadataKey, topology.RoleGroupKeysUnwritten, firstBucket} {
				if err := next.tries(r.cluster.URL()); err == nil || !strings.Contains(err.Error(), word) {
					t.Errorf("Open says %v, want an error that says %q", err, word)
				}
			}
			if keeps < rolestore.KeptValues {
				r.lose(t, groupsStream)
				return
			}
			for _, key := range bothGroups {
				s.writes(firstBucket, key, onService(1))
			}
			r.marksWritten(t)
			next.opens()
			next.reads("once the word is gone", roleservice.SideService, roleservice.SideService, false)
		})
	}
}

func TestTheFirstStoreOfTheGroupsDoesNotAnswer(t *testing.T) {
	r := start(t)
	failing := testnats.AnswerStoreFailure(t, r.conn)
	first := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+groupsStream)
	copied := testnats.StartUnansweredRelayOn(t, first.URL(), "$JS.API.STREAM.INFO."+copyStream)
	for _, row := range []struct {
		what   string
		before func(s *groupScene)
		starts bool
	}{
		{"is empty", func(*groupScene) {}, false},
		{"holds spoiled values alone", func(*groupScene) {
			for _, key := range bothGroups {
				r.spoil(t, copyStream, key, "an error")
			}
		}, false},
		{"does not answer either", func(s *groupScene) {
			s.writesBoth(onService(1))
			copied.Misdirect(0, 1000, failing)
		}, false},
		{"gives the record of one group", func(s *groupScene) { s.writes(copyBucket, bus.RoleGroupRest, onService(1)) }, true},
		{"gives a record of a later release", func(s *groupScene) { s.put(t, copyBucket, bus.RoleGroupRest, []byte(laterRelease)) }, true},
		{"is missing", func(*groupScene) { rolestoretest.Delete(t, r.conn, copyStream) }, false},
	} {
		s := newGroupScene(t, r)
		first.Misdirect(0, 1000, failing)
		copied.Arm(0)
		row.before(s)
		for _, try := range []string{"first", "second"} {
			if err := s.tries(copied.URL()); (err == nil) != row.starts || err != nil && !strings.Contains(err.Error(), firstBucket) {
				t.Errorf("the second store %s, and the %s try to open the stores ends with %v; want them open: %t", row.what, try, err, row.starts)
			}
		}
	}
	rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[copyStream])

	s := newGroupScene(t, r)
	s.writesBoth(onService(1))
	first.Arm(1000)
	if err := s.tries(first.URL()); err != nil {
		t.Fatalf("a new process does not start by the second store while the first one is silent: %v", err)
	}
	s.reads("by the second store", roleservice.SideService, roleservice.SideService, true)

	s = newGroupScene(t, r)
	for _, key := range bothGroups {
		s.writes(copyBucket, key, onService(9))
	}
	first.Misdirect(0, 1000, failing)
	if err := s.tries(first.URL()); err != nil {
		t.Fatal(err)
	}
	s.writes(copyBucket, bus.RoleGroupRest, onService(8))
	if got := s.engine.Claim(testwait.Context(t), agent("ses_1"), claim); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("a claim by a lower number than the one at the start hears %+v, want unavailable", got)
	}

	s = newProcess(t, r)
	s.opens()
	r.empty(t, copyStream)
	first.Misdirect(0, 1000, failing)
	if err := s.tries(first.URL()); err != nil {
		t.Errorf("a process that has found the first store written does not open its next connection: %v", err)
	}
}

// A record of every role takes 16 ms to decode, and each act reads it. A store that was restored can give another
// record under a revision that this process has read.
func TestARecordIsDecodedOnceForEachRevision(t *testing.T) {
	decode, key := rolestore.DecodeGroupIn(), bus.RoleGroupSmall
	named := func(role string) []byte {
		return []byte(text(t, key, roles.Group{Side: roles.GroupService, Number: 1, Roles: []string{role}}))
	}
	var last *string
	for _, row := range []struct {
		what     string
		revision uint64
		role     string
		anew     bool
	}{
		{"the first read", 1, "ACME.reviewer", true},
		{"the same revision", 1, "ACME.reviewer", false},
		{"a new revision", 2, "ACME.tester", true},
		{"the new revision again", 2, "ACME.tester", false},
		{"the same revision of a restored store", 2, "ACME.writer", true},
	} {
		got, err := decode(key, row.revision, named(row.role))
		if err != nil || len(got.Roles) != 1 || got.Roles[0] != row.role {
			t.Fatalf("%s gives %+v (%v), want the role %s", row.what, got, err, row.role)
		}
		if anew := &got.Roles[0] != last; anew != row.anew {
			t.Errorf("%s is decoded anew: %t, want %t", row.what, anew, row.anew)
		}
		last = &got.Roles[0]
	}
	for range 2 {
		if got, err := decode(key, 3, []byte(laterRelease)); !errors.Is(err, roles.ErrNewerGroup) || got.Side != "" {
			t.Errorf("a record of a later release gives %+v (%v), want that error alone", got, err)
		}
	}
}

func TestAFailedReadAfterAGoodOneIsAnError(t *testing.T) {
	r := start(t)
	first := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+groupsStream)
	both := testnats.StartUnansweredRelayOn(t, first.URL(), "$JS.API.STREAM.MSG.GET."+copyStream)
	first.Arm(0)
	both.Arm(0)
	s := newGroupScene(t, r)
	s.writesBoth(onService(1))
	if err := s.tries(both.URL()); err != nil {
		t.Fatal(err)
	}
	s.reads("while both stores answer", roleservice.SideService, roleservice.SideService, false)
	first.Arm(1000)
	both.Arm(1000)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
	defer cancel()
	if got, err := s.stores.Groups.Read(ctx); err == nil {
		t.Errorf("without an answer of a store the groups are %+v, want an error", got)
	}
}

type twoStores struct {
	*groupScene
	url    string
	relays [2][2]*testnats.UnansweredRelay
}

func newTwoStores(t *testing.T, r *rig) *twoStores {
	t.Helper()
	p := &twoStores{groupScene: newProcess(t, r), url: r.cluster.Servers[0].URL()}
	for i, bucket := range bothBuckets {
		for j, call := range []string{"INFO", "MSG.GET"} {
			p.relays[i][j] = testnats.StartUnansweredRelayOn(t, p.url, "$JS.API.STREAM."+call+".KV_"+bucket)
			p.url = p.relays[i][j].URL()
		}
	}
	return p
}

func (p *twoStores) hearsAlone(store int, failing string) {
	p.hearsBoth()
	for _, relay := range p.relays[1-store] {
		if failing == "" {
			relay.Arm(1000)
		} else {
			relay.Misdirect(0, 1000, failing)
		}
	}
}

func (p *twoStores) hearsBoth() {
	for _, store := range p.relays {
		for _, relay := range store {
			relay.Arm(0)
		}
	}
}

func (p *twoStores) claims(when, want string) {
	p.Helper()
	got := engineOn(p.stores, p.signals).Claim(testwait.Context(p.T), agent("ses_1"), claim)
	if got.Result != want {
		p.Errorf("%s: a claim hears %+v, want %s", when, got, want)
	}
}

func TestTwoProcessesReadTwoRecordsUnderOneNumber(t *testing.T) {
	const key = bus.RoleGroupRest
	r := start(t)
	failing := testnats.AnswerStoreFailure(t, r.conn)
	restored := onService(7)
	restored.RestoredAt = time.UnixMilli(1_798_000_000_000).UTC()
	for name, c := range map[string]struct {
		records [2]roles.Group
		sides   [2]roleservice.Side
		away    string
	}{
		"with two sides, while the other store gives no answer":                 {[2]roles.Group{onListener(7), onService(7)}, [2]roleservice.Side{roleservice.SideListener, roleservice.SideService}, ""},
		"with two sides, while the leader of the other store returns no record": {[2]roles.Group{onListener(7), onService(7)}, [2]roleservice.Side{roleservice.SideListener, roleservice.SideService}, failing},
		"with one side and two stories":                                         {[2]roles.Group{onService(7), restored}, [2]roleservice.Side{roleservice.SideService, roleservice.SideService}, failing},
	} {
		for next, hears := range map[string]func(p *twoStores, own int){
			"then both stores answer":            func(p *twoStores, _ int) { p.hearsBoth() },
			"then the other store alone answers": func(p *twoStores, own int) { p.hearsAlone(1-own, failing) },
		} {
			if c.away == "" && next != "then both stores answer" {
				continue
			}
			t.Run(name+", "+next, func(t *testing.T) {
				r.empty(t, leasesStream, linksStream, groupsStream, copyStream)
				processes := [2]*twoStores{newTwoStores(t, r), newTwoStores(t, r)}
				processes[0].writesBoth(onService(1))
				for i, bucket := range bothBuckets {
					processes[i].writes(bucket, key, c.records[i])
				}
				var first sync.WaitGroup
				for i, p := range processes {
					p.hearsAlone(i, c.away)
					first.Go(func() {
						if err := p.tries(p.url); err != nil {
							t.Errorf("process %d does not start while %s alone answers: %v", i, bothBuckets[i], err)
							return
						}
						if got, err := p.stores.Groups.Read(testwait.Context(t)); err != nil || got.Rest.Side != c.sides[i] {
							t.Errorf("process %d, which hears %s alone, finds %+v (%v), want the side %d", i, bothBuckets[i], got, err, c.sides[i])
						}
					})
				}
				if first.Wait(); t.Failed() {
					return
				}
				stopped := func(when string) {
					t.Helper()
					for i, p := range processes {
						when := fmt.Sprintf("%s, process %d", when, i)
						p.claims(when, native.RoleClaimResultUnavailable)
						p.passesInVain(when)
					}
				}
				for i, p := range processes {
					hears(p, i)
				}
				stopped(next)
				for alone := range bothBuckets {
					for _, p := range processes {
						p.hearsAlone(alone, failing)
					}
					stopped("while " + bothBuckets[alone] + " alone answers")
				}
				for _, p := range processes {
					p.hearsBoth()
				}
				stopped("once both answer again")
				for _, p := range processes {
					p.waitsForAPerson("then", key, true)
				}
				written := processes[0].writesAgain(key, roles.GroupService, 0)
				for _, p := range processes {
					p.claims("with a higher number", native.RoleClaimResultHeld)
				}
				processes[0].holdBoth("in the end", key, text(t, key, written))
			})
		}
	}
}

func TestANotedLossHoldsBesideTheRecordThatAnEngineRemembers(t *testing.T) {
	r := start(t)
	s := newGroupScene(t, r)
	r.empty(t, leasesStream)
	s.writesBoth(onService(7))
	s.opens()
	claims := func(session, want string) {
		t.Helper()
		if got := s.engine.Claim(testwait.Context(t), agent(session), claim); got.Result != want {
			t.Errorf("the claim of %s hears %+v, want %s", session, got, want)
		}
	}
	claims("ses_1", native.RoleClaimResultHeld)
	r.empty(t, leasesStream)
	lost := onService(8)
	lost.LeasesLostAt = time.Now()
	s.writesBoth(lost)
	s.passes("after the loss was noted", false)
	claims("ses_2", native.RoleClaimResultUnavailable)
}

func TestAProcessRemembersANumberThatTheTimeHasNotReached(t *testing.T) {
	r := start(t)
	r.empty(t, leasesStream, linksStream)
	s, later := newGroupScene(t, r), newProcess(t, r)
	ahead := uint64(time.Now().Add(24 * time.Hour).Unix())
	s.writesBoth(onService(ahead))
	s.opens()
	s.reads("at first", roleservice.SideService, roleservice.SideService, false)
	for _, stream := range []string{groupsStream, copyStream} {
		r.lose(t, stream)
	}
	for _, key := range bothGroups {
		s.writesAgain(key, roles.GroupListener, 0)
	}
	s.reads("with the time as number", roleservice.SideMissing, roleservice.SideMissing, true)
	later.opens()
	later.reads("in a process that starts then", roleservice.SideListener, roleservice.SideListener, false)
	for _, key := range bothGroups {
		for _, bucket := range bothBuckets {
			s.logged(bucket, key, "stop=older", fmt.Sprintf("remembered=%d", ahead))
		}
		s.writesAgain(key, roles.GroupListener, ahead+1)
	}
	for _, p := range []*groupScene{s, later} {
		p.reads("with a higher number", roleservice.SideListener, roleservice.SideListener, false)
	}
}
