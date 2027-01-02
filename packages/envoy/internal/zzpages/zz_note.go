package main

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type shared struct {
	read func(context.Context) error
	mu   sync.Mutex
	now  *call
	next *call
	sent atomic.Int64
}

type call struct {
	done chan struct{}
	err  error
}

func (s *shared) ask(ctx context.Context) error {
	s.mu.Lock()
	var mine *call
	switch {
	case s.now == nil:
		mine = &call{done: make(chan struct{})}
		s.now = mine
		go s.run(mine)
	case s.next == nil:
		s.next = &call{done: make(chan struct{})}
		mine = s.next
	default:
		mine = s.next
	}
	s.mu.Unlock()
	select {
	case <-mine.done:
		return mine.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *shared) run(c *call) {
	for c != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		s.sent.Add(1)
		c.err = s.read(ctx)
		cancel()
		close(c.done)
		s.mu.Lock()
		c, s.next = s.next, nil
		s.now = c
		s.mu.Unlock()
	}
}

type actKey struct{}

type act struct {
	asks []*shared
	wait *series
	once sync.Once
}

type guarded struct{ roleservice.Bucket }

func (b guarded) Read(ctx context.Context, key string) (roleservice.Record, error) {
	record, err := b.Bucket.Read(ctx, key)
	a, _ := ctx.Value(actKey{}).(*act)
	if err != nil || a == nil {
		return record, err
	}
	a.once.Do(func() {
		began := time.Now()
		for _, s := range a.asks {
			if err = s.ask(ctx); err != nil {
				break
			}
		}
		if len(a.asks) > 0 {
			a.wait.add(time.Since(began), err != nil)
		}
	})
	return record, err
}

func opensKV(ctx context.Context, conn *nats.Conn, bucket string) (bus.KeyValue, error) {
	js, err := bus.JetStreamOn(conn)
	if err != nil {
		return bus.KeyValue{}, err
	}
	return bus.OpenKeyValue(ctx, conn, js, bucket)
}

func readsNote(kv bus.KeyValue, key string) func(context.Context) error {
	return func(ctx context.Context) error {
		entry, err := kv.ReadFromLeader(ctx, key)
		if err != nil {
			return err
		}
		_, err = roles.DecodeGroup(key, entry.Value)
		return err
	}
}

func readsCutoff(kv bus.KeyValue, key string) func(context.Context) error {
	return func(ctx context.Context) error {
		entry, err := kv.ReadFromLeader(ctx, key)
		if err == nil && entry.Kind == bus.LeaderPut {
			return fmt.Errorf("a cutoff stands")
		}
		return err
	}
}

func longest() ([]byte, int, error) {
	var names []string
	var last []byte
	for i := range 20000 {
		names = append(names, rolelease.Role{Project: project, Name: fmt.Sprintf("moved-role-%05d", i)}.Key())
		if i%100 != 99 {
			continue
		}
		raw, err := roles.EncodeGroup(bus.RoleGroupSmall, roles.Group{Side: roles.GroupService, Number: 2, Roles: names})
		if err != nil || len(raw) > 64<<10 {
			if last == nil {
				return nil, 0, fmt.Errorf("no long note: %d B, %w", len(raw), err)
			}
			return last, len(names) - 100, nil
		}
		last = raw
	}
	return last, len(names), nil
}

func (s spread) ms() string {
	return fmt.Sprintf("%.2f | %.2f | %.2f | %d | %d", 1000*s.P50, 1000*s.P99, 1000*s.Max, s.N, s.Bad)
}

func note(o options) error {
	s, err := o.load()
	if err != nil {
		return err
	}
	ctx, tally := context.Background(), newTally()
	conn, _, stores, signals, err := opened(ctx, o.urls[0], "zz-note", tally)
	if err != nil {
		return err
	}
	stores.Leases = guarded{stores.Leases}
	engine := engineOn(stores, signals, tally)
	groups, err := opensKV(ctx, conn, bus.RoleGroupsBucket)
	if err != nil {
		return err
	}
	leases, err := opensKV(ctx, conn, bus.RoleLeasesBucket)
	if err != nil {
		return err
	}
	rest, err := groups.ReadFromLeader(ctx, bus.RoleGroupRest)
	if err != nil {
		return err
	}
	long, names, err := longest()
	if err != nil {
		return err
	}
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	alone := func(what string, read func(context.Context) error) {
		all := &series{}
		for range 2000 {
			began := time.Now()
			err := read(ctx)
			all.add(time.Since(began), err != nil)
		}
		fmt.Printf("NOTE | one read alone: %s | 1 | %s |\n", what, all.spread().ms())
	}
	fmt.Println("NOTE | what | at once | median ms | p99 ms | worst ms | samples | failed |")
	alone(fmt.Sprintf("the note of the rest, %d B", len(rest.Value)), readsNote(groups, bus.RoleGroupRest))
	alone("a cutoff that is not there", readsCutoff(leases, "cutoff.rest-0"))
	if _, err := js.Publish("$KV."+bus.RoleGroupsBucket+"."+bus.RoleGroupSmall, long); err != nil {
		return err
	}
	if _, err := js.Publish("$KV."+bus.RoleGroupsCopyBucket+"."+bus.RoleGroupSmall, long); err != nil {
		return err
	}
	alone(fmt.Sprintf("the note of the small group with %d roles, %d B", names, len(long)), readsNote(groups, bus.RoleGroupSmall))

	quiet := byKind(s.Roles, "quiet")
	r := &replica{}
	r.now.Store(&live{conn, engine})
	if _, err := warm(ctx, r, quiet); err != nil {
		return err
	}
	tally.take()
	one := &shared{read: readsNote(groups, bus.RoleGroupRest)}
	large := &shared{read: readsNote(groups, bus.RoleGroupSmall)}
	cutoff := &shared{read: readsCutoff(leases, "cutoff.rest-0")}
	variants := []struct {
		name string
		asks []*shared
	}{
		{"as today", nil}, {"with the note", []*shared{one}}, {"with a cutoff that is not there, then the note", []*shared{cutoff, one}}, {"with the longest note", []*shared{large}},
	}
	var serial atomic.Int64
	run := fmt.Sprint(time.Now().UnixNano())
	probe := byKind(s.Roles, "probe")
	acts := []struct {
		name string
		do   func(context.Context) error
	}{
		{"send", func(ctx context.Context) error {
			n := serial.Add(1)
			ask, err := request(probe[int(n)%len(probe)], fmt.Sprintf("note-%s-%d", run, n), 1200)
			if err != nil {
				return err
			}
			answer, err := engine.Send(ctx, sender, ask)
			if err == nil && answer.Result != rolelease.SendDelivered && answer.Result != rolelease.SendStored {
				err = fmt.Errorf("send: %s %s", answer.Result, answer.Reason)
			}
			return err
		}},
		{"page", func(ctx context.Context) error {
			if answer := pageFor(ctx, r, quiet[rand.IntN(len(quiet))]); answer.Result != native.RoleCatchupResultPage {
				return fmt.Errorf("page: %s", answer.Result)
			}
			return nil
		}},
	}
	const rounds = 6
	block := o.limit / 100
	for _, a := range acts {
		for _, at := range []int{1, 16, 64, 256} {
			whole, waits := make([]series, len(variants)), make([]series, len(variants))
			asked := make([]int64, len(variants))
			for range rounds {
				order := rand.Perm(len(variants))
				for _, v := range order {
					before := count(variants[v].asks)
					var group sync.WaitGroup
					end := time.Now().Add(block)
					for range at {
						group.Go(func() {
							for time.Now().Before(end) {
								ctx := context.WithValue(ctx, actKey{}, &act{asks: variants[v].asks, wait: &waits[v]})
								began := time.Now()
								err := a.do(ctx)
								whole[v].add(time.Since(began), err != nil)
							}
						})
					}
					group.Wait()
					asked[v] += count(variants[v].asks) - before
				}
			}
			for v, variant := range variants {
				fmt.Printf("NOTE | %s %s | %d | %s |\n", a.name, variant.name, at, whole[v].spread().ms())
				if len(variant.asks) > 0 {
					fmt.Printf("NOTE |    of that, the wait for it (%d reads for %d acts) | %d | %s |\n", asked[v], whole[v].spread().N, at, waits[v].spread().ms())
				}
			}
		}
	}
	if causes := tally.take(); len(causes) > 0 {
		log.Printf("causes:\n      %s", listed(causes))
	}
	return nil
}

func count(asks []*shared) int64 {
	var n int64
	for _, s := range asks {
		n += s.sent.Load()
	}
	return n
}
