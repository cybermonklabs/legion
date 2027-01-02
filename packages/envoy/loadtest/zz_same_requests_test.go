package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestZZSameRequests(t *testing.T) {
	draw := func(hour string, seed uint64) string {
		s := mixTestSetup(t, mixReplayOptions{hour: hour, rngSeed: seed, rate: 10, sessions: 10})
		var marker int64
		d := newMixDrawer(s, s.sessionIDs(), 7, func() int64 { marker++; return marker })
		r := rand.New(rand.NewPCG(seed, 3))
		h, held, paths := sha256.New(), 0, map[string]bool{}
		for range 200_000 {
			req, ok := d.draw(r)
			body, err := json.Marshal(req.body)
			if ok {
				held++
				paths[req.path] = true
			}
			fmt.Fprintln(h, ok, req.method, req.path, fmt.Sprintf("%+v", req.who), req.anonymous, req.caller, req.credential, req.daemonProject, req.reader, req.conditional, req.browser,
				req.trees, req.asks, req.marker, req.target, req.remapped, req.sources, req.sender, req.topUp, string(body), err)
		}
		plan, err := json.Marshal(planMix(s, 5*time.Minute, 1))
		if err != nil {
			t.Fatal(err)
		}
		p := sha256.Sum256(plan)
		return fmt.Sprintf("hour=%s seed=%d held=%d paths=%d after=%d requests=%s plan=%s", hour, seed, held, len(paths), r.Uint64(), hex.EncodeToString(h.Sum(nil))[:24], hex.EncodeToString(p[:])[:24])
	}
	var out []string
	for _, hour := range []string{mixHourDay, "22", "03"} {
		for _, seed := range []uint64{1, 9502} {
			first := draw(hour, seed)
			if again := draw(hour, seed); again != first {
				first += " NOT THE SAME TWICE"
			}
			out = append(out, first)
		}
	}
	t.Fatalf("DIGEST\n%s", strings.Join(out, "\n"))
}
