package testwait

import "time"

func Now() time.Time { return time.Now() }

func Within[T any](ch <-chan T, d time.Duration) (T, bool) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	return received(ch, timer.C)
}

func Pause(d time.Duration) { Within[struct{}](nil, d) }
