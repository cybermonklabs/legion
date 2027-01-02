//go:build e2e

package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
)

// A daemon that starts while roots wait and a slot is free or comes free: the slot is the first root's of the order.
func (p *deliveryRankProof) zzSavePutsFirst() {
	board := prepareDaemonTemplateAlongside(p.t, p.board)
	wrong := map[string]int{}
	for round := range 16 {
		mode := []string{"closed_while_down", "cap_raised"}[round%2]
		r := board.project("Z"+string(rune('A'+round)), 1)
		r.boot()
		name := fmt.Sprintf("%s %d", mode, round)
		holder := r.putHolder("Holder of " + name)
		var rivals []scratchIssue
		for i := range 6 {
			rivals = append(rivals, r.file(fmt.Sprintf("Rival %d of %s", i, name), 3, nil))
		}
		first := r.file("First of "+name, 3, nil)
		line := append([]scratchIssue{first}, rivals...)
		board.order(line...)
		r.todo(rivals...)
		r.todo(first)
		r.line(line...)
		r.d.stop()
		if mode == "cap_raised" {
			r.cfg.AdmissionCap = 2
		} else {
			r.free(holder, "done")
		}
		seen := len(r.logs.String())
		rebindHeldPorts(r.t, &r.cfg)
		began := time.Now()
		r.boot()
		booted := time.Since(began)
		var winner string
		r.wait(name+": the slot goes to one root of the line", func(s api.State) bool {
			for _, key := range holders(s) {
				if slices.Contains(issueKeys(line), key) {
					winner = key
				}
			}
			return winner != ""
		})
		given := time.Since(began)
		right := winner == first.Key
		place := slices.Index(issueKeys(line), winner) + 1
		if !right {
			wrong[mode]++
			p.t.Logf("ZZWRONG first=%s rival=%s holder=%s place=%d mode=%s", first.Key, winner, holder.Key, place, mode)
		}
		p.t.Logf("ZZLIVE %s round=%d right=%t place=%d of 7, booted_ms=%d given_ms=%d", mode, round, right, place, booted.Milliseconds(), given.Milliseconds())
		if !right || round < 2 {
			shown := 0
			for _, text := range strings.Split(r.logs.String()[seen:], "\n") {
				if (strings.Contains(text, first.Key) || strings.Contains(text, winner) || strings.Contains(text, "atch-up") || strings.Contains(text, "catch") || strings.Contains(text, "admission") || strings.Contains(text, "slot")) && shown < 40 {
					shown++
					p.t.Logf("ZZBOOT %d %s", round, text[:min(420, len(text))])
				}
			}
		}
		r.d.stop()
	}
	for mode, n := range wrong {
		p.t.Errorf("ZZLIVE after a restart the slot went to a lower root in %d of 8 rounds of %s", n, mode)
	}
}
