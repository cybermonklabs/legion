package connwait

import (
	"testing"
	"testing/synctest"
)

// TestAPlaceGivenToARequestThatHasLeftGoesToTheNextInLine lets a place come free after the client of the first request in line
// has left and before that request has left the line, which no test outside the package can hold still.
func TestAPlaceGivenToARequestThatHasLeftGoesToTheNextInLine(t *testing.T) {
	t.Parallel()
	for name, goesOn := range map[string]bool{"of a request that needs this pool alone": false, "of a request that goes on to another pool": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var set PlaceSet
				places, ahead := set.New(1), set.New(1)
				places.take(nil)
				stand := func(way *journey, ended <-chan struct{}) <-chan bool {
					let := make(chan bool, 1)
					go func() {
						got, _ := places.await(way, nil, ended)
						let <- got
					}()
					synctest.Wait()
					return let
				}
				var way *journey
				if goesOn {
					way = &journey{ctx: t.Context(), to: ahead}
				}
				leaves := make(chan struct{})
				first := stand(way, leaves)
				second := stand(nil, nil)

				set.mu.Lock()
				close(leaves)
				places.taken--
				set.letInLocked()
				set.mu.Unlock()
				synctest.Wait()

				if <-first {
					t.Error("a request that has left got a place")
				}
				if ahead.expected != 0 {
					t.Errorf("the next pool still expects %d requests, want none", ahead.expected)
				}
				select {
				case got := <-second:
					if !got || places.taken != 1 {
						t.Errorf("the next request in line: let in %t with %d places taken, want it let in on the only one", got, places.taken)
					}
				default:
					t.Fatalf("the next request still stands in line with %d of 1 places taken", places.taken)
				}
				places.GiveBack()
				if counts := places.Counts(); counts.Taken != 0 || counts.Waiting != 0 {
					t.Errorf("at the end %+v, want no place taken and nobody in line", counts)
				}
			})
		})
	}
}
