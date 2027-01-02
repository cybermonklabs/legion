//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
)

// One daemon with one slot on a real Dispatch. In each round a save frees the slot and moves the order.
func (p *deliveryRankProof) zzSavePutsFirst() {
	board := prepareDaemonTemplateAlongside(p.t, p.board)
	wrong := 0
	var r *rankProject
	for round := range 20 {
		r = board.project("Z"+string(rune('A'+round)), 1)
		r.boot()
		for _, mode := range []string{"unblock_at_once", "unblock_when_recorded"} {
			name := fmt.Sprintf("%s %d", mode, round)
			holder := r.putHolder("Holder of " + name)
			fields := map[string]any{}
			if strings.HasPrefix(mode, "unblock") {
				fields["blocked_by"] = []string{holder.Key}
			}
			first := r.file("First of "+name, 3, fields)
			rival := r.file("Rival of "+name, 1, nil)
			moves := mode == "move_then_close" || mode == "move_then_stop"
			if moves {
				r.before(rival.Key, first.Key)
			} else {
				r.before(first.Key, rival.Key)
			}
			r.todo(rival)
			before := time.Now()
			r.todo(first)
			r.wait(name+": in the line", func(s api.State) bool {
				return slices.Contains(s.Admission.Waiting, rival.Key) &&
					(mode == "unblock_at_once" || slices.Contains(blockedBy(s, first.Key), holder.Key))
			})
			status := "done"
			if mode == "stop_then_the_next" || mode == "move_then_stop" {
				status = "backlog"
			}
			if moves {
				r.before(first.Key, rival.Key)
			}
			order := func() string {
				var read any
				dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v2/projects/"+r.cfg.Project+"/rank-order", nil, &read)
				text, _ := json.Marshal(read)
				return string(text)
			}
			orderBefore := order()
			r.free(holder, status)
			freed := time.Now()
			var winner string
			r.wait(name+": the slot goes to one of them", func(s api.State) bool {
				held := holders(s)
				if len(held) == 1 && (held[0] == first.Key || held[0] == rival.Key) {
					winner = held[0]
				}
				return winner != ""
			})
			right := winner == first.Key
			if !right {
				wrong++
				kept := fmt.Sprintf("round %d %s: first=%s rival=%s holder=%s todo_sent=%s freed=%s\norder right before the close: %s\norder after the slot was given: %s\n\n%s", round, mode, first.Key, rival.Key, holder.Key,
					before.UTC().Format("15:04:05.000"), freed.UTC().Format("15:04:05.000"), orderBefore, order(), r.logs.String())
				if err := os.WriteFile(filepath.Join(os.Getenv("DELIVERY_RANK_EVIDENCE_DIR"), fmt.Sprintf("zz-wrong-%d.txt", round)), []byte(kept), 0o600); err != nil {
					p.t.Error(err)
				}
				p.t.Logf("ZZWRONG first=%s rival=%s holder=%s todo_sent=%s freed=%s", first.Key, rival.Key, holder.Key, before.UTC().Format("15:04:05.000"), freed.UTC().Format("15:04:05.000"))
			}
			p.t.Logf("ZZLIVE %s round=%d right=%t given_ms=%d", mode, round, right, time.Since(freed).Milliseconds())
			awaitDispatchStatus(r.t, r.baseURL, winner, "in_progress")
			loser := rival.Key
			if !right {
				loser = first.Key
			}
			r.setStatus(loser, "done")
			r.setStatus(winner, "done")
			r.wait(name+": the slot is free again", func(s api.State) bool { return len(holders(s)) == 0 && len(s.Admission.Waiting) == 0 })
		}
	}
	rows, err := board.pool.Query(p.t.Context(), `select (actor->>'kind') || '/' || (actor->>'id'), count(*), count(distinct payload #>> '{rank_order,revision}')
		from events where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object' group by 1`, r.cfg.Project)
	if err != nil {
		p.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var actor string
		var events, revisions int
		if err := rows.Scan(&actor, &events, &revisions); err != nil {
			p.t.Fatal(err)
		}
		p.t.Logf("ZZACTOR %s events=%d revisions=%d", actor, events, revisions)
	}
	if wrong > 0 {
		p.t.Errorf("ZZLIVE the slot went to the rival in %d of 40 rounds", wrong)
	}
}
