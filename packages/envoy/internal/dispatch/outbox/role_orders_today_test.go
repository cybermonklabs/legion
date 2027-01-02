package outbox

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestTodayEndedRouteLost(t *testing.T) { playWholePart(t, endedRouteLost, false) }

func TestTodayBeforeFollowerLost(t *testing.T) { playWholePart(t, beforeFollowerLost, false) }

func playWholePart(t *testing.T, part orderPart, byLookup bool) {
	t.Helper()
	const worlds = 4
	orders, left := everyOrder(part)
	for index, row := range impossibleOrders {
		if want := row.orders[part]; left[index] != want {
			t.Errorf("%d orders are left out, want %d: %s", left[index], want, row.why)
		}
	}
	var mu sync.Mutex
	ran, limits := 0, map[string]int{}
	began := time.Now()
	t.Run("worlds", func(t *testing.T) {
		for first := range worlds {
			t.Run(fmt.Sprint(first+1), func(t *testing.T) {
				t.Parallel()
				world := newOrderWorld(t)
				if byLookup {
					world.broker.LeaveRecipients()
				}
				for index := first; index < len(orders); index += worlds {
					wrong := world.run(t, orders[index])
					mu.Lock()
					ran++
					for _, one := range wrong {
						if limit := orderLimit(orders[index], one); limit != "" {
							limits[limit]++
							continue
						}
						t.Errorf("%s => %s", orders[index], one)
					}
					mu.Unlock()
				}
			})
		}
	})
	for _, limit := range orderLimits {
		if want := limit.ends[part][holderRead] + limit.ends[part][noHolderRead]; limits[limit.name] != want {
			t.Errorf("%d ends are within a limit, want %d: %s", limits[limit.name], want, limit.name)
		}
	}
	fmt.Printf("PLAYED\t%s\t%d\t%s\n", t.Name(), ran, time.Since(began))
	if want := ordersPlayed[part][holderRead] + ordersPlayed[part][noHolderRead]; ran != want {
		t.Errorf("ran %d orders, want %d", ran, want)
	}
}
