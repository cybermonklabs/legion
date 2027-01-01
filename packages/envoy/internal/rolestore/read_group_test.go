package rolestore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type readerScene struct {
	*groupScene
	conn   *nats.Conn
	reader *rolestore.GroupReader
}

func newReaderScene(t *testing.T, r *rig, records ...roles.Group) *readerScene {
	t.Helper()
	s := &readerScene{groupScene: newGroupScene(t, r)}
	for _, record := range records {
		s.writesBoth(record)
	}
	s.connects()
	s.reader = rolestore.NewGroupReader(func() *nats.Conn { return s.conn })
	return s
}

func (s *readerScene) connects() {
	s.Helper()
	s.connectsAs(s.rig.reader, s.cluster.URL())
}

func (s *readerScene) connectsAs(seed, url string) {
	s.Helper()
	s.conn = bustest.Client(s.T, url, bus.WithCredential(testnats.SeedOption(s.T, seed), nil)).Connection()
}

func (s *readerScene) finds(when string, want roles.Group) {
	s.Helper()
	before, stored := time.Now(), s.written()
	for _, key := range bothGroups {
		got, err := s.reader.ReadGroup(testwait.Context(s.T), key)
		if err != nil || !got.Equal(want) || got.Stop != "" || got.Remembered != want.Number {
			s.Errorf("%s: %s is %+v (%v), want %+v", when, key, got, err, want)
		}
		if got.AskedAt.Before(before) || got.AskedAt.After(time.Now()) {
			s.Errorf("%s: %s was asked for at %s, want a moment after %s", when, key, got.AskedAt, before)
		}
	}
	if after := s.written(); after != stored {
		s.Errorf("%s: the read wrote: the streams went from %v to %v", when, stored, after)
	}
}

func (s *readerScene) stops(when string, why roles.GroupStop, remembered uint64) {
	s.Helper()
	for _, key := range bothGroups {
		got, err := s.reader.ReadGroup(testwait.Context(s.T), key)
		if err != nil || got.Side != "" || got.Stop != why || got.Remembered != remembered {
			s.Errorf("%s: %s is %+v (%v), want no side, because of %q after number %d", when, key, got, err, why, remembered)
		}
	}
}

func (s *readerScene) findsNothing(when string, because error) {
	s.Helper()
	for _, key := range bothGroups {
		got, err := s.reader.ReadGroup(testwait.Context(s.T), key)
		if err == nil || got.Side != "" || got.Stop != roles.StopUnread {
			s.Errorf("%s: %s is %+v (%v), want an error and no side", when, key, got, err)
		}
		for _, named := range []error{rolestore.ErrNoRoleService, rolestore.ErrGroupsDenied} {
			if errors.Is(err, named) != (because == named) {
				s.Errorf("%s: %s is unknown by %v, want %v", when, key, err, because)
			}
		}
	}
}

type told struct {
	said   roles.GroupSaid
	number uint64
	why    error
}

func (s *readerScene) tells(when string, whole bool, stores ...told) {
	s.Helper()
	for _, key := range bothGroups {
		got, _ := s.reader.ReadGroup(testwait.Context(s.T), key)
		if got.Whole != whole {
			s.Errorf("%s: that both stores hold the same of %s is %t, want %t", when, key, got.Whole, whole)
		}
		for i, want := range stores {
			if store := got.Stores[i]; store.Said != want.said || store.Number != want.number || !errors.Is(store.Why, want.why) {
				s.Errorf("%s: %s says %+v of %s, want %+v", when, bothBuckets[i], store, key, want)
			}
		}
	}
}

func TestAReaderOfTheGroupsFollowsWhatTheServiceFollows(t *testing.T) {
	r := start(t)
	missing := told{said: roles.GroupAbsent}

	for i, bucket := range bothBuckets {
		stream := "KV_" + bucket
		beside := func(this told) []told {
			both := []told{{said: roles.GroupGood, number: 2}, {said: roles.GroupGood, number: 2}}
			both[i] = this
			return both
		}
		t.Run("without a good record in "+bucket, func(t *testing.T) {
			s := newReaderScene(t, r, onListener(1), onService(2))
			s.finds("at first", onService(2))
			s.tells("at first", true, beside(told{said: roles.GroupGood, number: 2})...)
			for _, key := range bothGroups {
				s.removesNewest(bucket, key)
			}
			s.finds("with the older record there", onService(2))
			s.tells("with the older record there", false, beside(told{said: roles.GroupOlder, why: roles.ErrOlderGroup})...)
			for _, key := range bothGroups {
				for range rolestore.KeptValues {
					s.spoil(s.T, stream, key, "an error")
				}
			}
			s.finds("with a spoiled one there", onService(2))
			s.tells("with a spoiled one there", false, beside(told{said: roles.GroupSpoiled, why: bus.ErrNoGoodValue})...)
			rolestoretest.Delete(t, r.conn, stream)
			s.finds("without the store", onService(2))
			s.tells("without the store", false, beside(told{said: roles.GroupUnread, why: nats.ErrStreamNotFound})...)
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
			s.finds("with an empty store", onService(2))
			s.tells("with an empty store", false, beside(told{said: roles.GroupOlder, why: roles.ErrOlderGroup})...)
		})
	}

	t.Run("while the first store is silent", func(t *testing.T) {
		s := newReaderScene(t, r, onService(1))
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+groupsStream)
		s.connectsAs(r.reader, relay.URL())
		relay.Arm(1000)
		ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
		defer cancel()
		before := time.Now()
		got, err := s.reader.ReadGroup(ctx, bus.RoleGroupRest)
		if asked := got.AskedAt.Sub(before); asked < 0 || asked > time.Second {
			t.Errorf("the stores were asked %s after the call, want before they answered", asked)
		}
		if err != nil || !got.Equal(onService(1)) || got.Stores[0].Said != roles.GroupUnread || got.Stores[1].Said != roles.GroupGood || ctx.Err() == nil {
			t.Errorf("the reader finds %+v (%v) after its time is up (%v), want %+v by the second store", got, err, ctx.Err(), onService(1))
		}
	})

	t.Run("on the next connection", func(t *testing.T) {
		s := newReaderScene(t, r, onListener(1), onService(2))
		s.finds("at first", onService(2))
		s.conn.Close()
		s.findsNothing("on a closed connection", nil)
		s.connects()
		s.finds("on the next one", onService(2))
		for _, bucket := range bothBuckets {
			for _, key := range bothGroups {
				s.removesNewest(bucket, key)
			}
		}
		s.connects()
		s.stops("with older records alone", roles.StopOlder, 2)
		s.conn = nil
		s.findsNothing("without a connection", nil)
		without := told{said: roles.GroupUnread, why: nats.ErrInvalidConnection}
		s.tells("without a connection", false, without, without)
	})

	t.Run("with a spoiled value over each record", func(t *testing.T) {
		s := newReaderScene(t, r, onService(1))
		for _, bucket := range bothBuckets {
			for _, key := range bothGroups {
				s.spoil(s.T, "KV_"+bucket, key, "an error")
			}
		}
		s.finds("then", onService(1))
		s.connectsAs(r.service, r.cluster.URL())
		s.finds("on a login that may write", onService(1))
	})

	t.Run("with a spoiled value where no record was", func(t *testing.T) {
		s := newReaderScene(t, r)
		s.connectsAs(r.service, r.cluster.URL())
		for _, bucket := range bothBuckets {
			for _, key := range bothGroups {
				s.spoil(s.T, "KV_"+bucket, key, "an error")
			}
		}
		before, spoiled := s.written(), told{said: roles.GroupSpoiled, why: bus.ErrNoGoodValue}
		s.findsNothing("then", nil)
		s.tells("then", false, spoiled, spoiled)
		if after := s.written(); after != before {
			t.Errorf("the read wrote: the streams went from %v to %v", before, after)
		}
	})

	t.Run("where nobody may serve", func(t *testing.T) {
		s := newReaderScene(t, r)
		s.stops("before the first record", roles.StopMissing, 0)
		s.tells("before the first record", true, missing, missing)
		for _, key := range bothGroups {
			s.writes(firstBucket, key, onListener(1))
			s.writes(copyBucket, key, onService(1))
		}
		s.stops("with two that contradict each other", roles.StopContradicted, 1)
		s.tells("with two that contradict each other", false, told{said: roles.GroupGood, number: 1}, told{said: roles.GroupGood, number: 1})
		started := roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: time.UnixMilli(1_800_000_000_000), Number: 2}
		for _, key := range bothGroups {
			s.writes(firstBucket, key, started)
		}
		s.finds("with a move that only the first store knows", started)
		for _, key := range bothGroups {
			s.put(t, copyBucket, key, []byte(`{"v":2,"side":"listener"}`))
		}
		s.stops("with a record of a later release", roles.StopNewer, 2)
	})

	t.Run("with one record in both that is older than one that was read", func(t *testing.T) {
		s := newReaderScene(t, r, onService(8))
		s.finds("at first", onService(8))
		s.writesBoth(onListener(7))
		s.stops("with the lower number", roles.StopOlder, 8)
		older := told{said: roles.GroupOlder, why: roles.ErrOlderGroup}
		s.tells("with the lower number", false, older, older)
	})

	t.Run("with two records under one number, one after the other", func(t *testing.T) {
		s := newReaderScene(t, r)
		only := func(bucket, other string, record roles.Group) {
			t.Helper()
			for _, key := range bothGroups {
				s.deletes(other, key)
				s.writes(bucket, key, record)
			}
		}
		only(firstBucket, copyBucket, onListener(7))
		s.finds("with the first alone", onListener(7))
		only(copyBucket, firstBucket, onService(7))
		s.stops("with the other one alone", roles.StopContradicted, 7)
		only(firstBucket, copyBucket, onListener(7))
		s.stops("with the first alone again", roles.StopContradicted, 7)
		only(firstBucket, copyBucket, onService(8))
		s.finds("with a higher number", onService(8))
	})

	t.Run("with records without a number", func(t *testing.T) {
		s := newReaderScene(t, r, onService(8))
		s.finds("at first", onService(8))
		for _, bucket := range bothBuckets {
			s.put(t, bucket, bus.RoleGroupRest, []byte(`{"v":1,"side":"listener","from":null,"started_at":null,"leases_lost_at":null,"restored_at":null}`))
		}
		got, err := s.reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest)
		if err == nil || !strings.Contains(err.Error(), "no number") || got.Stop != roles.StopUnread || got.Stores[0].Said != roles.GroupSpoiled || got.Stores[1].Said != roles.GroupSpoiled {
			t.Errorf("the reader finds %+v (%v), want two spoiled records, since they have no number", got, err)
		}
	})

	t.Run("while a store is made again", func(t *testing.T) {
		s := newReaderScene(t, r, onService(1))
		s.finds("at first", onService(1))
		rolestoretest.Delete(t, r.conn, groupsStream)
		rolestoretest.Make(t, r.cluster, r.conn, unwritten())
		for _, key := range bothGroups {
			s.writes(firstBucket, key, onListener(2))
		}
		s.finds("while somebody installs the first one", onService(1))
		rolestoretest.Delete(t, r.conn, copyStream)
		s.findsNothing("and without the second one", nil)
		rolestoretest.Delete(t, r.conn, groupsStream)
		s.findsNothing("without both", nil)
		rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[groupsStream])
		rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[copyStream])
		s.writesBoth(onListener(2))
		s.finds("once both are there again", onListener(2))
	})

	t.Run("with the right to the first store alone", func(t *testing.T) {
		s := newReaderScene(t, r, onService(1))
		s.connectsAs(r.half, r.cluster.URL())
		s.finds("at first", onService(1))
		for _, key := range bothGroups {
			for range rolestore.KeptValues {
				s.spoil(s.T, groupsStream, key, "an error")
			}
		}
		s.findsNothing("with a spoiled record there", nil)
		rolestoretest.Delete(t, r.conn, groupsStream)
		s.findsNothing("without the first store", rolestore.ErrGroupsDenied)
		s.tells("without the first store", false, told{said: roles.GroupUnread, why: nats.ErrStreamNotFound}, told{said: roles.GroupUnread, why: bus.ErrPublishDenied})
		rolestoretest.Make(t, r.cluster, r.conn, unwritten())
		s.findsNothing("while somebody installs the first one", rolestore.ErrGroupsDenied)
		s.tells("while somebody installs the first one", false, told{said: roles.GroupUnread, why: rolestore.ErrGroupsUnwritten}, told{said: roles.GroupUnread, why: bus.ErrPublishDenied})
		r.lose(t, groupsStream)
	})

	t.Run("in a process that has read the record of one group alone", func(t *testing.T) {
		s := newReaderScene(t, r, onService(1))
		if got, err := s.reader.ReadGroup(testwait.Context(t), bus.RoleGroupSmall); err != nil || !got.Equal(onService(1)) {
			t.Fatalf("the reader finds %+v (%v), want %+v", got, err, onService(1))
		}
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Delete(t, r.conn, stream)
		}
		s.findsNothing("without both stores", nil)
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
		}
	})

	for i, silent := range []string{groupsStream, copyStream} {
		away := []string{copyStream, groupsStream}[i]
		t.Run("in a process that has read no record, while "+silent+" is silent and "+away+" is missing", func(t *testing.T) {
			s := newReaderScene(t, r)
			rolestoretest.Delete(t, r.conn, away)
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+silent)
			s.connectsAs(r.reader, relay.URL())
			relay.Arm(1000)
			ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
			defer cancel()
			got, err := s.reader.ReadGroup(ctx, bus.RoleGroupRest)
			if err == nil || errors.Is(err, rolestore.ErrNoRoleService) || errors.Is(err, rolestore.ErrGroupsDenied) || got.Stop != roles.StopUnread {
				t.Errorf("the reader finds %+v (%v), want an error that says neither that there is no role service nor that the hub refuses the right", got, err)
			}
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[away])
		})
	}

	for i, bucket := range bothBuckets {
		stream, other := "KV_"+bucket, bothBuckets[1-i]
		for beside, others := range map[string][]roles.Group{"": nil, ", beside a lower number": {onListener(7)}} {
			t.Run("in a process that has read a record of "+bucket+" before the store failed"+beside, func(t *testing.T) {
				s := newReaderScene(t, r)
				relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+stream)
				s.connectsAs(r.reader, relay.URL())
				s.stops("with the stores open", roles.StopMissing, 0)
				s.writes(bucket, bus.RoleGroupRest, onService(8))
				for _, lower := range others {
					s.writes(other, bus.RoleGroupRest, lower)
				}
				relay.Arm(1000)
				ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
				defer cancel()
				got, err := s.reader.ReadGroup(ctx, bus.RoleGroupRest)
				if err == nil || errors.Is(err, rolestore.ErrNoRoleService) || got.Stop != roles.StopUnread || got.Remembered != 8 || got.Stores[i].Said != roles.GroupUnread || got.Stores[i].Number != 0 {
					t.Errorf("the reader finds %+v (%v), want nobody, an error, and that number 8 was read", got, err)
				}
				for _, stream := range []string{groupsStream, copyStream} {
					rolestoretest.Delete(t, r.conn, stream)
				}
				s.connects()
				s.findsNothing("without both stores", nil)
				for _, stream := range []string{groupsStream, copyStream} {
					rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
				}
				for _, key := range bothGroups {
					s.writes(other, key, onListener(7))
				}
				if got, err := s.reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest); err != nil || got.Stop != roles.StopOlder || got.Remembered != 8 {
					t.Errorf("with the lower number alone the reader finds %+v (%v), want that it is older than number 8", got, err)
				}
			})
		}
	}

	t.Run("while another call has read a record and its store has not said that it counts", func(t *testing.T) {
		s := newReaderScene(t, r)
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+groupsStream)
		s.connectsAs(r.reader, relay.URL())
		relayed := s.conn
		s.connects()
		conns := make(chan *nats.Conn, 3)
		reader := rolestore.NewGroupReader(func() *nats.Conn { return <-conns })
		conns <- relayed
		if got, err := reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest); err != nil || got.Stop != roles.StopMissing {
			t.Fatalf("with the stores open the reader finds %+v (%v)", got, err)
		}
		s.writes(firstBucket, bus.RoleGroupRest, onService(8))
		relay.Arm(1000)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		first := make(chan error, 1)
		conns <- relayed
		go func() {
			_, err := reader.ReadGroup(ctx, bus.RoleGroupRest)
			first <- err
		}()
		testwait.Until(t, "the first call to ask whether the record counts", func() (int, bool) { return relay.Sent(), relay.Sent() > 0 })
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Delete(t, r.conn, stream)
		}
		conns <- s.conn
		if got, err := reader.ReadGroup(testwait.Context(t), bus.RoleGroupSmall); err == nil || errors.Is(err, rolestore.ErrNoRoleService) {
			t.Errorf("the second call finds %+v (%v), want an error that does not say that there is no role service", got, err)
		}
		cancel()
		if err := testwait.Receive(t, "the end of the first call", first); err == nil || errors.Is(err, rolestore.ErrNoRoleService) {
			t.Errorf("the first call ends with %v, want an error that does not say that there is no role service", err)
		}
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
		}
	})

	t.Run("with an answer that is late, since another call has read a newer record", func(t *testing.T) {
		s := newReaderScene(t, r, onListener(7))
		direct := s.conn
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+groupsStream)
		s.connectsAs(r.reader, relay.URL())
		conns := make(chan *nats.Conn, 1)
		reader := rolestore.NewGroupReader(func() *nats.Conn { return <-conns })
		reads := func(conn *nats.Conn) (rolestore.GroupRead, error) {
			conns <- conn
			return reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest)
		}
		if got, err := reads(s.conn); err != nil || !got.Equal(onListener(7)) {
			t.Fatalf("with the stores open the reader finds %+v (%v)", got, err)
		}
		relay.Arm(1000)
		late := make(chan func(), 1)
		go func() {
			got, err := reads(s.conn)
			late <- func() {
				if err != nil || !got.Equal(onService(8)) || !got.Whole {
					t.Errorf("the late call finds %+v (%v), want %+v and nothing that differs", got, err, onService(8))
				}
			}
		}()
		testwait.Until(t, "the late call to have its records", func() (int, bool) { return relay.Sent(), relay.Sent() > 0 })
		for _, bucket := range bothBuckets {
			s.writes(bucket, bus.RoleGroupRest, onService(8))
		}
		if got, err := reads(direct); err != nil || !got.Equal(onService(8)) {
			t.Errorf("the other call finds %+v (%v), want %+v", got, err, onService(8))
		}
		relay.Arm(0)
		testwait.Receive(t, "the end of the late call", late)()
	})

	for name, keeps := range map[string]int64{"": rolestore.KeptValues, ", and whose settings are wrong too": 1} {
		t.Run("with a record in a store that somebody still installs"+name, func(t *testing.T) {
			s := newReaderScene(t, r)
			for _, stream := range []string{groupsStream, copyStream} {
				rolestoretest.Delete(t, r.conn, stream)
			}
			config := unwritten()
			config.MaxMsgsPerSubject = keeps
			rolestoretest.Make(t, r.cluster, r.conn, config)
			wrong := onService(9)
			wrong.LeasesLostAt = time.Now().Truncate(time.Millisecond).UTC()
			for _, key := range bothGroups {
				s.writes(firstBucket, key, wrong)
			}
			s.findsNothing("at first", rolestore.ErrNoRoleService)
			s.findsNothing("at the next read", rolestore.ErrNoRoleService)
			if keeps == rolestore.KeptValues {
				for _, key := range bothGroups {
					s.writes(firstBucket, key, onListener(1))
				}
				r.marksWritten(t)
				s.finds("once it is installed, with a lower number", onListener(1))
			} else {
				r.lose(t, groupsStream)
			}
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[copyStream])
		})
	}

	t.Run("in a process that has read no record", func(t *testing.T) {
		s := newReaderScene(t, r, onService(1))
		s.conn.Close()
		s.findsNothing("on a closed connection", nil)
		s.connectsAs(r.none, r.cluster.URL())
		s.findsNothing("without the right to either store", rolestore.ErrGroupsDenied)
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Delete(t, r.conn, stream)
		}
		s.connects()
		s.findsNothing("without both stores", rolestore.ErrNoRoleService)
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
			s.findsNothing("with "+stream+" alone, which is empty", nil)
			rolestoretest.Delete(t, r.conn, stream)
		}

		rolestoretest.Make(t, r.cluster, r.conn, unwritten())
		s.findsNothing("while somebody installs the first one", rolestore.ErrNoRoleService)
		rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[copyStream])
		s.findsNothing("with an empty second one", rolestore.ErrNoRoleService)
		for _, key := range bothGroups {
			s.writes(copyBucket, key, onListener(1))
		}
		s.finds("with a record in the second one", onListener(1))
		r.empty(t, copyStream)
		s.findsNothing("once that one is lost", nil)
		r.lose(t, groupsStream)
	})
}
