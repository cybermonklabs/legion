package main

import (
	"runtime"
	"slices"
	"time"
)

// replay makes each of the newest versions again from the one before it, with all that it changed,
// once as an edit and once as an upload.
func (r *realRun) replay(h *history) {
	own := newOwn(r.engine, r.given, h)
	arms := []struct {
		name string
		r    reader
	}{{"engine", engineReader{r.engine}}, {"go 1", goReader{}}, {"go 2", goReader{}}}
	middle := func(work func(c *clock)) float64 {
		var walls []time.Duration
		for range 3 {
			runtime.GC()
			walls = append(walls, timed(work).wall)
		}
		slices.Sort(walls)
		return ms(walls[1])
	}
	var edits, uploads, control []float64
	slow, longer, unlike := 0, 0, 0
	for number, p := range h.pairs {
		if len(p.groups) == 0 {
			continue
		}
		older, newer := own.subject(p.older), own.subject(p.newer)
		blocks, edit := r.editOf(older, newer, p.groups)
		took := middle(edit)
		if took > bounds["edit"] {
			slow++
		}
		edits = append(edits, took)
		times := map[string]float64{}
		why := word("parts")
		for _, arm := range arms {
			from, to := p.older, p.newer
			if arm.name == "engine" {
				from, to = older, newer
			}
			times[arm.name] = middle(func(c *clock) {
				got := from.uploadParts(arm.r, to.rendered.Markdown, largeNeighbour, "", c)
				if arm.name == "engine" && got.whole != "" {
					why = wordOf(got.whole)
				}
				if got.err != nil {
					why = "refused"
				}
			})
		}
		half := (times["go 1"] + times["go 2"]) / 2
		if times["engine"]-half > bounds["upload"] {
			longer++
		}
		if d := times["go 1"] - times["go 2"]; d > bounds["upload"] || d < -bounds["upload"] {
			unlike++
		}
		uploads, control = append(uploads, times["engine"]-half), append(control, half)
		tell("VERSION", field{"doc", h.doc}, field{"change", number + 1}, field{"blocks", blocks}, field{"edit", took}, field{"upload", times["engine"]}, field{"go", half}, field{"route", why})
	}
	share := func(count int) float64 { return 100 * float64(count) / float64(max(len(edits), 1)) }
	at := func(values []float64, p int) float64 {
		if len(values) == 0 {
			return 0
		}
		slices.Sort(values)
		return values[max((p*len(values)+99)/100, 1)-1]
	}
	tell("REPLAY", field{"doc", h.doc}, field{"versions", len(edits)}, field{"edit_p50", at(edits, 50)}, field{"edit_p95", at(edits, 95)}, field{"edits_over_the_bound", share(slow)},
		field{"upload_longer_p50", at(uploads, 50)}, field{"upload_longer_p95", at(uploads, 95)}, field{"uploads_over_the_bound", share(longer)}, field{"go_p95", at(control, 95)}, field{"go_unlike_itself", unlike})
}

// editOf is the edit that turns one version into the next: each block that stands for another as its
// change, and the text of each that comes in.
func (r *realRun) editOf(older, newer *subject, groups []group) (blocks int, edit func(c *clock)) {
	var plans []plannedEdit
	var texts []string
	for _, g := range groups {
		for at, index := range g.newer {
			if len(g.older) != len(g.newer) {
				texts = append(texts, newer.text(index))
				continue
			}
			block := g.older[at]
			ch := realChange{blockChange: blockChange{was: older.tree.Children[block], is: newer.tree.Children[index], old: older.text(block), new: newer.text(index)}, stored: older, block: block}
			if p, _, _, ok := r.planned(ch, ch, 0); ok {
				plans = append(plans, p)
				continue
			}
			texts = append(texts, ch.new)
		}
	}
	return len(plans) + len(texts), func(c *clock) {
		for _, p := range plans {
			_, err := p.run(r.engine, c)
			check(err)
		}
		if len(texts) > 0 {
			engineReader{r.engine}.readAll(texts, c)
		}
	}
}
