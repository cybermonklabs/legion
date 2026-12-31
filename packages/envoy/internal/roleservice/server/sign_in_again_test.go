package server_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (p *programs) listenerSignsInAgain(t *testing.T) {
	const signIns, senders, pause = 8, 9, 30 * time.Millisecond
	type sent struct {
		from   sender
		item   contracts.Envelope
		answer native.RoleSendAnswer
	}
	p.stopListener(t)
	p.startListener(t)
	rows := p.keptSendings()
	sends := make([][]sent, senders)
	over := make(chan struct{})
	var sending sync.WaitGroup
	for i := range senders {
		row, role := rows[i%len(rows)], p.role(openProject)
		sending.Go(func() {
			for {
				select {
				case <-over:
					return
				case <-time.After(pause):
					item := row.item(t, role)
					sends[i] = append(sends[i], sent{row.from, item, row.from.send(t, item)})
				}
			}
		})
	}
	for range signIns {
		testwait.Eventually(t, "the listener to take hand-overs, and to lose the connection on which it does", func() bool {
			closed := 0
			for _, server := range p.servers {
				closed += server.DisconnectSubscriber(t, native.RolePassSubject)
			}
			return closed > 0
		})
		time.Sleep(pause)
	}
	close(over)
	sending.Wait()

	heard, stored := map[string]int{}, map[string][]string{}
	for i := range sends {
		for j := range sends[i] {
			s := &sends[i][j]
			heard[s.answer.Outcome+" "+s.answer.Reason]++
			require.NotEqual(t, native.RoleSendOutcomeRefused, s.answer.Outcome, "%+v", s.answer)
			s.answer = testwait.Until(t, "a repeat under the same id to be taken", func() (native.RoleSendAnswer, bool) {
				again := s.from.send(t, s.item)
				return again, again.Outcome != native.RoleSendOutcomeUnavailable
			})
		}
	}
	t.Logf("the senders heard %v", heard)
	for _, message := range p.storedAfter(t, 0) {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil {
			stored[item.PayloadSummary] = append(stored[item.PayloadSummary], item.EventID)
		}
	}
	for i := range sends {
		for _, s := range sends[i] {
			require.Equal(t, native.RoleSendOutcomeStored, s.answer.Outcome, "%+v", s.answer)
			require.Equal(t, []string{s.answer.EventID}, stored[s.item.PayloadSummary], "%+v", s.answer)
		}
	}
}
