package main

import (
	"context"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	conditionalMethod           = "GET-IF"
	conditionalAgent            = "dispatch-loadgen-conditional"
	conditionalUnvalidatedAgent = "dispatch-loadgen-conditional-unvalidated"
)

type conditionalKey struct {
	route, path, person string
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
	if !rt.Conditional {
		return a.call(ctx, http.MethodGet, path, reader, nil), false
	}
	key := conditionalKey{route: rt.Name, path: path, person: reader.person}
	opts := sendOptions{userAgent: conditionalUnvalidatedAgent}
	if etag := a.conditional.validator(key); etag != "" {
		opts = sendOptions{ifNoneMatch: etag, userAgent: conditionalAgent}
	}
	res := a.send(ctx, http.MethodGet, path, reader, "", nil, "", opts)
	a.conditional.retain(key, res)
	return res, opts.ifNoneMatch != ""
}

const conditionalPrimeFile = "conditional-prime.json"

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
	if st.cfg.replay != nil || st.cfg.mixReplay != nil {
		return nil
	}
	type key struct {
		rt *route
		k  conditionalKey
	}
	var keys []key
	seen := map[conditionalKey]bool{}
	start := time.Unix(0, 0)
	ws := start.Add(st.cfg.warmup)
	we := ws.Add(st.cfg.duration)
	for _, p := range st.pops {
		plan := ratePlan(p.requests, start, ws, st.cfg.schedule)
		openLoopPlan(st.cfg.rngSeed, p.requestStream, plan, ws, we, func(r *rand.Rand, _ time.Time, _ bool) bool {
			rt, path, reader := st.requestRead(p, r)
			if k := (conditionalKey{route: rt.Name, path: path, person: reader.person}); rt.Conditional && !seen[k] {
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
		reader := kk.k.person
		if reader == "" {
			reader = "agent"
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
					res, validated := a.sendRoute(ctx, keys[i].rt, keys[i].k.path, who{person: keys[i].k.person})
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
	path := filepath.Join(st.cfg.out, conditionalPrimeFile)
	if err := writeIndentedJSON(path, out); err != nil {
		return err
	}
	st.lg.Printf("conditional priming (before the load's clock, not measured): %d GET-IF keys; first pass %s to %s statuses %v; second pass %s to %s, %d with a validator, statuses %v; %d keys hold no ETag; %s",
		out.Keys, out.Passes[0].Started.UTC().Format(time.RFC3339Nano), out.Passes[0].Ended.UTC().Format(time.RFC3339Nano), out.Passes[0].Statuses,
		out.Passes[1].Started.UTC().Format(time.RFC3339Nano), out.Passes[1].Ended.UTC().Format(time.RFC3339Nano), out.Passes[1].WithValidator, out.Passes[1].Statuses,
		out.MissingValidators, path)
	return nil
}
