package slice

import "time"

// moment is one reading of the process's two clocks. Only the wall clock goes on while the machine is halted,
// and only the other one is never set back.
type moment struct {
	wall time.Time
	run  time.Duration
}

var processBegan = time.Now()

func clockNow() moment {
	now := time.Now()
	return moment{wall: now.Round(0), run: now.Sub(processBegan)}
}

func (m moment) since(earlier moment) time.Duration {
	return max(m.run-earlier.run, m.wall.Sub(earlier.wall))
}

func (m moment) ago(age time.Duration) moment {
	return moment{wall: m.wall.Add(-age), run: m.run - age}
}
