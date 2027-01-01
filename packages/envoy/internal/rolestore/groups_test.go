package rolestore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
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
	engine   *roleservice.Engine
}

func newGroupScene(t *testing.T, r *rig) *groupScene {
	t.Helper()
	r.empty(t, groupsStream, copyStream)
	registry := metrics.New()
	s := &groupScene{T: t, rig: r, seen: rolestore.NewSeen(time.Now), registry: registry, signals: roleservice.NewSignals(registry), log: new(logtest.Buffer)}
	return s
}

func (s *groupScene) tries(url string) error {
	s.Helper()
	stores, end, err := rolestore.Open(testwait.Context(s.T), s.client(s.T, url), s.seen, s.signals, slog.New(slog.NewTextHandler(s.log, nil)))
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

func (s *groupScene) reads(when string, small, rest roleservice.Side, differ bool) {
	s.Helper()
	got, err := s.stores.Groups.Read(testwait.Context(s.T))
	if err != nil || got.Small.Side != small || got.Rest.Side != rest || got.StoreTime.IsZero() {
		s.Errorf("%s: the groups are %+v (%v), want the sides %d and %d", when, got, err, small, rest)
	}
	s.says(when, differ)
}

func (s *groupScene) says(when string, differ bool) {
	s.Helper()
	want := storesDiffer + " 0\n"
	if differ {
		want = storesDiffer + " 1\n"
	}
	if text := string(s.registry.Text(storesDiffer)); !strings.Contains(text, want) {
		s.Errorf("%s: the signal says %q, want %q", when, text, want)
	}
}

func (s *groupScene) passes(when string, differ bool) {
	s.Helper()
	if err := s.engine.Pass(testwait.Context(s.T)); err != nil {
		s.Errorf("%s: the minute pass: %v", when, err)
	}
	s.says(when+", at the end of the pass", differ)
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

func (s *groupScene) lastOfBoth() [2]uint64 {
	s.Helper()
	return [2]uint64{s.last(s.T, groupsStream), s.last(s.T, copyStream)}
}

func (s *groupScene) deletes(bucket, key string) {
	s.Helper()
	if err := s.js.PurgeStream("KV_"+bucket, &nats.StreamPurgeRequest{Subject: "$KV." + bucket + "." + key}); err != nil {
		s.Fatal(err)
	}
}

func (s *groupScene) logged(bucket, key string) {
	s.Helper()
	for line := range strings.Lines(s.log.Lines(" why=")) {
		if strings.Contains(line, "level=ERROR") && strings.Contains(line, "bucket="+bucket+" ") && strings.Contains(line, "key="+key+" ") {
			return
		}
	}
	s.Errorf("the log says %q, want an error that names %s of %s and why", s.log.String(), key, bucket)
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

func text(t *testing.T, key string, record roles.Group) string {
	t.Helper()
	value, err := roles.EncodeGroup(key, record)
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func onService(number uint64) roles.Group {
	return roles.Group{Side: roles.GroupService, Number: number}
}
func onListener(number uint64) roles.Group {
	return roles.Group{Side: roles.GroupListener, Number: number}
}

func TestTheGroupsWithTwoStores(t *testing.T) {
	r := start(t)
	t.Run("one store loses a record", func(t *testing.T) { oneStoreLosesARecord(t, r) })
	t.Run("both stores lose a record", func(t *testing.T) { bothStoresLoseARecord(t, r) })
	t.Run("the newest record is lost", func(t *testing.T) { newestRecordIsLost(t, r) })
	t.Run("the minute pass", func(t *testing.T) { passMakesBothAlike(t, r) })
	t.Run("a repair that may give no number", func(t *testing.T) { repairGivesNoNumber(t, r) })
	t.Run("a good value cannot be put back", func(t *testing.T) { goodValueCannotBePutBack(t, r) })
	t.Run("nobody may serve", func(t *testing.T) { passLeavesWhatNobodyServes(t, r) })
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
				for numbered, number := range map[string]uint64{"": 1, " without a number": 0} {
					t.Run(key+numbered+" of "+bucket+" "+damage, func(t *testing.T) {
						s := newGroupScene(t, r)
						s.writesBoth(onListener(0))
						s.writesBoth(onService(number))
						s.opens()
						s.reads("at first", roleservice.SideService, roleservice.SideService, false)
						does(s, bucket, key)
						s.reads("then", roleservice.SideService, roleservice.SideService, true)
						s.logged(bucket, key)
						s.passes("after it", false)
						s.reads("after the pass", roleservice.SideService, roleservice.SideService, false)
						s.holdBoth("after the pass", key, text(t, key, onService(number)))
					})
				}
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
				before := s.lastOfBoth()
				s.reads("then", small, roleservice.SideMissing, !forget)
				s.passes("after it", !forget)
				s.reads("after the pass", small, roleservice.SideMissing, !forget)
				if after := s.lastOfBoth(); after != before {
					t.Errorf("the pass wrote: the streams went from %v to %v", before, after)
				}
			})
		}
	}
}

func newestRecordIsLost(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	for _, bucket := range bothBuckets {
		t.Run("it was in "+bucket+" alone", func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(1))
			s.writes(bucket, key, onService(2))
			s.opens()
			s.reads("at first", roleservice.SideListener, roleservice.SideService, true)
			s.deletes(bucket, key)
			s.opens()
			before := s.lastOfBoth()
			s.reads("over the next connection", roleservice.SideListener, roleservice.SideMissing, true)
			s.passes("after it", true)
			if after := s.lastOfBoth(); after != before {
				t.Errorf("the pass wrote: the streams went from %v to %v", before, after)
			}

			restored := onListener(1)
			restored.RestoredAt = time.Now().Truncate(time.Millisecond).UTC()
			s.writes(firstBucket, key, restored)
			s.reads("with a later restore", roleservice.SideListener, roleservice.SideListener, true)
			s.passes("with a later restore", false)
			s.holdBoth("with a later restore", key, text(t, key, restored))
		})
	}
}

func passMakesBothAlike(t *testing.T, r *rig) {
	noted := time.Now().Add(-time.Hour).Truncate(time.Millisecond).UTC()
	loses := func(g roles.Group) roles.Group { g.LeasesLostAt = noted; return g }
	restores := func(g roles.Group) roles.Group { g.RestoredAt = noted; return g }
	const key = bus.RoleGroupRest
	for name, c := range map[string]struct {
		first, second roles.Group
		want          roles.Group
		renumbered    bool
	}{
		"a writer stopped between its two writes":               {first: onService(2), second: onListener(1), want: onService(2)},
		"a person wrote a move into the first store":            {first: roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: noted, Number: 2}, second: onListener(1), want: roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, StartedAt: noted, Number: 2}},
		"the copy alone has the later record":                   {first: onListener(1), second: onService(2), want: onService(2)},
		"the first store notes a loss without a number":         {first: loses(onService(0)), second: onService(0), want: loses(onService(0))},
		"the copy notes a loss without a number":                {first: onService(0), second: loses(onService(0)), want: loses(onService(0))},
		"the copy notes a loss without the number of the other": {first: onService(5), second: loses(onService(0)), want: loses(onService(0)), renumbered: true},
		"each store notes something of its own":                 {first: loses(onService(0)), second: restores(onService(0)), want: loses(restores(onService(0))), renumbered: true},
		"the lower number notes a loss":                         {first: onService(5), second: loses(onListener(4)), want: loses(onService(0)), renumbered: true},
		"the copy alone has a number":                           {first: onService(0), second: onService(3), want: onService(3)},
		"the copy alone has a number, and another side":         {first: onListener(0), second: onService(3), want: onService(3)},
		"the copy alone has a number, and the other a loss":     {first: loses(onService(0)), second: onService(3), want: loses(onService(0)), renumbered: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(0))
			s.writes(firstBucket, key, c.first)
			s.writes(copyBucket, key, c.second)
			s.opens()
			from := time.Now().Unix()
			side := map[roles.GroupSide]roleservice.Side{roles.GroupService: roleservice.SideService, roles.GroupMoving: roleservice.SideMoving}[c.want.Side]
			s.reads("at first", roleservice.SideListener, side, true)
			if got, err := s.stores.Groups.Read(testwait.Context(t)); err != nil || !got.Rest.LeasesLostAt.Equal(c.want.LeasesLostAt) || !got.Rest.RestoredAt.Equal(c.want.RestoredAt) {
				t.Errorf("before the pass the times are those of %+v (%v), want those of %+v", got.Rest, err, c.want)
			}
			s.passes("after it", false)
			s.reads("after the pass", roleservice.SideListener, side, false)
			if c.renumbered {
				record, err := roles.DecodeGroup(key, []byte(s.stored(firstBucket, key)))
				if err != nil {
					t.Fatal(err)
				}
				if record.Number < uint64(from) || record.Number > uint64(time.Now().Unix()) {
					t.Errorf("the new record has the number %d, want the time in seconds, %d or a little more", record.Number, from)
				}
				c.want.Number = record.Number
			}
			s.holdBoth("after the pass", key, text(t, key, c.want))
			before := s.lastOfBoth()
			s.passes("later", false)
			if after := s.lastOfBoth(); after != before {
				t.Errorf("the next pass wrote again: the streams went from %v to %v", before, after)
			}
		})
	}
	for ahead, writes := range map[time.Duration]bool{11 * time.Second: false, -11 * time.Second: false, 10 * time.Second: true, -10 * time.Second: true} {
		t.Run(fmt.Sprintf("with a clock that is %s ahead", ahead), func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onListener(1))
			s.writes(firstBucket, key, onService(5))
			s.writes(copyBucket, key, loses(onService(4)))
			s.opens()
			now := time.Now()
			clock := func() time.Time { return now }
			stores := storetest.NewWorldOn(clock).Stores()
			stores.Groups = groupsAt{s.stores.Groups, now.Add(-ahead)}
			before := s.lastOfBoth()
			err := roleservice.New(stores, roleservice.Options{Now: clock, Logger: slog.New(slog.DiscardHandler), Signals: s.signals}).Pass(testwait.Context(t))
			after := s.lastOfBoth()
			if (err == nil) != writes || (after[0] != before[0]) != writes || (after[1] != before[1]) != writes {
				t.Errorf("Pass = %v, and the streams went from %v to %v, want a write in each: %t", err, before, after, writes)
			}
			s.says("after the pass", !writes)
		})
	}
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
		ahead := func() time.Time { return time.Now().Add(time.Hour) }
		stores := storetest.NewWorldOn(ahead).Stores()
		stores.Groups = s.stores.Groups
		before := s.lastOfBoth()
		if err := roleservice.New(stores, roleservice.Options{Now: ahead, Logger: slog.New(slog.DiscardHandler), Signals: s.signals}).Pass(testwait.Context(t)); err == nil || s.lastOfBoth() != before {
			t.Errorf("with a clock that is an hour ahead Pass = %v, and the streams went from %v to %v, want an error and no write", err, before, s.lastOfBoth())
		}
		if err := s.engine.Pass(testwait.Context(t)); err == nil {
			t.Error("a pass is whole although nobody can say who serves the small group")
		}
		s.holdBoth("after the pass", key, text(t, key, onService(2)))
	})
	t.Run("the last number is above the time", func(t *testing.T) {
		s := newGroupScene(t, r)
		const high = 1 << 40
		s.writesBoth(onListener(0))
		s.writes(firstBucket, key, onService(high))
		s.writes(copyBucket, key, loses(onService(3)))
		s.opens()
		s.passes("after it", false)
		s.holdBoth("after the pass", key, text(t, key, loses(onService(high+1))))
	})
	t.Run("a stored text that is spelled otherwise is copied as it is", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(onListener(0))
		var spaced bytes.Buffer
		if err := json.Indent(&spaced, []byte(text(t, key, onService(2))), "", " "); err != nil {
			t.Fatal(err)
		}
		s.put(t, firstBucket, key, spaced.Bytes())
		s.opens()
		s.passes("after it", false)
		s.holdBoth("after the pass", key, spaced.String())
	})
	t.Run("another write comes first", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(onListener(0))
		s.writes(firstBucket, key, onService(5))
		s.writes(copyBucket, key, loses(onService(4)))
		operators := onListener(6)
		relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+firstBucket+"."+key, func(data []byte) ([]byte, error) {
			if s.stored(firstBucket, key) != text(t, key, operators) {
				s.writes(firstBucket, key, operators)
			}
			return data, nil
		})
		if err := s.tries(relay.URL()); err != nil {
			t.Fatal(err)
		}
		if err := s.stores.Groups.MakeWhole(testwait.Context(t)); err != nil {
			t.Errorf("a write that comes second is an error: %v", err)
		}
		if first, second := s.stored(firstBucket, key), s.stored(copyBucket, key); first != text(t, key, operators) || second != text(t, key, loses(onService(4))) {
			t.Errorf("the first store holds %s and the copy %s, want the other write alone", first, second)
		}
	})
}

func repairGivesNoNumber(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	lost := func(g roles.Group) roles.Group {
		g.LeasesLostAt = time.Now().Add(-time.Hour).Truncate(time.Millisecond).UTC()
		return g
	}
	t.Run("while one store is silent", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.writesBoth(lost(onListener(6)))
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+groupsStream)
		if err := s.tries(relay.URL()); err != nil {
			t.Fatal(err)
		}
		s.reads("at first", roleservice.SideListener, roleservice.SideListener, false)
		s.writesBoth(onListener(7))
		s.reads("with records that leave the loss out", roleservice.SideListener, roleservice.SideListener, false)
		s.writes(firstBucket, key, onService(8))
		relay.Arm(1000)
		if err := s.stores.Groups.MakeWhole(testwait.Context(t)); err != nil {
			t.Error(err)
		}
		if got, want := s.stored(copyBucket, key), text(t, key, onListener(7)); got != want {
			t.Errorf("the other store's old record is now %s, want %s", got, want)
		}
		relay.Arm(0)
		s.reads("once it answers", roleservice.SideListener, roleservice.SideService, true)
	})
	t.Run("with a clock that is far from the stores'", func(t *testing.T) {
		s := newGroupScene(t, r)
		s.seen = rolestore.NewSeen(func() time.Time { return time.Now().Add(time.Hour) })
		s.writesBoth(onListener(1))
		s.writes(firstBucket, key, onService(5))
		s.writes(copyBucket, key, lost(onService(4)))
		s.writes(firstBucket, bus.RoleGroupSmall, onService(2))
		s.opens()
		if err := s.stores.Groups.MakeWhole(testwait.Context(t)); err != nil {
			t.Error(err)
		}
		if got, want := s.stored(firstBucket, key), text(t, key, onService(5)); got != want {
			t.Errorf("the record that needs a new number is now %s, want %s", got, want)
		}
		s.holdBoth("without a new number", bus.RoleGroupSmall, text(t, bus.RoleGroupSmall, onService(2)))
	})
}

func goodValueCannotBePutBack(t *testing.T, r *rig) {
	const key = bus.RoleGroupRest
	s := newGroupScene(t, r)
	s.writesBoth(onService(1))
	s.writes(firstBucket, key, onService(8))
	s.spoil(t, groupsStream, key, "an error")
	s.writes(copyBucket, key, onListener(7))
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+firstBucket+"."+key)
	if err := s.tries(relay.URL()); err != nil {
		t.Fatal(err)
	}
	relay.Arm(1000)
	s.reads("while the write gets no answer", roleservice.SideService, roleservice.SideMissing, true)
	relay.Arm(0)
	s.reads("once it does", roleservice.SideService, roleservice.SideService, true)
}

type groupsAt struct {
	roleservice.GroupRecords
	at time.Time
}

func (g groupsAt) Read(ctx context.Context) (roleservice.Groups, error) {
	answer, err := g.GroupRecords.Read(ctx)
	answer.StoreTime = g.at
	return answer, err
}

func passLeavesWhatNobodyServes(t *testing.T, r *rig) {
	started := time.Now().Truncate(time.Millisecond)
	const key = bus.RoleGroupRest
	record := func(g roles.Group) string { return text(t, key, g) }
	for name, c := range map[string]struct{ first, second string }{
		"two sides under one number":                   {record(onService(3)), record(onListener(3))},
		"two sides without a number":                   {record(onService(0)), record(onListener(0))},
		"a move began under one number":                {record(roles.Group{Side: roles.GroupService, StartedAt: started, Number: 3}), record(onService(3))},
		"the copy alone has a number and the listener": {record(onService(0)), record(onListener(3))},
		"a later release wrote the first store":        {`{"v":2,"side":"service"}`, record(onService(3))},
		"a later release wrote the copy":               {record(onService(3)), `{"v":2,"side":"listener","what":"else"}`},
	} {
		t.Run(name, func(t *testing.T) {
			s := newGroupScene(t, r)
			s.writesBoth(onService(1))
			s.put(t, firstBucket, key, []byte(c.first))
			s.put(t, copyBucket, key, []byte(c.second))
			s.opens()
			before := s.lastOfBoth()
			s.reads("at first", roleservice.SideService, roleservice.SideMissing, true)
			s.passes("after it", true)
			s.reads("after the pass", roleservice.SideService, roleservice.SideMissing, true)
			if after := s.lastOfBoth(); after != before {
				t.Errorf("the pass wrote: the streams went from %v to %v", before, after)
			}
		})
	}
}

func laterReleaseWritesIntoANewStore(t *testing.T, r *rig) {
	for _, stream := range []string{groupsStream, copyStream} {
		t.Run(stream, func(t *testing.T) {
			s := newGroupScene(t, r)
			for range 4 {
				s.writesBoth(onService(0))
			}
			s.opens()
			s.reads("at first", roleservice.SideService, roleservice.SideService, false)
			r.lose(t, stream)
			s.put(t, strings.TrimPrefix(stream, "KV_"), bus.RoleGroupRest, []byte(`{"v":2,"side":"listener"}`))
			before := s.last(t, stream)
			s.reads("then", roleservice.SideService, roleservice.SideMissing, true)
			if err := s.stores.Groups.MakeWhole(testwait.Context(t)); err != nil {
				t.Error(err)
			}
			s.reads("after a repair", roleservice.SideService, roleservice.SideMissing, true)
			if after := s.stored(strings.TrimPrefix(stream, "KV_"), bus.RoleGroupRest); after != `{"v":2,"side":"listener"}` {
				t.Errorf("the record of the later release at %d is now %s", before, after)
			}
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
			s.passes("once it is there again", false)
			s.reads("then", roleservice.SideService, roleservice.SideService, false)
			for _, key := range bothGroups {
				s.holdBoth("then", key, text(t, key, onService(1)))
			}
		})
		for numbered, number := range map[string]uint64{"with a number": 7, "without a number": 0} {
			t.Run(stream+" is made again under a service that runs, and the records are "+numbered, func(t *testing.T) {
				s := newGroupScene(t, r)
				for range 4 {
					s.writesBoth(onService(number))
				}
				s.opens()
				s.reads("at first", roleservice.SideService, roleservice.SideService, false)
				r.lose(t, stream)
				s.reads("while it is empty", roleservice.SideService, roleservice.SideService, true)
				s.passes("once it is empty", false)
				s.reads("after the pass", roleservice.SideService, roleservice.SideService, false)
				for _, key := range bothGroups {
					if first, second := s.stored(firstBucket, key), s.stored(copyBucket, key); first != second || first == "" {
						t.Errorf("then %s is %q in the first store and %q in the copy", key, first, second)
					}
				}
			})
		}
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
			s.passes("after it", true)
			if last := r.last(t, stream); last != 0 {
				t.Errorf("the pass wrote into a store that loses values: it is at %d", last)
			}
			r.lose(t, stream)
			s.passes("with the right settings", false)
			s.reads("with the right settings", roleservice.SideService, roleservice.SideService, false)
		})
	}
}

func recordsAreUnwritten(t *testing.T, r *rig) {
	s := newGroupScene(t, r)
	s.writesBoth(onService(1))
	s.opens()
	rolestoretest.Delete(t, r.conn, groupsStream)
	config := rolestoretest.Configs()[groupsStream]
	config.Metadata = map[string]string{topology.RoleGroupKeysMetadataKey: topology.RoleGroupKeysUnwritten}
	rolestoretest.Make(t, r.cluster, r.conn, config)

	s.reads("under a service that runs", roleservice.SideService, roleservice.SideService, true)
	s.passes("under a service that runs", true)
	if last := r.last(t, groupsStream); last != 0 {
		t.Errorf("the pass wrote into a store that somebody installs: it is at %d", last)
	}
	next := &groupScene{T: t, rig: r, seen: s.seen, signals: s.signals, registry: s.registry, log: s.log}
	for _, word := range []string{topology.RoleGroupKeysMetadataKey, topology.RoleGroupKeysUnwritten, firstBucket} {
		if err := next.tries(r.cluster.URL()); err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("Open says %v, want an error that says %q", err, word)
		}
	}
	info, err := r.js.StreamInfo(groupsStream)
	if err != nil {
		t.Fatal(err)
	}
	delete(info.Config.Metadata, topology.RoleGroupKeysMetadataKey)
	testnats.UpdateStream(t, r.js, info.Config)
	next.opens()
	next.passes("once the word is gone", false)
	next.reads("once the word is gone", roleservice.SideService, roleservice.SideService, false)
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
