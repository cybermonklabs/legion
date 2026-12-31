package server_test

import (
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (p *programs) listenerSignsInAgain(t *testing.T) {
	const signIns, roles, pause = 4, 9, 2 * time.Millisecond
	type sent struct {
		from   sender
		item   contracts.Envelope
		answer native.RoleSendAnswer
	}
	p.stopListener(t)
	p.startListener(t)
	rows, names := p.keptSendings(), make([]string, roles)
	for i := range names {
		names[i] = p.role(openProject)
	}
	var sends []*sent
	var taken atomic.Int64
	var away atomic.Bool
	var sending sync.WaitGroup
	over := make(chan struct{})
	sending.Go(func() {
		for i := 0; ; i++ {
			wait := pause
			if away.Load() {
				wait = 10 * pause
			}
			select {
			case <-over:
				return
			case <-time.After(wait):
			}
			row := rows[i%len(rows)]
			s := &sent{from: row.from, item: row.item(t, names[i%roles])}
			sends = append(sends, s)
			sending.Go(func() {
				s.answer = s.from.send(t, s.item)
				away.Store(s.answer.Outcome == native.RoleSendOutcomeUnavailable)
				if s.answer.Outcome == native.RoleSendOutcomeStored {
					taken.Add(1)
				}
			})
		}
	})
	for range signIns {
		before, closed := taken.Load(), 0
		testwait.Eventually(t, "the listener to take hand-overs", func() bool { return taken.Load() >= before+roles })
		for _, server := range p.servers {
			closed += server.DisconnectSubscriber(t, native.RolePassSubject)
		}
		require.Positive(t, closed)
	}
	close(over)
	sending.Wait()

	heard, stored := map[string]int{}, map[string][]string{}
	for _, s := range sends {
		heard[s.answer.Outcome+" "+s.answer.Reason]++
		require.NotEqual(t, native.RoleSendOutcomeRefused, s.answer.Outcome, "%+v", s.answer)
	}
	t.Logf("the senders heard %v", heard)
	require.Positive(t, heard[native.RoleSendOutcomeUnavailable+" "+native.RoleUnavailableMaybeStored], "no answer was lost")
	left := slices.Clone(sends)
	testwait.Eventually(t, "a repeat of each send under the same id to be taken", func() bool {
		for batch := range slices.Chunk(left, roles) {
			for _, s := range batch {
				sending.Go(func() { s.answer = s.from.send(t, s.item) })
			}
			sending.Wait()
		}
		left = slices.DeleteFunc(left, func(s *sent) bool { return s.answer.Outcome != native.RoleSendOutcomeUnavailable })
		return len(left) == 0
	})
	for _, message := range p.storedAfter(t, 0) {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil {
			stored[item.PayloadSummary] = append(stored[item.PayloadSummary], item.EventID)
		}
	}
	for _, s := range sends {
		require.Equal(t, native.RoleSendOutcomeStored, s.answer.Outcome, "%+v", s.answer)
		require.Equal(t, []string{s.answer.EventID}, stored[s.item.PayloadSummary], "%+v", s.answer)
	}
}
