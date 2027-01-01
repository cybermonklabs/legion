package rolestore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
		s.stops("with one older record in both", roles.StopOlder, 2)
		older := told{said: roles.GroupOlder, why: roles.ErrOlderGroup}
		s.tells("with one older record in both", false, older, older)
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
		covered := told{said: roles.GroupGood, number: 1, why: rolestore.ErrGroupCovered}
		s.tells("then", true, covered, covered)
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
			s.put(t, copyBucket, key, []byte(laterRelease))
		}
		s.stops("with a record of a later release", roles.StopNewer, 2)
	})

	t.Run("with a refused record that has a higher number, over the newest one", func(t *testing.T) {
		const key = bus.RoleGroupRest
		s := newReaderScene(t, r, onListener(7))
		s.writes(firstBucket, key, onService(8))
		refused := strings.Replace(text(t, key, onService(12)), `"side":"service"`, `"side":"nobody"`, 1)
		if _, err := roles.DecodeGroup(key, []byte(refused)); err == nil {
			t.Fatalf("UNKNOWN: the record %s is not refused", refused)
		}
		s.put(t, firstBucket, key, []byte(refused))
		if got, err := s.reader.ReadGroup(testwait.Context(t), key); err != nil || got.Side != roles.GroupService || got.Number != 8 || got.Remembered != 8 {
			t.Errorf("the reader finds %+v (%v), want the service under number 8, and no higher number remembered", got, err)
		}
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

	for where, buckets := range map[string][]string{firstBucket: {firstBucket}, copyBucket: {copyBucket}, "both stores": bothBuckets} {
		t.Run("with a record without a number over the newest one in "+where, func(t *testing.T) {
			s := newReaderScene(t, r, onListener(7))
			older := told{said: roles.GroupOlder, why: roles.ErrOlderGroup}
			stores := []told{older, older}
			for _, bucket := range buckets {
				for _, key := range bothGroups {
					s.writes(bucket, key, onService(8))
					s.put(t, bucket, key, []byte(noNumber))
				}
				stores[slices.Index(bothBuckets, bucket)] = told{said: roles.GroupGood, number: 8, why: rolestore.ErrGroupCovered}
			}
			s.finds("in a process that starts then", onService(8))
			s.tells("at its next read", len(buckets) == len(bothBuckets), stores...)
		})
	}

	t.Run("with two records under one number, one over the other in one store", func(t *testing.T) {
		for name, had := range map[string]bool{"a process that starts then": false, "a process that had read the lower one": true} {
			for over, covers := range map[string]bool{"": false, ", with a spoiled value over both": true} {
				t.Run(name+over, func(t *testing.T) {
					s := newReaderScene(t, r, onListener(8))
					if had {
						s.finds("at first", onListener(8))
					}
					for _, key := range bothGroups {
						for _, bucket := range bothBuckets {
							s.writes(bucket, key, onService(8))
							if covers {
								s.spoil(s.T, "KV_"+bucket, key, "an error")
							}
						}
					}
					if had {
						s.stops("then", roles.StopContradicted, 8)
					} else {
						s.finds("then", onService(8))
					}
				})
			}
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

	for over, c := range map[string]struct {
		value string
		stop  roles.GroupStop
	}{
		"a lower number":              {text(t, bus.RoleGroupRest, onListener(7)), roles.StopOlder},
		"a record of a later release": {laterRelease, roles.StopNewer},
	} {
		t.Run("with "+over+" and a spoiled value over number 8, and an empty second store", func(t *testing.T) {
			const key = bus.RoleGroupRest
			s := newReaderScene(t, r)
			s.writes(firstBucket, key, onService(8))
			s.put(t, firstBucket, key, []byte(c.value))
			s.spoil(t, groupsStream, key, "an error")
			if got, err := s.reader.ReadGroup(testwait.Context(t), key); (err != nil) != (c.stop == roles.StopUnread) || got.Side != "" || got.Stop != c.stop || got.Remembered != 8 {
				t.Errorf("the reader finds %+v (%v), want nobody because of %q, and that number 8 was read", got, err, c.stop)
			}
		})
	}

	for name, in := range map[string]string{"": firstBucket, ", and somebody still installs the first store": copyBucket} {
		for waits, asks := range map[string]string{"its store has not said that it counts": "$JS.API.STREAM.INFO.KV_", "its store has not given the next value": "$JS.API.STREAM.MSG.GET.KV_"} {
			t.Run("while another call has read a record and "+waits+name, func(t *testing.T) {
				s := newReaderScene(t, r)
				if in == copyBucket {
					rolestoretest.Delete(t, r.conn, groupsStream)
					rolestoretest.Make(t, r.cluster, r.conn, unwritten())
				}
				relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), asks+in)
				s.connectsAs(r.reader, relay.URL())
				relayed := s.conn
				s.connects()
				conns := make(chan *nats.Conn, 3)
				reader := rolestore.NewGroupReader(func() *nats.Conn { return <-conns })
				conns <- relayed
				if got, err := reader.ReadGroup(testwait.Context(t), bus.RoleGroupRest); got.Remembered != 0 || errors.Is(err, rolestore.ErrNoRoleService) != (in == copyBucket) {
					t.Fatalf("with the stores open the reader finds %+v (%v)", got, err)
				}
				s.writes(in, bus.RoleGroupRest, onService(8))
				passes := 0
				if strings.Contains(asks, "MSG.GET") {
					s.spoil(t, "KV_"+in, bus.RoleGroupRest, "an error")
					passes = 2
				}
				relay.PassThenDrop(passes, 1000)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				first := make(chan error, 1)
				conns <- relayed
				go func() {
					_, err := reader.ReadGroup(ctx, bus.RoleGroupRest)
					first <- err
				}()
				testwait.Until(t, "the first call to wait for its store", func() (int, bool) { return relay.Sent(), relay.Sent() > passes })
				rolestoretest.Delete(t, r.conn, copyStream)
				if in == firstBucket {
					rolestoretest.Delete(t, r.conn, groupsStream)
				}
				conns <- s.conn
				if got, err := reader.ReadGroup(testwait.Context(t), bus.RoleGroupSmall); err == nil || errors.Is(err, rolestore.ErrNoRoleService) {
					t.Errorf("the second call finds %+v (%v), want an error that does not say that there is no role service", got, err)
				}
				cancel()
				if err := testwait.Receive(t, "the end of the first call", first); err == nil || errors.Is(err, rolestore.ErrNoRoleService) {
					t.Errorf("the first call ends with %v, want an error that does not say that there is no role service", err)
				}
				if in == copyBucket {
					rolestoretest.Delete(t, r.conn, groupsStream)
				}
				for _, stream := range []string{groupsStream, copyStream} {
					rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
				}
			})
		}
	}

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

func TestAReaderOfTheGroupsWhileAStoreDoesNotAnswer(t *testing.T) {
	r := start(t)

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
}

func TestAReaderOfTheGroupsWhoseReadIsCutOff(t *testing.T) {
	r := start(t)

	for i, bucket := range bothBuckets {
		const key = bus.RoleGroupRest
		stream, reads := "KV_"+bucket, "$JS.API.STREAM.MSG.GET.KV_"+bucket
		silentAfterTheNewest := func(t *testing.T, requests int) *testnats.UnansweredRelay {
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), reads)
			relay.PassThenDrop(3, requests)
			return relay
		}
		withoutTheSpoiledValue := func(t *testing.T, _ *readerScene) (string, func(func())) {
			newest := r.last(t, stream) - 1
			return testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), reads, func(request []byte) ([]byte, error) {
				var ask struct {
					Seq uint64 `json:"seq"`
				}
				if err := json.Unmarshal(request, &ask); err != nil || ask.Seq <= newest {
					return request, err
				}
				return fmt.Appendf(nil, `{"seq":%d,"next_by_subj":"$KV.%s.nobody"}`, ask.Seq, bucket), nil
			}).URL(), func(func()) {}
		}
		for name, c := range map[string]struct {
			newest     string
			relays     func(t *testing.T, s *readerScene) (url string, meanwhile func(cut func()))
			stop       roles.GroupStop
			remembered uint64
		}{
			"is silent after its newest record": {text(t, key, onService(8)), func(t *testing.T, s *readerScene) (string, func(func())) {
				relay := silentAfterTheNewest(t, 1000)
				return relay.URL(), func(cut func()) { cutsTheNextTry(t, relay, cut) }
			}, roles.StopUnread, 8},
			"is silent after its newest record, and has lost it then": {text(t, key, onService(8)), func(t *testing.T, s *readerScene) (string, func(func())) {
				relay := silentAfterTheNewest(t, 1)
				return relay.URL(), func(func()) {
					testwait.Until(t, "the read to be cut off", func() (int, bool) { return relay.Sent(), relay.Sent() > 3 })
					s.removesNewest(bucket, key)
					s.removesNewest(bucket, key)
				}
			}, roles.StopUnread, 8},
			"does not return a value that it lists":                                  {text(t, key, onService(8)), withoutTheSpoiledValue, roles.StopUnread, 8},
			"does not return a value that it lists over a record of a later release": {laterRelease, withoutTheSpoiledValue, roles.StopNewer, 7},
			"is silent after a record of a later release": {laterRelease, func(t *testing.T, s *readerScene) (string, func(func())) {
				relay := silentAfterTheNewest(t, 1000)
				return relay.URL(), func(cut func()) { cutsTheNextTry(t, relay, cut) }
			}, roles.StopNewer, 7},
		} {
			t.Run(bucket+" "+name+", under a spoiled value", func(t *testing.T) {
				s := newReaderScene(t, r, onListener(7))
				s.put(t, bucket, key, []byte(c.newest))
				s.spoil(t, stream, key, "an error")
				url, meanwhile := c.relays(t, s)
				s.connectsAs(r.reader, url)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				type found struct {
					rolestore.GroupRead
					err error
				}
				reads := make(chan found, 1)
				go func() {
					got, err := s.reader.ReadGroup(ctx, key)
					reads <- found{got, err}
				}()
				meanwhile(cancel)
				got := testwait.Receive(t, "the end of the read", reads)
				if got.Side != "" || got.Stop != c.stop || got.Remembered != c.remembered || (got.err != nil) != (c.stop == roles.StopUnread) || got.Stores[1-i].Number != 7 {
					t.Errorf("the reader finds %+v (%v), want nobody, because of %q after number %d", got.GroupRead, got.err, c.stop, c.remembered)
				}
			})
		}
	}

	for beside, c := range map[string]struct {
		copied roles.Group
		stop   roles.GroupStop
	}{"the lower one": {onListener(8), roles.StopContradicted}, "the upper one": {onService(8), ""}} {
		t.Run("with two records under one number in the first store, which falls silent then, and "+beside+" in the copy", func(t *testing.T) {
			const key = bus.RoleGroupRest
			s := newReaderScene(t, r, onListener(8))
			s.writes(firstBucket, key, onService(8))
			s.writes(copyBucket, key, c.copied)
			s.spoil(t, groupsStream, key, "an error")
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+groupsStream)
			relay.PassThenDrop(3, 1000)
			s.connectsAs(r.reader, relay.URL())
			want := roles.GroupSide("")
			if c.stop == "" {
				want = roles.GroupService
			}
			if got := s.readsUntilTheNextTryIsCut(key, relay); got.Side != want || got.Stop != c.stop || got.Remembered != 8 {
				t.Errorf("the reader finds %+v, want the side %q, the stop %q, and that number 8 was read", got, want, c.stop)
			}
		})
	}

	t.Run("with a store that loses the upper of two records under one number while it is read", func(t *testing.T) {
		const key = bus.RoleGroupRest
		s := newReaderScene(t, r)
		for _, record := range []roles.Group{onListener(8), onService(8)} {
			s.writes(firstBucket, key, record)
		}
		s.spoil(t, groupsStream, key, "an error")
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+groupsStream)
		relay.PassThenDrop(3, 1)
		s.connectsAs(r.reader, relay.URL())
		reads := make(chan rolestore.GroupRead, 1)
		go func() {
			got, _ := s.reader.ReadGroup(testwait.Context(t), key)
			reads <- got
		}()
		testwait.Until(t, "the read to wait after both records", func() (int, bool) { return relay.Sent(), relay.Sent() > 3 })
		s.removesNewest(firstBucket, key)
		s.removesNewest(firstBucket, key)
		if got := testwait.Receive(t, "the end of the read", reads); got.Side != "" || got.Stop != roles.StopContradicted || got.Remembered != 8 {
			t.Errorf("the reader finds %+v, want nobody, since it has read two records under number 8", got)
		}
	})

	t.Run("with a read of two records under one number that is cut off after both, and again after the lower one", func(t *testing.T) {
		const key = bus.RoleGroupRest
		s := newReaderScene(t, r, onListener(8))
		s.writes(firstBucket, key, onService(8))
		s.spoil(t, groupsStream, key, "an error")
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+groupsStream)
		relay.PassThenDrop(3, 1000)
		s.connectsAs(r.reader, relay.URL())
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		reads := make(chan rolestore.GroupRead, 1)
		go func() {
			got, _ := s.reader.ReadGroup(ctx, key)
			reads <- got
		}()
		testwait.Until(t, "the first try to be cut off", func() (int, bool) { return relay.Sent(), relay.Sent() > 3 })
		relay.PassThenDrop(2, 1000)
		testwait.Until(t, "the second try to wait after the lower record", func() (int, bool) { return relay.Sent(), relay.Sent() > 2 })
		cancel()
		got := testwait.Receive(t, "the end of the read", reads)
		if got.Stop != roles.StopContradicted || got.Remembered != 8 {
			t.Errorf("the reader finds %+v, want nobody, since the upper record contradicts the copy's", got)
		}
	})

	t.Run("in a process that has read no more than that, once both stores are gone", func(t *testing.T) {
		const key = bus.RoleGroupRest
		s := newReaderScene(t, r)
		for _, record := range []roles.Group{onListener(7), onService(8)} {
			s.writes(firstBucket, key, record)
		}
		s.spoil(t, groupsStream, key, "an error")
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+groupsStream)
		relay.PassThenDrop(3, 1000)
		s.connectsAs(r.reader, relay.URL())
		if got := s.readsUntilTheNextTryIsCut(key, relay); got.Stop != roles.StopUnread || got.Remembered != 8 {
			t.Errorf("the reader finds %+v, want nobody, and that number 8 was read", got)
		}
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Delete(t, r.conn, stream)
		}
		s.connects()
		if got, err := s.reader.ReadGroup(testwait.Context(t), key); err == nil || errors.Is(err, rolestore.ErrNoRoleService) {
			t.Errorf("without both stores the reader finds %+v (%v), want an error that does not say that there is no role service", got, err)
		}
		for _, stream := range []string{groupsStream, copyStream} {
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
		}
	})
}

func cutsTheNextTry(t *testing.T, relay *testnats.UnansweredRelay, cut func()) {
	t.Helper()
	testwait.Until(t, "the next try to ask", func() (int, bool) { return relay.Sent(), relay.Sent() > 4 })
	cut()
}

func (s *readerScene) readsUntilTheNextTryIsCut(key string, relay *testnats.UnansweredRelay) rolestore.GroupRead {
	s.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(s.T))
	defer cancel()
	reads := make(chan rolestore.GroupRead, 1)
	go func() {
		got, _ := s.reader.ReadGroup(ctx, key)
		reads <- got
	}()
	cutsTheNextTry(s.T, relay, cancel)
	return testwait.Receive(s.T, "the end of the read", reads)
}
