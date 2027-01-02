package mergewindow

import "fmt"

const headNotRead = "its head is not read"

const noRuleNamed = "no rule of the window's pass names why the admission list leaves it out"

type omission struct {
	reason                      string
	refused, contingent, shared bool
}

func (w *window) omitting() bool {
	return w.s.Bot != nil && !w.replaying
}

func (w *window) omit(i int, head string, o omission) {
	if !w.omitting() {
		return
	}
	ref := HeadRef{Number: w.prs[i].Number, Head: head}
	if _, found := w.omitted[ref]; found {
		return
	}
	if w.omitted == nil {
		w.omitted = make(map[HeadRef]omission)
	}
	w.omitted[ref] = o
}

func (w *window) omitShared(h headJudgement, m int) {
	if !w.omitting() {
		return
	}
	shared := omission{reason: sharedHead(w.prs[h.members[m]].Number), contingent: true, shared: true}
	for k, i := range h.members {
		switch {
		case k == m || h.at(k).kind != Free:
		case w.draft(i):
			w.omit(i, h.head, w.draftOmission(i))
		case !w.mayLandOnDefault(i):
			w.omit(i, h.head, w.otherTrunk(i))
		default:
			w.omit(i, h.head, shared)
		}
	}
}

func (w *window) draftOmission(i int) omission {
	if StateUnread(w.prs[i]) {
		return omission{reason: "a draft when GitHub's state of it was last read, and its state is not read now"}
	}
	return omission{reason: "a draft pull request", refused: true}
}

func (w *window) otherTrunk(i int) omission {
	return omission{reason: fmt.Sprintf("its stack lands on %s, not on %s", w.trunk[i], w.s.DefaultBranch), refused: true}
}

func (w *window) unadmitted(verdicts []HeadVerdict, admissions []Admission) []Unadmitted {
	if w.s.Bot == nil {
		return nil
	}
	listed := make(map[HeadRef]bool, len(admissions))
	for _, a := range admissions {
		listed[HeadRef{Number: a.Number, Head: a.Head}] = true
	}
	var rows []Unadmitted
	for _, h := range verdicts {
		for _, v := range h.PullRequests {
			ref := HeadRef{Number: v.Number, Head: h.Head}
			i := w.byNumber(v.Number)
			if h.Head == "" || i < 0 || w.prs[i].Head != h.Head || listed[ref] {
				continue
			}
			o, found := w.omitted[ref]
			switch {
			case found && !(o.contingent && v.Kind != Free):
				if o.shared {
					o = sharedHold(h, v.Number, o)
				}
			case v.Kind != Free && v.Line != "":
				o = omission{reason: v.Line, refused: v.Kind != NotJudged}
			default:
				o = omission{reason: noRuleNamed}
			}
			rows = append(rows, Unadmitted{Number: v.Number, Head: h.Head, Kind: v.Kind, Reason: o.reason, Refused: o.refused})
		}
	}
	for i, p := range w.prs {
		if p.Head == "" && w.subject(i) {
			rows = append(rows, Unadmitted{Number: p.Number, Kind: NotJudged, Reason: headNotRead})
		}
	}
	for _, ref := range w.s.Bot.InFlight {
		i := w.byNumber(ref.Number)
		switch {
		case i < 0 || w.prs[i].Head == ref.Head:
		case w.prs[i].Head == "":
			rows = append(rows, Unadmitted{Number: ref.Number, Head: ref.Head, Kind: NotJudged, Reason: headNotRead})
		default:
			rows = append(rows, Unadmitted{Number: ref.Number, Head: ref.Head, Kind: NotJudged,
				Reason: fmt.Sprintf("its head moved from %s to %s", ref.Head, w.prs[i].Head), Refused: true})
		}
	}
	return rows
}

func sharedHead(holder int) string {
	return fmt.Sprintf("it shares its head with #%d, which its head's check does not free", holder)
}

func sharedHold(h HeadVerdict, self int, o omission) omission {
	for _, kind := range []VerdictKind{Held, NotJudged} {
		for _, s := range h.PullRequests {
			if s.Number != self && s.Kind == kind {
				return omission{reason: sharedHead(s.Number), refused: kind == Held, contingent: true, shared: true}
			}
		}
	}
	o.refused = false
	return o
}
