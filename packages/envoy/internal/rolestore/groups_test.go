package rolestore_test

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const (
	storesDiffer = "envoy_role_service_group_stores_differ"
	firstBucket  = bus.RoleGroupsBucket
	copyBucket   = bus.RoleGroupsCopyBucket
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
}

func newGroupScene(t *testing.T, r *rig) *groupScene {
	t.Helper()
	r.empty(t, groupsStream, copyStream)
	registry := metrics.New()
	return &groupScene{T: t, rig: r, seen: &rolestore.Seen{}, registry: registry, signals: roleservice.NewSignals(registry), log: new(logtest.Buffer)}
}

func (s *groupScene) tries(url string) error {
	s.Helper()
	stores, end, err := rolestore.Open(testwait.Context(s.T), s.client(s.T, url), s.seen, s.signals, slog.New(slog.NewTextHandler(s.log, nil)))
	if err != nil {
		return err
	}
	s.Cleanup(end)
	s.stores = stores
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

// reads also wants that the read writes nothing.
func (s *groupScene) reads(when string, small, rest roleservice.Side, differ bool) roleservice.Groups {
	s.Helper()
	stored := s.written()
	got, err := s.stores.Groups.Read(testwait.Context(s.T))
	if err != nil || got.Small.Side != small || got.Rest.Side != rest || got.StoreTime.IsZero() {
		s.Errorf("%s: the groups are %+v (%v), want the sides %d and %d", when, got, err, small, rest)
	}
	want := storesDiffer + " 0\n"
	if differ {
		want = storesDiffer + " 1\n"
	}
	if text := string(s.registry.Text(storesDiffer)); !strings.Contains(text, want) {
		s.Errorf("%s: the signal says %q, want %q", when, text, want)
	}
	if after := s.written(); after != stored {
		s.Errorf("%s: the read wrote: the streams went from %v to %v", when, stored, after)
	}
	return got
}

// written is the last sequence of each store, 0 for one that is missing.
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
	t.Run("no record was written", func(t *testing.T) { noRecordWasWritten(t, r) })
	t.Run("the newest record is lost", func(t *testing.T) { newestRecordIsLost(t, r) })
	t.Run("a spoiled value lies over the newest record", func(t *testing.T) { newestRecordIsCovered(t, r) })
	t.Run("the stores hold two records", func(t *testing.T) { storesHoldTwoRecords(t, r) })
	t.Run("nobody may serve", func(t *testing.T) { nobodyMayServe(t, r) })
	t.Run("a later release writes into a store that was made again", func(t *testing.T) { laterReleaseWritesIntoANewStore(t, r) })
	t.Run("a store is away", func(t *testing.T) { oneStoreIsAway(t, r) })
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
					s.writes(bucket, key, onService(2))
					s.reads("once its record lies there again", roleservice.SideService, roleservice.SideService, false)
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
					s.seen = &rolestore.Seen{}
					s.opens()
				}
				small := roleservice.SideService
				if key == bus.RoleGroupSmall {
					small = roleservice.SideMissing
				}
				s.reads("then", small, roleservice.SideMissing, true)
				s.logged(firstBucket, key)
				s.logged(copyBucket, key)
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
	stores, end, err := rolestore.Open(testwait.Context(t), s.client(t, r.cluster.URL()), s.seen, s.signals, slog.New(slog.NewTextHandler(s.log, nil)))
	if err == nil {
		end()
		t.Fatalf("the service opens %+v while somebody installs the first store", stores)
	}
	if got, err := s.stores.Groups.Read(testwait.Context(t)); !errors.Is(err, rolestore.ErrGroupsUnwritten) {
		t.Errorf("a service that runs reads %+v (%v), want that the first store is not written yet", got, err)
	}
	if text := string(s.registry.Text(storesDiffer)); !strings.Contains(text, storesDiffer+" 0\n") {
		t.Errorf("the signal says %q while somebody installs the first store, want no alarm", text)
	}
	for _, key := range bothGroups {
		s.writes(firstBucket, key, onListener(1))
	}
	r.marksWritten(t)
	s.reads("with the first two records", roleservice.SideListener, roleservice.SideListener, true)
	r.lose(t, groupsStream)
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
			s.logged(bucket, key, "stop=older", "remembered=2")
			s.logged(bothBuckets[1-i], key, "number=1", "remembered=2")
			s.writes(firstBucket, key, onListener(3))
			if got := s.reads("with a higher number", roleservice.SideListener, roleservice.SideListener, true); got.Small.Number != 1 || got.Rest.Number != 3 {
				t.Errorf("the groups have the numbers %d and %d, want 1 and 3", got.Small.Number, got.Rest.Number)
			}
		})
	}
}

func newestRecordIsCovered(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	for i, bucket := range bothBuckets {
		t.Run("in "+bucket, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(6))
			s.writes(bothBuckets[1-i], key, onService(7))
			s.writes(bucket, key, onListener(8))
			s.spoil(t, "KV_"+bucket, key, "an error")
			s.opens()
			s.reads("then", roleservice.SideListener, roleservice.SideListener, true)
			s.logged(bucket, key, "a spoiled value lies over its record")
			reader := rolestore.NewGroupReader(func() *nats.Conn { return r.conn })
			if got, err := reader.ReadGroup(testwait.Context(t), key); err != nil || !got.Equal(onListener(8)) {
				t.Errorf("a program that only reads finds %+v (%v), want what the service follows, %+v", got, err, onListener(8))
			}
		})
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
		"a writer stopped between its two writes":    {onService(2), onListener(1), onService(2), roleservice.SideService},
		"a move lies in the first store alone":       {move, onListener(1), move, roleservice.SideMoving},
		"a loss is noted in the first store alone":   {after, onService(1), after, roleservice.SideService},
		"the later record lies in the copy alone":    {onListener(1), onService(2), onService(2), roleservice.SideService},
		"the later record in the copy notes a loss":  {onListener(1), after, after, roleservice.SideService},
		"the later record in the copy begins a move": {onListener(1), move, move, roleservice.SideMoving},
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
		})
	}
}

func nobodyMayServe(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	started := onService(3)
	started.StartedAt = time.Now().Truncate(time.Millisecond)
	for name, c := range map[string]struct{ first, second string }{
		"two sides under one number":            {text(t, key, onService(3)), text(t, key, onListener(3))},
		"a move began under one number":         {text(t, key, started), text(t, key, onService(3))},
		"a later release wrote the first store": {`{"v":2,"side":"service"}`, text(t, key, onService(3))},
		"a later release wrote the copy":        {text(t, key, onService(3)), `{"v":2,"side":"listener","what":"else"}`},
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
		})
	}
}

func laterReleaseWritesIntoANewStore(t *testing.T, r *rig) {
	for _, stream := range []string{groupsStream, copyStream} {
		t.Run(stream, func(t *testing.T) {
			s := newGroupScene(t, r)
			for number := range uint64(4) {
				s.writesBoth(onService(number + 1))
			}
			s.opens()
			s.reads("at first", roleservice.SideService, roleservice.SideService, false)
			r.lose(t, stream)
			s.put(t, strings.TrimPrefix(stream, "KV_"), bus.RoleGroupRest, []byte(`{"v":2,"side":"listener"}`))
			s.reads("then", roleservice.SideService, roleservice.SideMissing, true)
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
			if _, err := r.js.StreamInfo(stream); !errors.Is(err, nats.ErrStreamNotFound) {
				t.Errorf("the service made %s (%v)", stream, err)
			}
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
			s.reads("once it is there again and empty", roleservice.SideService, roleservice.SideService, true)
			for _, key := range bothGroups {
				s.writes(bucket, key, onService(1))
			}
			s.reads("once it has the records", roleservice.SideService, roleservice.SideService, false)
		})
		t.Run(stream+" is made again under a service that runs", func(t *testing.T) {
			s := newGroupScene(t, r)
			for number := range uint64(4) {
				s.writesBoth(onService(number + 1))
			}
			s.opens()
			s.reads("at first", roleservice.SideService, roleservice.SideService, false)
			r.lose(t, stream)
			s.reads("while it is empty", roleservice.SideService, roleservice.SideService, true)
			for _, key := range bothGroups {
				s.writes(bucket, key, onService(4))
			}
			s.reads("once it has the records", roleservice.SideService, roleservice.SideService, false)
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
			r.lose(t, stream)
			for _, key := range bothGroups {
				s.writes(strings.TrimPrefix(stream, "KV_"), key, onService(1))
			}
			s.reads("with the right settings and the records", roleservice.SideService, roleservice.SideService, false)
		})
	}
}

// unwritten is the first store while somebody installs it.
func unwritten() nats.StreamConfig {
	config := rolestoretest.Configs()[groupsStream]
	config.Metadata = map[string]string{topology.RoleGroupKeysMetadataKey: topology.RoleGroupKeysUnwritten}
	return config
}

// marksWritten says that the first store has its records now.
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
	s := newGroupScene(t, r)
	s.writesBoth(onService(1))
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+groupsStream)
	relay.Arm(1000)
	if err := s.tries(relay.URL()); err == nil || !strings.Contains(err.Error(), firstBucket) {
		t.Errorf("a new process opens the stores: %v, want an error, since the records can be unwritten", err)
	}
	relay.Arm(0)
	if err := s.tries(relay.URL()); err != nil {
		t.Fatal(err)
	}
	relay.Arm(1000)
	if err := s.tries(relay.URL()); err != nil {
		t.Errorf("a process that has read the first store does not open the stores over its next connection: %v", err)
	}
	s.reads("over the next connection", roleservice.SideService, roleservice.SideService, true)
}
