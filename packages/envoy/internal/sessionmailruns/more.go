package sessionmailruns

import (
	"fmt"
	"math/rand/v2"
	"slices"
)

// RandomMore is Random(seed) with up to six further steps that Random never draws: orders of the host to stop, to end
// and to start again, messages that the library refuses by itself, topics followed once more, saves that are slow for
// long, other programs close after each other, and what befalls one message.
func (r *Runs) RandomMore(seed uint64) Run {
	run := r.Random(seed)
	run.Script.Name = fmt.Sprintf("more %d", seed)
	d := &draws{Rand: rand.New(rand.NewPCG(seed, 4711))}
	last := seconds(0)
	for _, s := range run.Script.Steps {
		last = max(last, s.At)
	}
	topics := []string{"T1", "T2", "T3", "T4", "later", "refused", "child", "half", "half2", "big"}
	add := func(at seconds, s Step) {
		s.At = seconds(int(max(0.01, at)*100)) / 100
		run.Script.Steps = append(run.Script.Steps, s)
	}
	if d.IntN(3) == 0 {
		add(seconds(d.IntN(int(last)+1)), Step{Do: "slow_saves", Within: one[seconds](d, 7, 20, 60), For: one[seconds](d, 30, 100, 400)})
	}
	if d.IntN(12) == 0 {
		run.Script.New = true
	}
	for range 1 + d.IntN(6) {
		at := run.Script.Steps[d.IntN(len(run.Script.Steps))].At + one[seconds](d, 0.01, 0.04, 0.08, 0.12, 0.3, 1.5, 5, 12, 40)
		switch d.IntN(12) {
		case 0:
			within := one[seconds](d, 0, 1, 5, 20)
			add(at, Step{Do: one(d, "stop", "end"), Within: within})
			add(at+one[seconds](d, 1, 12, 25), Step{Do: "start"})
		case 1, 2:
			kinds := some(d, 2, "mode_not_taken", "foreign_order", "mode_not_taken", "too_large", "unknown_kind", "gap", "never_late", "never", "never_ready", "plain")
			s := Step{Do: "store", Kinds: kinds, Every: one[seconds](d, 0.02, 0.2), HostTakes: one[seconds](d, 1, 6, 40)}
			if d.IntN(3) == 0 {
				s.Projects = []string{"OPS"}
			}
			add(at, s)
			if d.IntN(3) == 0 {
				add(at+one[seconds](d, 0.1, 0.3, 3), Step{Do: "copy_again", Copies: 1 + d.IntN(3)})
			}
		case 3, 4:
			topic := one(d, topics...)
			add(at, Step{Do: one(d, "follow", "follow", "unfollow"), Topic: topic})
			if d.IntN(2) == 0 {
				add(at+one[seconds](d, 0.02, 0.1, 1), Step{Do: one(d, "follow", "unfollow"), Topic: topic})
			}
		case 5, 6:
			topic := one(d, topics[:4]...)
			add(at, Step{Do: "other_program", Follow: []string{topic}})
			add(at+one[seconds](d, 0.02, 0.1, 1, 90), one(d, Step{Do: "other_program", Unfollow: []string{topic}}, Step{Do: "taken_off", Topic: topic}))
			if d.IntN(2) == 0 {
				add(at+one[seconds](d, 1.1, 2, 91), Step{Do: "other_program", Follow: []string{topic}})
			}
		case 7:
			add(at, Step{Do: "restore", Store: "lists", To: "none", Identity: "unnoticed"})
		case 8:
			add(at, one(d, Step{Do: "mail_says_more", For: one[seconds](d, 3, 60)}, Step{Do: "mail_names_none", For: one[seconds](d, 0.3, 3)},
				Step{Do: "live", Works: false}, Step{Do: "live", Works: true}))
			switch d.IntN(5) {
			case 4:
				// A running program has asked its host already, and does not hear of a record that changes behind its back.
				add(at, Step{Do: "crash"})
				add(at+0.5, Step{Do: "host_has", NotKnown: true})
			case 0:
				add(at, Step{Do: "crash"})
				add(at+0.5, Step{Do: "host_forgets", Topics: some(d, 2, topics[:4]...)})
			case 1:
				run.Script.Steps = append(run.Script.Steps, Step{At: -0.5, Do: "moved_in", Topic: one(d, topics[:4]...)})
			}
		case 9:
			var there []string
			n := 0
			for _, s := range run.Script.Steps {
				if s.Do == "store" {
					n += len(s.Kinds)
				}
			}
			for i := range n {
				there = append(there, fmt.Sprintf("m%d", i+1))
			}
			if len(there) == 0 {
				continue
			}
			add(last+5, one(d, Step{Do: "lose", Message: one(d, there...)}, Step{Do: "other_receipt", Message: one(d, there...)},
				Step{Do: "wait_before", Message: one(d, there...), For: one[seconds](d, 3, 20, 120)}))
			add(last+6, one(d, Step{Do: "break"}, Step{Do: "crash"}, Step{Do: "copy_again", Copies: 2}))
		case 10:
			name, back := fmt.Sprintf("x%d", d.IntN(1000)), at+one[seconds](d, 5, 12, 100)
			switch store := one(d, "mailboxes", "mailboxes", "records", "lists"); store {
			case "mailboxes":
				add(0.01, Step{Do: "moment", Name: "empty"})
				add(at, Step{Do: "moment", Name: name})
				add(at, Step{Do: "restore", Store: store, To: one(d, name, "empty"), Identity: "new"})
				add(at+one[seconds](d, 0.02, 0.3, 4), Step{Do: "copy_again", Copies: 1 + d.IntN(2)})
				add(back, Step{Do: "restore", Store: store, To: name, Identity: "same"})
			default:
				add(at, Step{Do: "moment", Name: name})
				add(back, Step{Do: "restore", Store: store, To: name, Identity: "same"})
			}
		case 11:
			add(at, Step{Do: "rights", Rights: "narrow"})
			add(at+one[seconds](d, 0.2, 1.05, 1.3, 60), Step{Do: "rights", Rights: "full"})
		}
	}
	slices.SortStableFunc(run.Script.Steps, func(a, b Step) int {
		if a.At < b.At {
			return -1
		} else if a.At > b.At {
			return 1
		}
		return 0
	})
	// A step that names a message which is not stored by then draws one that is, or goes where there is none.
	run.Script.Steps = slices.DeleteFunc(run.Script.Steps, func(s Step) bool { return s.Message != "" && len(storedBy(run.Script.Steps, s.At)) == 0 })
	for i, s := range run.Script.Steps {
		if there := storedBy(run.Script.Steps, s.At); s.Message != "" && !slices.Contains(there, s.Message) {
			run.Script.Steps[i].Message = there[int(seed)%len(there)]
		}
	}
	if d.IntN(3) == 0 {
		f := one(d, r.Faults...)
		run.Faults = append(run.Faults, At{Call: fmt.Sprintf("%s %d", one(d, f.On...), 1+d.IntN(12)), Fault: f})
	}
	return run
}

func storedBy(steps []Step, at seconds) (names []string) {
	n := 0
	for _, s := range steps {
		if s.Do != "store" {
			continue
		}
		for i := range len(s.Kinds) * max(1, s.Count) {
			if n++; s.At+seconds(i)*s.Every < at {
				names = append(names, fmt.Sprintf("m%d", n))
			}
		}
	}
	return names
}
