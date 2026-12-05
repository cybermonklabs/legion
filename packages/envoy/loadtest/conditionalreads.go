package main

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	// conditionalMethod is the route-mix method of a conditional read (routes.go).
	conditionalMethod = "GET-IF"
	// conditionalAgent is the User-Agent of a GET-IF read that sends a retained ETag as
	// If-None-Match. Dispatch's access line records it as user_agent, and route-cost counts only
	// these reads as the route's warm conditional reads.
	conditionalAgent = "dispatch-loadgen-conditional"
	// conditionalUnvalidatedAgent is the User-Agent of a GET-IF read with no ETag to send: the
	// first read of its reader and URL, which priming makes before the window, or one after an
	// answer that carried no ETag. route-cost counts these apart and never as warm reads.
	conditionalUnvalidatedAgent = "dispatch-loadgen-conditional-unvalidated"
)

// conditionalKey is what one retained ETag belongs to: a GET-IF route, the URL it rendered and
// the person it read as ("" for the agent bearer of the api that holds it). Another reader, URL
// or route never sends it.
type conditionalKey struct {
	route, path, person string
}

// conditionalReads are the ETags one api's GET-IF reads retained.
type conditionalReads struct {
	mu    sync.Mutex
	etags map[conditionalKey]string
}

func (c *conditionalReads) validator(k conditionalKey) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.etags[k]
}

// retain keeps the ETag of the key's latest answer: a 2xx's ETag, or none when the 2xx carries
// none; a 304's ETag when it names one, else the ETag it confirmed. A transport error or any
// other status answered nothing about the resource and changes nothing.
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

// sendRoute sends one read of a route-mix route as reader. A GET route sends a plain GET. A
// GET-IF route sends the ETag of its reader's previous answer at the URL as If-None-Match, with
// User-Agent conditionalAgent; with no ETag to send it sends no If-None-Match and
// conditionalUnvalidatedAgent. It answers whether the read carried a validator.
func (a *api) sendRoute(ctx context.Context, rt *route, path string, reader who) (callResult, bool) {
	if !rt.Conditional {
		return a.call(ctx, http.MethodGet, path, reader, nil), false
	}
	key := conditionalKey{route: rt.Name, path: path, person: reader.person}
	headers := callHeaders{userAgent: conditionalUnvalidatedAgent}
	if etag := a.conditional.validator(key); etag != "" {
		headers = callHeaders{ifNoneMatch: etag, userAgent: conditionalAgent}
	}
	res := a.callRawWithHeaders(ctx, http.MethodGet, path, reader, "", nil, headers)
	a.conditional.retain(key, res)
	return res, headers.ifNoneMatch != ""
}

// conditionalPrime is conditional-prime.json: the priming of the step's GET-IF reads, which
// runs before the sessions register and before the load's clock starts, so nothing of it is
// measured. Keys are the readers and URLs the step's GET-IF arrivals draw (the request stream's
// own draws, made again from the seed). Each key is read twice, the passes one after the other:
// the first with no ETag, the second with the ETag the first retained. No read is tried again.
type conditionalPrime struct {
	Keys              int                    `json:"keys"`
	Passes            [2]conditionalPass     `json:"passes"`
	MissingValidators int                    `json:"missing_validators"`
	Reads             []conditionalPrimeRead `json:"reads"`
}

// conditionalPass is one priming pass over every key.
type conditionalPass struct {
	Started         time.Time      `json:"started"`
	Ended           time.Time      `json:"ended"`
	WithValidator   int            `json:"with_validator"`
	Statuses        map[string]int `json:"statuses"`
	TransportErrors int            `json:"transport_errors"`
}

// conditionalPrimeRead is one key's two priming reads: each one's status (0 for a transport
// error, which Errors names) and whether it carried a validator, then whether the key holds an
// ETag for the load.
type conditionalPrimeRead struct {
	Route         string    `json:"route"`
	Path          string    `json:"path"`
	Reader        string    `json:"reader"`
	Status        [2]int    `json:"status"`
	SentValidator [2]bool   `json:"sent_validator"`
	Errors        [2]string `json:"errors,omitzero"`
	Retained      bool      `json:"retained"`
}

// primeConditionalRoutes primes the step's GET-IF reads (conditionalPrime) with at most eight
// reads at once, writes conditional-prime.json and logs its counts. A step whose route mix has
// no GET-IF route primes nothing and writes no file. A failed read is recorded, not fatal: its
// key then has no ETag, and its reads in the window go out unvalidated, which route-cost counts
// apart. Only a context that ended or a file that could not be written is an error.
func (a *api) primeConditionalRoutes(ctx context.Context, st *step) error {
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
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(st.cfg.out, "conditional-prime.json")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return err
	}
	st.lg.Printf("conditional priming (before the load's clock, not measured): %d GET-IF keys; first pass %s to %s statuses %v; second pass %s to %s, %d with a validator, statuses %v; %d keys hold no ETag; %s",
		out.Keys, out.Passes[0].Started.UTC().Format(time.RFC3339Nano), out.Passes[0].Ended.UTC().Format(time.RFC3339Nano), out.Passes[0].Statuses,
		out.Passes[1].Started.UTC().Format(time.RFC3339Nano), out.Passes[1].Ended.UTC().Format(time.RFC3339Nano), out.Passes[1].WithValidator, out.Passes[1].Statuses,
		out.MissingValidators, path)
	return nil
}
