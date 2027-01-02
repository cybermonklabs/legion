package fanouttest

import "time"

// StopCounts is how long after a server's stop its late copies are counted apart.
const StopCounts = 10 * time.Minute

// ServerStop is a server that was stopped during the load at At, and was Back when it answered and its streams were
// current. Whoever stopped it tells these. Judged are the copies under way in the StopCounts after At that the
// judged slices count too, by the same rule, and LeftOut those that they leave out.
type ServerStop struct {
	Server  string    `json:"server"`
	At      time.Time `json:"at"`
	Back    time.Time `json:"back"`
	Judged  Lateness  `json:"judged"`
	LeftOut Lateness  `json:"left_out"`
}

func (j *judge) judgeStop(all []JudgedCopy) *ServerStop {
	if j.terms.Stop == nil {
		return nil
	}
	stop := *j.terms.Stop
	from, to := stop.At.UnixNano(), stop.At.Add(StopCounts).UnixNano()
	underWay := func(c JudgedCopy) bool { return !j.outside(c) && c.StoredAt > from && c.LogTime < to }
	stop.Judged = j.lateness(all, false, func(c JudgedCopy) bool { return underWay(c) && !c.LeftOut })
	stop.LeftOut = j.lateness(all, false, func(c JudgedCopy) bool { return underWay(c) && c.LeftOut })
	return &stop
}
