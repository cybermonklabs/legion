package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

type live struct {
	conn   *nats.Conn
	engine *roleservice.Engine
}

type replica struct {
	now    atomic.Pointer[live]
	lost   atomic.Int64
	places chan struct{}
}

func (r *replica) keep(at int, open func() (*live, error)) {
	for {
		time.Sleep(100 * time.Millisecond)
		if !r.now.Load().conn.IsClosed() {
			continue
		}
		began, number := time.Now(), r.lost.Add(1)
		log.Printf("replica %d lost its connection, number %d", at, number)
		for {
			next, err := open()
			if err == nil {
				r.now.Store(next)
				log.Printf("replica %d is back after %s", at, time.Since(began).Round(time.Millisecond))
				break
			}
			log.Printf("replica %d: %v", at, err)
			time.Sleep(time.Second)
		}
	}
}

type result struct {
	Label   string `json:"label"`
	Layout  string `json:"layout"`
	Step    string `json:"step"`
	Roles   int    `json:"roles"`
	FirstOK int    `json:"first_ok"`
	FirstNo int    `json:"first_again"`
	FirstTO int    `json:"first_timed_out"`
	OK      int    `json:"ok"`
	No      int    `json:"again"`
	TO      int    `json:"timed_out"`
	Turned  int    `json:"turned_away"`
	Lost    int64  `json:"connections_lost"`
	Missing int    `json:"without_page"`
	Whole   float64
	Copies  spread         `json:"copies_of_page"`
	Page    spread         `json:"page"`
	Before  spread         `json:"before_list"`
	List    spread         `json:"list"`
	ListFor spread         `json:"list_waited"`
	Mail    spread         `json:"mail_part"`
	Outcome spread         `json:"outcome_part"`
	OneMail spread         `json:"one_mail_read"`
	OneOut  spread         `json:"one_outcome_read"`
	OneID   spread         `json:"one_identity"`
	Waited  int            `json:"mail_tries_given_up"`
	WaitOut int            `json:"outcome_tries_given_up"`
	Raw     [4]spread      `json:"raw_send"`
	Send    spread         `json:"engine_send"`
	Lease   spread         `json:"lease_read"`
	CPU     [3]float64     `json:"server_cpu_s"`
	Own     float64        `json:"replicas_cpu_s"`
	Read    [3]float64     `json:"server_read_gb"`
	Disk    [3]float64     `json:"server_disk_gb"`
	RSS     [3]float64     `json:"server_rss_gb"`
	API     int            `json:"api_inflight"`
	Slow    int            `json:"slow_warnings"`
	Dropped int            `json:"queue_drops"`
	Other   int            `json:"other_warnings"`
	Causes  map[string]int `json:"causes"`
}

func ladder(o options) error {
	s, err := o.load()
	if err != nil {
		return err
	}
	ctx := context.Background()
	tally := newTally()
	var meter atomic.Pointer[meters]
	meter.Store(&meters{mailTry: o.try})
	open := func(i int) (*live, error) {
		conn, _, stores, signals, err := opened(ctx, o.urls[i%len(o.urls)], fmt.Sprintf("zz-replica-%d", i), tally)
		if err != nil {
			return nil, err
		}
		mail := timedMail{Store: stores.Mail, now: meter.Load}
		if o.reads > 0 {
			mail.room = make(chan struct{}, o.reads)
		}
		if o.lists > 0 {
			mail.lists = make(chan struct{}, o.lists)
		}
		var outcomes chan struct{}
		if o.both > 0 {
			outcomes = make(chan struct{}, o.both)
			mail.room = outcomes
		}
		stores.Mail = mail
		stores.Outcomes = timedBucket{stores.Outcomes, meter.Load, true, outcomes}
		stores.Leases = timedBucket{stores.Leases, meter.Load, false, nil}
		return &live{conn, engineOn(stores, signals, tally)}, nil
	}
	make1 := func(i int) (*replica, error) {
		first, err := open(i)
		if err != nil {
			return nil, err
		}
		r := &replica{places: make(chan struct{}, o.places)}
		r.now.Store(first)
		go r.keep(i, func() (*live, error) { return open(i) })
		return r, nil
	}
	roles := byKind(s.Roles, o.layout)
	rand.New(rand.NewPCG(8535, 1)).Shuffle(len(roles), func(i, j int) { roles[i], roles[j] = roles[j], roles[i] })
	var replicas []*replica
	steps := strings.Split(o.steps, ",")
	wanted := 1
	if strings.Contains(o.steps, "2x") || strings.Contains(o.steps, "burst") {
		wanted = 2
	}
	for i := range wanted {
		r, err := make1(i)
		if err != nil {
			return err
		}
		replicas = append(replicas, r)
	}
	if o.warm {
		for i, r := range replicas {
			own := roles
			if i > 0 {
				own = odd(roles)
			}
			began := time.Now()
			failed, err := warm(ctx, r, own)
			if err != nil {
				return err
			}
			log.Printf("warm: replica %d knows the copies of %d %s roles after %s, %d pages asked again", i, len(own), o.layout, time.Since(began).Round(time.Second), failed)
			tally.take()
		}
	}
	probes, err := newProbes(ctx, o, s)
	if err != nil {
		return err
	}
	for _, step := range steps {
		time.Sleep(12 * time.Second)
		if err := drop(o); err != nil {
			return err
		}
		meter.Store(&meters{mailTry: o.try})
		r := one(ctx, o, step, roles, replicas, probes, meter.Load())
		r.Causes = tally.take()
		r.print()
	}
	return nil
}

func odd(roles []*role) []*role {
	var own []*role
	for i, r := range roles {
		if i%2 == 1 {
			own = append(own, r)
		}
	}
	return own
}

func pageFor(ctx context.Context, r *replica, of *role) native.RoleCatchupAnswer {
	return r.now.Load().engine.Page(ctx, holder(of.Session), native.RoleCatchupRequest{HeldRole: native.HeldRole{Role: of.Name, Project: project, HolderEpoch: of.Epoch}})
}

func warm(ctx context.Context, r *replica, roles []*role) (int64, error) {
	var group errgroup.Group
	var failed atomic.Int64
	group.SetLimit(24)
	for _, of := range roles {
		group.Go(func() error {
			for range 60 {
				if answer := pageFor(ctx, r, of); answer.Result == native.RoleCatchupResultPage {
					return nil
				} else if answer.Result != native.RoleCatchupResultUnavailable {
					return fmt.Errorf("page of %s: %s", of.Name, answer.Result)
				}
				failed.Add(1)
				time.Sleep(200 * time.Millisecond)
			}
			return fmt.Errorf("no page of %s while the memory fills", of.Name)
		})
	}
	return failed.Load(), group.Wait()
}

type waiting struct {
	at    int
	role  *role
	tries int
}

func one(ctx context.Context, o options, step string, roles []*role, replicas []*replica, probes *probes, m *meters) result {
	r := result{Label: o.label, Layout: o.layout, Step: step}
	burst := step == "burst"
	copies, each := 1, 0
	if before, after, two := strings.Cut(step, "x"); two {
		copies, _ = strconv.Atoi(before)
		each, _ = strconv.Atoi(after)
	} else if burst {
		copies = len(replicas)
	} else {
		each, _ = strconv.Atoi(step)
	}
	use := roles
	if !burst && each > 0 && each < 128 {
		use = roles[:min(len(roles), max(30, 25*each))]
	}
	if each == 0 && !burst {
		use = nil
	}
	r.Roles = len(use)
	before, own := o.usage(), usageOf(os.Getpid())
	slow, dropped, other := o.warnings()
	var lost int64
	for _, on := range replicas {
		lost -= on.lost.Load()
	}
	probes.begin(ctx)
	watched, watching := make(chan struct{}), sync.WaitGroup{}
	watching.Go(func() {
		began, looked := time.Now(), false
		for {
			select {
			case <-watched:
				return
			case <-time.After(time.Second):
				r.API = max(r.API, o.inflight())
				for i, p := range o.usage() {
					r.RSS[i] = max(r.RSS[i], float64(p.RSS)/1e9)
				}
				if !looked && time.Since(began) > 2500*time.Millisecond {
					looked = true
					log.Printf("stacks at %.1f s of step %s: %s", time.Since(began).Seconds(), step, o.stacks())
				}
			}
		}
	})
	began := time.Now()
	if len(use) == 0 {
		time.Sleep(20 * time.Second)
	} else {
		load(ctx, o, &r, use, replicas[:copies], each, burst, m)
	}
	r.Whole = time.Since(began).Seconds()
	for _, on := range replicas {
		lost += on.lost.Load()
	}
	r.Lost = lost
	close(watched)
	watching.Wait()
	probes.finish(&r)
	for i, p := range o.usage() {
		r.CPU[i] = (p.CPU - before[i].CPU).Seconds()
		r.Read[i], r.Disk[i] = float64(p.Read-before[i].Read)/1e9, float64(p.FromDisk-before[i].FromDisk)/1e9
	}
	r.Own = (usageOf(os.Getpid()).CPU - own.CPU).Seconds()
	slowNow, droppedNow, otherNow := o.warnings()
	r.Slow, r.Dropped, r.Other = slowNow-slow, droppedNow-dropped, otherNow-other
	r.OneMail, r.OneOut, r.OneID = m.mail.spread(), m.outcomes.spread(), m.identities.spread()
	r.List, r.Waited, r.WaitOut = m.lists.spread(), m.mailAgain.n, m.outcomeAgain.n
	r.ListFor = m.listWaits.spread()
	return r
}

func load(ctx context.Context, o options, r *result, use []*role, replicas []*replica, each int, burst bool, m *meters) {
	var pages, before, mails, outcomes, counts series
	var mu sync.Mutex
	var left sync.WaitGroup
	queues := make([]chan waiting, len(replicas))
	for i := range queues {
		queues[i] = make(chan waiting, len(use))
	}
	left.Add(len(use))
	stop, over := context.WithTimeout(ctx, o.limit)
	defer over()
	ask := func(at int, w waiting) {
		if stop.Err() != nil {
			mu.Lock()
			r.Missing++
			mu.Unlock()
			left.Done()
			return
		}
		on := replicas[at]
		if burst {
			select {
			case on.places <- struct{}{}:
			default:
				mu.Lock()
				r.Turned++
				mu.Unlock()
				time.AfterFunc(rolelease.RetryAfter, func() { queues[at] <- w })
				return
			}
		}
		t := &trace{}
		began := time.Now()
		answer := pageFor(context.WithValue(ctx, traceKey{}, t), on, w.role)
		took := time.Since(began)
		if burst {
			<-on.places
		}
		ok := answer.Result == native.RoleCatchupResultPage
		late := !ok && took >= roleservice.ActLimit-11*time.Second
		mu.Lock()
		switch {
		case ok:
			r.OK++
			if w.tries == 0 {
				r.FirstOK++
			}
		case late:
			r.TO++
			if w.tries == 0 {
				r.FirstTO++
			}
		default:
			r.No++
			if w.tries == 0 {
				r.FirstNo++
			}
		}
		mu.Unlock()
		pages.add(took, !ok)
		if ok {
			counts.add(time.Duration(len(answer.Copies))*time.Second, false)
			if !t.listed.IsZero() {
				before.add(t.listed.Add(-t.list).Sub(began), false)
			}
			if t.mail > 0 && !t.listed.IsZero() {
				mails.add(t.mailLast.Sub(t.listed), false)
				outcomes.add(began.Add(took).Sub(t.mailLast), false)
			}
			left.Done()
			return
		}
		w.tries++
		time.AfterFunc(max(time.Duration(answer.RetryAfterMs)*time.Millisecond, time.Second), func() { queues[at] <- w })
	}
	for i, of := range use {
		queues[i%len(replicas)] <- waiting{role: of}
	}
	done := make(chan struct{})
	for at := range replicas {
		if burst {
			go func() {
				for {
					select {
					case <-done:
						return
					case w := <-queues[at]:
						go ask(at, w)
					}
				}
			}()
			continue
		}
		for range each {
			go func() {
				for {
					select {
					case <-done:
						return
					case w := <-queues[at]:
						ask(at, w)
					}
				}
			}()
		}
	}
	left.Wait()
	close(done)
	r.Page, r.Before, r.Mail, r.Outcome, r.Copies = pages.spread(), before.spread(), mails.spread(), outcomes.spread(), counts.spread()
}

func (r result) print() {
	raw, _ := json.Marshal(r)
	fmt.Printf("JSON %s\n", raw)
	fmt.Printf("STEP %s %s %s: %d roles, first tries %d ok %d again %d timed out; all tries %d ok %d again %d timed out %d turned away; without a page %d; connections lost %d; last role after %.1f s\n",
		r.Label, r.Layout, r.Step, r.Roles, r.FirstOK, r.FirstNo, r.FirstTO, r.OK, r.No, r.TO, r.Turned, r.Missing, r.Lost, r.Whole)
	fmt.Printf("   page %s\n   before the list %s | wait for a place %s | list %s\n   copies' part %s\n   outcomes' part %s\n", r.Page, r.Before, r.ListFor, r.List, r.Mail, r.Outcome)
	fmt.Printf("   one mail read %s, tries given up %d\n   one outcome read %s, tries given up %d | identity %s\n   copies in a page %s\n",
		r.OneMail, r.Waited, r.OneOut, r.WaitOut, r.OneID, r.Copies)
	for n, s := range r.Raw {
		fmt.Printf("   raw send to stream %d %s\n", n, s)
	}
	fmt.Printf("   engine send %s\n   lease read %s\n", r.Send, r.Lease)
	fmt.Printf("   the replicas and the probes: CPU s %.1f\n", r.Own)
	fmt.Printf("   servers: CPU s %.1f, read GB %.2f, from disk GB %.2f, most RSS GB %.1f, API waiting %d, slow warnings %d, queue drops %d, other warnings %d\n",
		r.CPU, r.Read, r.Disk, r.RSS, r.API, r.Slow, r.Dropped, r.Other)
	if len(r.Causes) > 0 {
		fmt.Printf("   causes:\n      %s\n", listed(r.Causes))
	}
}

type probes struct {
	o      options
	js     *nats.Conn
	engine *roleservice.Engine
	leases roleservice.Bucket
	count  int
	roles  []*role
	raw    [4][]*role
	serial atomic.Int64
	run    string

	stop  context.CancelFunc
	tasks *sync.WaitGroup
	raws  [4]*series
	send  *series
	lease *series
}

func newProbes(ctx context.Context, o options, s *state) (*probes, error) {
	conn, err := connect(o.urls[2], "zz-probe-raw")
	if err != nil {
		return nil, err
	}
	quiet := newTally()
	_, _, stores, signals, err := opened(ctx, o.urls[2], "zz-probe", quiet)
	if err != nil {
		return nil, err
	}
	p := &probes{o: o, js: conn, engine: engineOn(stores, signals, quiet), leases: stores.Leases, count: s.Leases, roles: byKind(s.Roles, "probe"), run: fmt.Sprint(time.Now().UnixNano())}
	for _, r := range p.roles {
		p.raw[r.Stream] = append(p.raw[r.Stream], r)
	}
	for n := range p.raw {
		if len(p.raw[n]) == 0 {
			return nil, fmt.Errorf("no probe role lies in stream %d", n)
		}
	}
	return p, nil
}

func (p *probes) every(ctx context.Context, rate int, into *series, act func(context.Context) error) {
	p.tasks.Go(func() {
		ticks := time.NewTicker(time.Second / time.Duration(rate))
		defer ticks.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks.C:
				p.tasks.Go(func() {
					began := time.Now()
					err := act(context.Background())
					into.add(time.Since(began), err != nil)
				})
			}
		}
	})
}

func (p *probes) begin(ctx context.Context) {
	ctx, p.stop = context.WithCancel(ctx)
	p.tasks, p.send, p.lease = &sync.WaitGroup{}, &series{}, &series{}
	for n := range p.raws {
		p.raws[n] = &series{}
		p.every(ctx, p.o.rawRate, p.raws[n], func(ctx context.Context) error { return p.sendRaw(ctx, n) })
	}
	p.every(ctx, p.o.rawRate, p.send, func(ctx context.Context) error {
		serial := p.serial.Add(1)
		ask, err := request(p.roles[int(serial)%len(p.roles)], fmt.Sprintf("probe-%s-%d", p.run, serial), 1200)
		if err != nil {
			return err
		}
		answer, err := p.engine.Send(ctx, sender, ask)
		if err == nil && answer.Result != rolelease.SendStored && answer.Result != rolelease.SendDelivered {
			err = fmt.Errorf("send: %s %s", answer.Result, answer.Reason)
		}
		return err
	})
	p.every(ctx, 50, p.lease, func(ctx context.Context) error {
		record, err := p.leases.Read(ctx, rolelease.Role{Project: project, Name: leaseName(rand.IntN(p.count))}.Key())
		if err == nil && !record.Found {
			err = fmt.Errorf("no lease")
		}
		return err
	})
}

func (p *probes) sendRaw(ctx context.Context, n int) error {
	serial := p.serial.Add(1)
	ready, err := build(p.raw[n][int(serial)%len(p.raw[n])], fmt.Sprintf("raw-%s-%d", p.run, serial), 1200)
	if err != nil {
		return err
	}
	if want := topology.RoleMailStream(n).Prefix(); !strings.HasPrefix(ready.msg.Subject, want) {
		return fmt.Errorf("%s is not under %s", ready.msg.Subject, want)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reply, err := p.js.RequestMsgWithContext(ctx, ready.msg)
	if err != nil {
		return err
	}
	if strings.Contains(string(reply.Data), `"error"`) {
		return fmt.Errorf("refused: %s", reply.Data)
	}
	return nil
}

func (p *probes) finish(r *result) {
	p.stop()
	p.tasks.Wait()
	for n := range p.raws {
		r.Raw[n] = p.raws[n].spread()
	}
	r.Send, r.Lease = p.send.spread(), p.lease.spread()
}
