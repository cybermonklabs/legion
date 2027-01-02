package main

import (
	"crypto/sha1"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"slices"
)

//go:embed webhook-rates-2026-11-30.json
var webhookRatesDefault []byte

const madeRepo = "loadgen-example/intake"

func madeHead(n int) prHead {
	return prHead{Repo: madeRepo, Number: n, SHA: fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "loadgen-made-head:%d", n))), State: "open"}
}

func madeHeads(n int) []prHead {
	heads := make([]prHead, n)
	for i := range heads {
		heads[i] = madeHead(i + 1)
	}
	return heads
}

var webhookCILane = map[string]bool{"check_run": true, "check_suite": true, "status": true, "workflow_job": true, "workflow_run": true}

func (p *webhookPlan) setLaneRates(ci, other float64) error {
	want, sums := map[bool]float64{true: ci, false: other}, map[bool]float64{}
	for _, s := range p.sent {
		sums[webhookCILane[s.event]] += s.perSecond
	}
	for lane, flag := range map[bool]string{true: "-ci-rate", false: "-other-rate"} {
		if want[lane] > 0 && sums[lane] == 0 {
			return fmt.Errorf("%s is %g, and -rates holds no delivery of that lane at this hour", flag, want[lane])
		}
	}
	p.total = 0
	for i := range p.sent {
		s := &p.sent[i]
		lane := webhookCILane[s.event]
		s.perSecond *= want[lane] / sums[lane]
		p.total += s.perSecond
	}
	p.sent = slices.DeleteFunc(p.sent, func(s webhookPlanned) bool { return s.perSecond == 0 })
	return nil
}

type madeWebhooks struct {
	heads     int
	ci, other float64
}

func (m madeWebhooks) check(ofACopy map[string]bool) error {
	if m.heads == 0 {
		if m.ci != 0 || m.other != 0 {
			return errors.New("-ci-rate and -other-rate are for -made-heads: a copy's load has the rates of its mix's day")
		}
		return nil
	}
	if m.heads < 0 {
		return fmt.Errorf("-made-heads must be at least 1, not %d", m.heads)
	}
	for _, flag := range sortedKeys(ofACopy) {
		if ofACopy[flag] {
			return fmt.Errorf("%s is of a copy's load, and -made-heads needs no copy", flag)
		}
	}
	for _, rate := range []float64{m.ci, m.other} {
		if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 {
			return fmt.Errorf("-ci-rate and -other-rate must be numbers of at least 0, not %g", rate)
		}
	}
	if m.ci+m.other == 0 {
		return errors.New("-made-heads needs -ci-rate, -other-rate or both: the deliveries a second of each queue")
	}
	return nil
}

func (m madeWebhooks) load(rates webhookRates, hour string) (webhookPlan, [][]prHead, error) {
	plan, err := planWebhooks(rates, hour, 1)
	if err != nil {
		return plan, nil, err
	}
	return plan, [][]prHead{madeHeads(m.heads)}, plan.setLaneRates(m.ci, m.other)
}
