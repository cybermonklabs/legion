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

func TestASendIsStoredOnceWhenTheListenerSignsInAgain(t *testing.T) {
	t.Parallel()
	const signIns, roles, most, pause = 4, 9, 64, 2 * time.Millisecond
	type sent struct {
		from   sender
		item   contracts.Envelope
		answer native.RoleSendAnswer
	}
	p := startPrograms(t)
	rows, names, before := p.keptSendings(), make([]string, roles), p.lastSequence(t)
	for i := range names {
		names[i] = p.role(openProject)
	}
	var sends []*sent
	var taken atomic.Int64
	var away atomic.Bool
	var sending sync.WaitGroup
	over, running := make(chan struct{}), make(chan struct{}, most)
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
			select {
			case <-over:
				return
			case running <- struct{}{}:
			}
			row := rows[i%len(rows)]
			s := &sent{from: row.from, item: row.item(t, names[i%roles])}
			sends = append(sends, s)
			sending.Go(func() {
				defer func() { <-running }()
				s.answer = s.from.send(t, s.item)
				away.Store(s.answer.Outcome == native.RoleSendOutcomeUnavailable)
				if s.answer.Outcome == native.RoleSendOutcomeStored {
					taken.Add(1)
				}
			})
		}
	})
	for range signIns {
		had, closed := taken.Load(), 0
		testwait.Eventually(t, "the listener to take hand-overs", func() bool { return taken.Load() >= had+roles })
		for _, server := range p.servers {
			closed += server.DisconnectSubscriber(t, native.RolePassSubject)
		}
		require.Positive(t, closed)
	}
	close(over)
	sending.Wait()

	heard := map[string]int{}
	for _, s := range sends {
		heard[s.answer.Outcome+" "+s.answer.Reason]++
		require.NotEqual(t, native.RoleSendOutcomeRefused, s.answer.Outcome, "%+v", s.answer)
	}
	t.Logf("the senders heard %v", heard)
	require.Positive(t, heard[native.RoleSendOutcomeUnavailable+" "+native.RoleUnavailableMaybeStored], "no answer was lost")
	copies := func() map[string][]string {
		stored := map[string][]string{}
		for _, message := range p.storedAfter(t, before) {
			var item contracts.Envelope
			if json.Unmarshal(message.Data, &item) == nil {
				stored[item.PayloadSummary] = append(stored[item.PayloadSummary], item.EventID)
			}
		}
		return stored
	}
	left := slices.Clone(sends)
	testwait.Eventually(t, "each send to be stored after a repeat under the same id", func() bool {
		for batch := range slices.Chunk(left, most) {
			for _, s := range batch {
				sending.Go(func() { s.answer = s.from.send(t, s.item) })
			}
			sending.Wait()
		}
		stored := copies()
		left = slices.DeleteFunc(left, func(s *sent) bool {
			return s.answer.Outcome != native.RoleSendOutcomeUnavailable ||
				s.answer.Reason == native.RoleUnavailableMaybeStored && len(stored[s.item.PayloadSummary]) > 0
		})
		return len(left) == 0
	})
	stored := copies()
	for _, s := range sends {
		require.NotEqual(t, native.RoleSendOutcomeRefused, s.answer.Outcome, "%+v", s.answer)
		require.Len(t, stored[s.item.PayloadSummary], 1, "%+v", s.answer)
		if s.answer.Outcome == native.RoleSendOutcomeStored {
			require.Equal(t, stored[s.item.PayloadSummary][0], s.answer.EventID, "%+v", s.answer)
		}
	}
}
