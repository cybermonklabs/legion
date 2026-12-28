package main

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	conditionalMethod           = "GET-IF"
	conditionalAgent            = "dispatch-loadgen-conditional"
	conditionalUnvalidatedAgent = "dispatch-loadgen-conditional-unvalidated"
	treesAgent                  = "dispatch-loadgen-trees"
)

type conditionalKey struct {
	route, path string
	reader      who
}

type conditionalReads struct {
	mu    sync.Mutex
	etags map[conditionalKey]string
}

func (c *conditionalReads) validator(k conditionalKey) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.etags[k]
}

func (c *conditionalReads) retain(k conditionalKey, res callResult) {
	if res.err != nil || (res.status/100 != 2 && res.status != http.StatusNotModified) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case res.etag != "":
		if c.etags == nil {
			c.etags = map[conditionalKey]string{}
		}
		c.etags[k] = res.etag
	case res.status != http.StatusNotModified:
		delete(c.etags, k)
	}
}

func (a *api) sendRoute(ctx context.Context, rt *route, path string, reader who) (callResult, bool) {
	form := rt.form
	if form != nil && rt.value != "" {
		copy := *form
		_, query, _ := strings.Cut(path, "?")
		values, _ := url.ParseQuery(query)
		copy.userAgent += "/" + values.Get("offset") + "/" + strconv.FormatInt(form.pager.total.Load(), 10) + "/" + values.Get("limit")
		form = &copy
	}
	if !rt.Conditional {
		if form != nil {
			return a.callForm(ctx, path, reader, form), false
		}
		headers := callHeaders{trees: rt.Trees}
		if rt.Trees {
			headers.userAgent = treesAgent
		}
		return a.callRawWithHeaders(ctx, http.MethodGet, path, reader, "", nil, headers), false
	}
	if reader.person != "" {
		reader.token = ""
	}
	key := conditionalKey{route: rt.Name, path: path, reader: reader}
	headers := callHeaders{userAgent: conditionalUnvalidatedAgent, trees: rt.Trees, form: form}
	if etag := a.conditional.validator(key); etag != "" {
		headers.ifNoneMatch, headers.userAgent = etag, conditionalAgent
	}
	res := a.callRawWithHeaders(ctx, http.MethodGet, path, reader, "", nil, headers)
	a.conditional.retain(key, res)
	return res, headers.ifNoneMatch != ""
}

type conditionalPrime struct {
	Keys              int                    `json:"keys"`
	Passes            [2]conditionalPass     `json:"passes"`
	MissingValidators int                    `json:"missing_validators"`
	Reads             []conditionalPrimeRead `json:"reads"`
}

type conditionalPass struct {
	Started         time.Time      `json:"started"`
	Ended           time.Time      `json:"ended"`
	WithValidator   int            `json:"with_validator"`
	Statuses        map[string]int `json:"statuses"`
	TransportErrors int            `json:"transport_errors"`
}

type conditionalPrimeRead struct {
	Route         string    `json:"route"`
	Path          string    `json:"path"`
	Reader        string    `json:"reader"`
	Status        [2]int    `json:"status"`
	SentValidator [2]bool   `json:"sent_validator"`
	Errors        [2]string `json:"errors,omitzero"`
	Retained      bool      `json:"retained"`
}

func (a *api) primeConditionalRoutes(ctx context.Context, st *step) error {
	type key struct {
		rt *route
		k  conditionalKey
	}
	var keys []key
	seen := map[conditionalKey]bool{}
	if !slices.ContainsFunc(st.pops, func(p *population) bool {
		return slices.ContainsFunc(p.routes.Routes, func(rt route) bool { return rt.Conditional })
	}) {
		return nil
	}
	simulation := &step{cfg: st.cfg}
	simulation.openWindow(time.Unix(0, 0))
	for _, live := range st.pops {
		p := *live
		p.routes = routesForPriming(live.routes)
		picker := simulation.newRequestPicker(&p)
		openLoopPlan(st.cfg.rngSeed, p.requestStream, simulation.requestPlan(&p), simulation.winStart, simulation.winEnd, func(r *rand.Rand, at time.Time, _ bool) bool {
			rt, path, _ := picker.pick(r, at)
			reader := st.cfg.requestIdentity(rt, r)
			if k := (conditionalKey{route: rt.Name, path: path, reader: reader}); rt.Conditional && !seen[k] {
				seen[k] = true
				keys = append(keys, key{rt: rt, k: k})
			}
			return true
		})
	}
	if len(keys) == 0 {
		return nil
	}
	out := conditionalPrime{Keys: len(keys), Reads: make([]conditionalPrimeRead, len(keys))}
	for i, kk := range keys {
		reader := kk.k.reader.person
		if reader == "" {
			reader = "agent"
			if kk.k.reader.token != "" {
				reader = "token"
				for login, token := range st.cfg.tokens {
					if token == kk.k.reader.token {
						reader += ":" + login
						break
					}
				}
			}
		}
		out.Reads[i] = conditionalPrimeRead{Route: kk.rt.Name, Path: kk.k.path, Reader: reader}
	}
	for pass := range out.Passes {
		pr := &out.Passes[pass]
		pr.Started = time.Now()
		work := make(chan int)
		var wg sync.WaitGroup
		for range min(8, len(keys)) {
			wg.Go(func() {
				for i := range work {
					res, validated := a.sendRoute(ctx, keys[i].rt, keys[i].k.path, keys[i].k.reader)
					rec := &out.Reads[i]
					rec.Status[pass], rec.SentValidator[pass] = res.status, validated
					if res.err != nil {
						rec.Errors[pass] = res.err.Error()
					}
				}
			})
		}
		for i := range keys {
			work <- i
		}
		close(work)
		wg.Wait()
		pr.Ended = time.Now()
		pr.Statuses = map[string]int{}
		for _, rec := range out.Reads {
			pr.Statuses[strconv.Itoa(rec.Status[pass])]++
			if rec.SentValidator[pass] {
				pr.WithValidator++
			}
			if rec.Errors[pass] != "" {
				pr.TransportErrors++
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	for i, kk := range keys {
		out.Reads[i].Retained = a.conditional.validator(kk.k) != ""
		if !out.Reads[i].Retained {
			out.MissingValidators++
		}
	}
	path := filepath.Join(st.cfg.out, "conditional-prime.json")
	if err := writePGJSON(path, out); err != nil {
		return err
	}
	st.lg.Printf("conditional priming (before the load's clock, not measured): %d GET-IF keys; first pass %s to %s statuses %v; second pass %s to %s, %d with a validator, statuses %v; %d keys hold no ETag; %s",
		out.Keys, out.Passes[0].Started.UTC().Format(time.RFC3339Nano), out.Passes[0].Ended.UTC().Format(time.RFC3339Nano), out.Passes[0].Statuses,
		out.Passes[1].Started.UTC().Format(time.RFC3339Nano), out.Passes[1].Ended.UTC().Format(time.RFC3339Nano), out.Passes[1].WithValidator, out.Passes[1].Statuses,
		out.MissingValidators, path)
	return nil
}

func routesForPriming(mix routeMix) routeMix {
	mix.Routes = slices.Clone(mix.Routes)
	for i := range mix.Routes {
		rt := &mix.Routes[i]
		if rt.cursor != nil {
			live := rt.cursor
			rt.cursor = newChangedAfterLine(live.seed)
			rt.cursor.next.Store(live.next.Load())
		}
		if rt.form != nil {
			form := *rt.form
			if live := form.pager; live != nil {
				live.mu.Lock()
				form.pager = &formPager{key: live.key, start: live.start, stride: live.stride, shift: live.shift}
				form.pager.next.Store(live.next.Load())
				form.pager.total.Store(live.total.Load())
				live.mu.Unlock()
			}
			rt.form = &form
		}
		if rt.cycle != nil {
			cycle := *rt.cycle
			cycle.routes = routesForPriming(routeMix{Routes: cycle.routes}).Routes
			rt.cycle = &cycle
		}
	}
	return mix
}
