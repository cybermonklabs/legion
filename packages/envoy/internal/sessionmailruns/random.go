package sessionmailruns

import (
	"fmt"
	"math/rand/v2"
	"slices"
)

type draws struct {
	*rand.Rand
	followed, moments []string
	narrow, otherLog  bool
}

func one[T any](d *draws, of ...T) T { return of[d.IntN(len(of))] }

func some[T any](d *draws, most int, of ...T) (out []T) {
	for range 1 + d.IntN(most) {
		out = append(out, one(d, of...))
	}
	return out
}

type drawn struct {
	often int
	step  func(d *draws) Step
}

var drawnSteps = []drawn{
	{8, func(d *draws) Step {
		kinds := some(d, 3, "plain", "plain", "plain", "slow", "off_late", "off_once", "never", "known", "newer", "broken")
		s := Step{Do: "store", Kinds: kinds, Every: one[seconds](d, 0.02, 0.2, 1), HostTakes: one[seconds](d, 1, 6, 40)}
		if d.IntN(3) == 0 {
			s.Projects = some(d, 2, "ACME", "OPS")
		} else if len(d.followed) > 0 && d.IntN(2) == 0 {
			s.Topic = one(d, d.followed...)
		}
		return s
	}},
	{6, func(d *draws) Step {
		topic := one(d, "T1", "T2", "T3", "T4", "later", "refused")
		if slices.Contains(d.followed, topic) {
			return Step{}
		}
		if topic != "refused" {
			d.followed = append(d.followed, topic)
		}
		return Step{Do: "follow", Topic: topic}
	}},
	{3, func(d *draws) Step {
		if len(d.followed) == 0 {
			return Step{}
		}
		topic := one(d, d.followed...)
		d.followed = slices.DeleteFunc(d.followed, func(x string) bool { return x == topic })
		return Step{Do: "unfollow", Topic: topic}
	}},
	{4, func(d *draws) Step {
		s := Step{Do: "other_program"}
		if d.IntN(4) == 0 {
			s.Rights = "narrow"
		}
		if d.IntN(3) > 0 {
			s.Follow = []string{one(d, "T1", "T2", "T3", "later")}
		} else if len(d.followed) > 0 {
			s.Unfollow = []string{one(d, d.followed...)}
		}
		return s
	}},
	{5, func(d *draws) Step {
		s := Step{Do: "restore", Store: one(d, "lists", "lists", "log", "mailboxes", "records"), To: "none", Identity: "new"}
		if s.Store == "mailboxes" || s.Store == "records" || d.IntN(2) == 0 {
			if len(d.moments) == 0 {
				return Step{}
			}
			s.To, s.Identity = one(d, d.moments...), one(d, "new", "new", "same")
		}
		if s.Store == "log" && d.otherLog {
			s.Identity = "new"
		}
		d.otherLog = d.otherLog || s.Store == "log" && s.Identity == "new"
		return s
	}},
	{3, func(d *draws) Step {
		name := fmt.Sprintf("r%d", len(d.moments))
		d.moments = append(d.moments, name)
		return Step{Do: "moment", Name: name}
	}},
	{3, func(d *draws) Step {
		d.narrow = !d.narrow
		if d.narrow {
			return Step{Do: "rights", Rights: "narrow"}
		}
		return Step{Do: "rights", Rights: "full"}
	}},
	{4, func(*draws) Step { return Step{Do: "break"} }},
	{2, func(*draws) Step { return Step{Do: "crash"} }},
	{3, func(d *draws) Step {
		if len(d.followed) == 0 {
			return Step{}
		}
		return Step{Do: "taken_off", Topic: one(d, d.followed...)}
	}},
	{2, func(d *draws) Step { return Step{Do: "later", For: one[seconds](d, 5, 60, 200)} }},
	{2, func(d *draws) Step { return Step{Do: "lag", Copies: 1 + d.IntN(2), For: one[seconds](d, 2, 20, 120)} }},
	{2, func(d *draws) Step { return Step{Do: "copy_again", Copies: 1 + d.IntN(2)} }},
	{2, func(d *draws) Step {
		return Step{Do: "slow_saves", Within: one[seconds](d, 2, 20, 60), For: one[seconds](d, 1, 10)}
	}},
	{2, func(d *draws) Step {
		return Step{Do: "slow", Within: one[seconds](d, 1, 3, 8), For: one[seconds](d, 1, 10, 60)}
	}},
	{1, func(d *draws) Step {
		return Step{Do: one(d, "mail_waits", "list_waits", "away", "unknown", "mail_no_list", "place_stays"), For: one[seconds](d, 3, 30, 150)}
	}},
	{1, func(*draws) Step { return Step{Do: "note_gap", Name: "lost"} }},
}

// Random is a run of drawn steps and faults: the same seed draws the same run.
func (r *Runs) Random(seed uint64) Run {
	d := &draws{Rand: rand.New(rand.NewPCG(seed, 9024))}
	run := Run{Script: Script{Name: fmt.Sprintf("random %d", seed)}}
	if d.narrow = d.IntN(8) == 0; d.narrow {
		run.Script.Steps = append(run.Script.Steps, Step{At: -1, Do: "rights", Rights: "narrow"})
	}
	run.Script.Steps = append(run.Script.Steps, Step{Do: "start"})
	var bag []drawn
	for _, x := range drawnSteps {
		for range x.often {
			bag = append(bag, x)
		}
	}
	at := seconds(0)
	for range 3 + d.IntN(12) {
		s := one(d, bag...).step(d)
		if s.Do == "" {
			continue
		}
		at += one[seconds](d, 0.03, 0.12, 0.3, 1, 2.4, 7, 15, 31, 93)
		s.At = seconds(int(at*100)) / 100
		run.Script.Steps = append(run.Script.Steps, s)
	}
	for range d.IntN(4) {
		f := one(d, r.Faults...)
		run.Faults = append(run.Faults, At{Call: fmt.Sprintf("%s %d", one(d, f.On...), 1+d.IntN(7)), Fault: f})
	}
	return run
}
