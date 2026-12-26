package testnats_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// heldRecord is the one record of a held message: the only try that may be handed over, and what
// became of it. Every write names the record's last sequence, so only one of two writers wins.
type heldRecord struct {
	Try   int    `json:"try"`
	Offer string `json:"offer"`
}

func recordOf(key string) string { return "held.fence." + key }

// write stores next over the record at seq, and answers false where another write came first. The
// message id makes the repeat after a lost answer safe.
func (r heldRig) writeRecord(ctx context.Context, key, id string, seq uint64, next heldRecord) (uint64, bool, error) {
	data, err := json.Marshal(next)
	if err != nil {
		return 0, false, err
	}
	ack, err := r.untilAnswered(ctx, &natsgo.Msg{Subject: recordOf(key), Data: data, Header: natsgo.Header{
		jetstream.MsgIDHeader: {key + ":" + id}, expectSeq: {strconv.FormatUint(seq, 10)},
	}})
	var api *jetstream.APIError
	if errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return ack.Sequence, true, nil
}

func (r heldRig) readRecord(ctx context.Context, key string) (heldRecord, uint64, error) {
	for {
		one, cancel := context.WithTimeout(ctx, readWait)
		stored, err := r.stream.GetLastMsgForSubject(one, recordOf(key))
		cancel()
		if err == nil {
			var record heldRecord
			return record, stored.Sequence, json.Unmarshal(stored.Data, &record)
		}
		if ctx.Err() != nil {
			return heldRecord{}, 0, errors.Join(ctx.Err(), err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// deliverHeld sends each key with a new try whenever the last one has no answer, while a relay hands
// the copies over and the leader moves. It answers how often the agent was shown each key.
func (r heldRig) deliverHeld(t *testing.T, keys int, claims bool) (shown map[string]int, tries int) {
	t.Helper()
	stop := make(chan struct{})
	moved, done := r.moveLeaders(t, stop)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	shown = map[string]int{}
	var mu sync.Mutex

	relay := func(key string, try int) error {
		record, seq, err := r.readRecord(ctx, key)
		if err != nil || record.Try != try || record.Offer != "none" {
			return err
		}
		time.Sleep(time.Duration(rand.IntN(3000)) * time.Microsecond)
		if claims {
			claimed, won, err := r.writeRecord(ctx, key, fmt.Sprintf("offer-%d", try), seq, heldRecord{Try: try, Offer: "offered"})
			if err != nil || !won {
				return err
			}
			seq = claimed
		}
		mu.Lock()
		shown[key]++
		mu.Unlock()
		_, _, err = r.writeRecord(ctx, key, fmt.Sprintf("taken-%d", try), seq, heldRecord{Try: try, Offer: "taken"})
		return err
	}

	var work sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range keys {
		slots <- struct{}{}
		work.Go(func() {
			defer func() { <-slots }()
			key := fmt.Sprintf("held%d", i)
			var relays sync.WaitGroup
			defer relays.Wait()
			seq := uint64(0)
			for try := 1; ; try++ {
				next, won, err := r.writeRecord(ctx, key, fmt.Sprintf("try-%d", try), seq, heldRecord{Try: try, Offer: "none"})
				if err != nil {
					t.Errorf("%s: record try %d: %v", key, try, err)
					return
				}
				if won {
					mu.Lock()
					tries++
					mu.Unlock()
					// The copy lands late, at once or never, and Dispatch hears nothing of it.
					if rand.IntN(4) != 0 {
						relays.Go(func() {
							time.Sleep(time.Duration(rand.IntN(8000)) * time.Microsecond)
							if err := relay(key, try); err != nil {
								t.Errorf("%s: relay try %d: %v", key, try, err)
							}
						})
					}
				}
				seq = next
				for {
					time.Sleep(time.Duration(rand.IntN(6000)) * time.Microsecond)
					record, at, err := r.readRecord(ctx, key)
					if err != nil {
						t.Errorf("%s: read the record: %v", key, err)
						return
					}
					if record.Offer == "taken" {
						return
					}
					if record.Offer == "none" {
						seq = at
						break
					}
				}
			}
		})
	}
	work.Wait()
	close(stop)
	<-done
	t.Logf("%d keys, %d tries, %d leader step-downs", keys, tries, moved.Load())
	return shown, tries
}

func countShown(shown map[string]int, keys int) (never, once, more int) {
	for i := range keys {
		switch n := shown[fmt.Sprintf("held%d", i)]; {
		case n == 0:
			never++
		case n == 1:
			once++
		default:
			more++
		}
	}
	return never, once, more
}

func TestAClaimedHeldSendIsShownOnceWhileTheLeaderMoves(t *testing.T) {
	const keys = 1000
	shown, tries := startHeldRig(t, time.Hour).deliverHeld(t, keys, true)
	never, once, more := countShown(shown, keys)
	t.Logf("shown never %d, once %d, more than once %d", never, once, more)
	if once != keys || tries <= keys {
		t.Fatalf("shown once for %d of %d keys (never %d, more %d) in %d tries, want each once and some tried again", once, keys, never, more, tries)
	}
}

// The control: the relay checks the record and does not claim it.
func TestAnUnclaimedHeldSendIsShownTwice(t *testing.T) {
	const keys = 1000
	shown, _ := startHeldRig(t, time.Hour).deliverHeld(t, keys, false)
	never, once, more := countShown(shown, keys)
	t.Logf("shown never %d, once %d, more than once %d", never, once, more)
	if more == 0 {
		t.Fatal("no key was shown twice without the claim, so the race does not show what the claim is for")
	}
}
