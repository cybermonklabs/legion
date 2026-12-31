package main

import (
	"math/rand/v2"
	"slices"
	"time"
)

const maxMentions = 10

const mentionDelivery = "steer"

const messageDelivery = "btw"

func commentWrite(kind string) bool {
	return kind == kindComment || kind == kindAnchored || kind == kindReply
}

func planMentions(marker int64, author, sessions int, frac float64, k int) []int {
	if frac <= 0 {
		return nil
	}
	r := rand.New(rand.NewPCG(uint64(marker), 11))
	if r.Float64() >= frac {
		return nil
	}
	out := make([]int, 0, k)
	for len(out) < k {
		j := r.IntN(sessions)
		if j != author && !slices.Contains(out, j) {
			out = append(out, j)
		}
	}
	return out
}

func mentionTargets(sessions []int) []map[string]string {
	out := make([]map[string]string, len(sessions))
	for i, s := range sessions {
		out[i] = map[string]string{"target": "session:" + sessionID(s)}
	}
	return out
}

type mentionGroup struct {
	Offered int  `json:"offered"`
	OK2xx   int  `json:"ok_2xx"`
	WriteMs stat `json:"write_ms"`
}

type mentionSplit struct {
	With    mentionGroup `json:"with_mentions"`
	Without mentionGroup `json:"without_mentions"`
}

type mentionSummary struct {
	Frac         float64       `json:"mention_frac"`
	PerComment   int           `json:"mentions_per_comment"`
	Window       mentionSplit  `json:"window"`
	AfterRestart *mentionSplit `json:"after_restart_60s"`
}

func summarizeMentions(writes []writeRec, frac float64, k int, restartAt time.Time) *mentionSummary {
	out := &mentionSummary{Frac: frac, PerComment: k}
	type split struct{ with, without []float64 }
	var window, after split
	add := func(s *mentionSplit, vals *split, w writeRec) {
		g, ms := &s.Without, &vals.without
		if w.Mentions > 0 {
			g, ms = &s.With, &vals.with
		}
		g.Offered++
		if w.TransportErr == "" && w.Status/100 == 2 {
			g.OK2xx++
			*ms = append(*ms, float64(w.Response-w.Arrival)/1e6)
		}
	}
	if !restartAt.IsZero() {
		out.AfterRestart = &mentionSplit{}
	}
	for _, w := range writes {
		if !commentWrite(w.Kind) {
			continue
		}
		if w.InWindow {
			add(&out.Window, &window, w)
		}
		if sent := time.Unix(0, w.Sent); out.AfterRestart != nil && !sent.Before(restartAt) && sent.Before(restartAt.Add(afterRestart)) {
			add(out.AfterRestart, &after, w)
		}
	}
	out.Window.With.WriteMs, out.Window.Without.WriteMs = mkStat(window.with), mkStat(window.without)
	if out.AfterRestart != nil {
		out.AfterRestart.With.WriteMs, out.AfterRestart.Without.WriteMs = mkStat(after.with), mkStat(after.without)
	}
	return out
}
