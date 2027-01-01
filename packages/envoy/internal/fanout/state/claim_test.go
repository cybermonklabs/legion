package state

import (
	"testing"
	"testing/synctest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPlaceGoesBeforeTheMarksThatWait(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		s := &State{turns: make(map[string]*turn)}
		release := s.lock(write{key: "owner.0", condition: "owner.0"})
		order := make(chan string, 3)
		wait := func(w write) {
			go func() {
				release := s.lock(w)
				order <- w.key
				release()
			}()
			synctest.Wait()
		}
		wait(write{key: "behind.0.first", condition: "owner.0", mark: true})
		wait(write{key: "behind.0.second", condition: "owner.0", mark: true})
		wait(write{key: "place.0", condition: "owner.0"})
		release()
		if first := <-order; first != "place.0" {
			t.Fatalf("%s went before the place that waited", first)
		}
	})
}
