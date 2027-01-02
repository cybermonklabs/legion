package sessionmove

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func counted(count int, what string) string {
	if count == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", count, what)
}

func cannotBeRead(unread []*oneOfAll) Result {
	var text strings.Builder
	fmt.Fprintf(&text, "refused: %s cannot be read, and a wrong path could lose mail. No path was set.\n", counted(len(unread), "session"))
	for _, s := range unread {
		fmt.Fprintf(&text, "  %s %s\n", printable(s.session), s.unread.words())
	}
	text.WriteString("Use the newest version of this command, recover the store or the log, or set a session aside with --without.\n")
	return Result{ExitRefused, text.String()}
}

func (a *everyone) wouldGive() Result {
	type group struct {
		to native.Side
		by choiceBy
	}
	groups, stored := map[group]int{}, 0
	var aside []string
	for _, s := range a.sessions {
		switch ask := s.choice.ask; {
		case ask != nil:
			groups[group{ask.To, s.choice.by}]++
		case s.choice.by == bySignIn:
			stored++
		case s.choice.by == byOperator:
			aside = append(aside, s.session)
		}
	}
	var text strings.Builder
	sum := 0
	for _, by := range []struct {
		choiceBy
		words string
	}{{byRecord, "by the record"}, {byLog, "by the log"}, {byList, "by a list that has not ended by a move"}, {bySignIn, "by the sign-in service's own change"}} {
		for _, to := range []native.Side{native.SideNative, native.SideLegacy} {
			if count := groups[group{to, by.choiceBy}]; count > 0 {
				sum += count
				fmt.Fprintf(&text, "%6d to %s, %s\n", count, to, by.words)
			}
		}
	}
	if stored > 0 {
		fmt.Fprintf(&text, "%6d have their path already\n", stored)
	}
	others := "the old path when it comes back"
	if a.OldPathEnded {
		others = "the new path when it comes back, since the old one has ended"
	}
	fmt.Fprintf(&text, "  every other session gets %s\n", others)
	code := ExitDone
	for _, session := range aside {
		code = ExitRefused
		fmt.Fprintf(&text, "  %s needs --without: its newest change goes to the old path, which has ended, so nobody knows what came after\n", printable(session))
	}
	return Result{code, fmt.Sprintf("would set %s while nobody may sign in. Nothing was written.\n%s", counted(sum, "session"), text.String())}
}

func gavePaths(named []*oneOfAll, aside []string) Result {
	var text strings.Builder
	left := 0
	for _, s := range named {
		if s.left != "" {
			left++
			fmt.Fprintf(&text, "  left %s: %s\n", printable(s.session), printable(s.left))
		}
	}
	text.WriteString(asideWords(aside))
	first := fmt.Sprintf("set and read back: %d of %d. ", len(named)-left, len(named))
	if left > 0 {
		return Result{ExitOpen, fmt.Sprintf("%sLeft: %d. Run the same command again.\n%s", first, left, text.String())}
	}
	return Result{ExitOpen, first + "None left.\n" + text.String() + "Now let sessions sign in, and then run the same command again: it repairs the records.\n"}
}

func asideWords(aside []string) string {
	var text strings.Builder
	for _, session := range aside {
		fmt.Fprintf(&text, "  set aside %s. End its agent, and give the agent a new session\n", printable(session))
	}
	return text.String()
}

func (a *everyone) repairedAll(broken []*oneOfAll) Result {
	var left, would strings.Builder
	var letters []string
	done, told, open, lefts, code := 0, 0, false, 0, ExitDone
	for _, s := range broken {
		text := strings.ReplaceAll(strings.TrimRight(s.result.Text, "\n"), "\n", "\n  ")
		switch {
		case s.result.Code == ExitDone && a.Check:
			done++
			fmt.Fprintf(&would, "  %s %s\n", printable(s.session), text)
		case s.result.Code == ExitDone:
			if done++; tellsOfAGap(s.repair.record) {
				told++
			}
			if s.repair.repair.letter {
				letters = append(letters, printable(s.session))
			}
		default:
			if s.result.Text == "" {
				s.result.Code, text = ExitOpen, "not begun"
			}
			lefts++
			open = open || s.result.Code == ExitOpen
			if s.result.Code == ExitRefused {
				code = ExitRefused
			}
			fmt.Fprintf(&left, "  left %s: %s\n", printable(s.session), text)
		}
	}
	if code == ExitDone && open {
		code = ExitOpen
	}
	first := "repaired: " + counted(done, "record")
	if a.Check {
		first = "would repair: " + counted(done, "record") + ". Nothing was written"
	}
	switch {
	case told == 1:
		first += ", and 1 agent is told of a gap"
	case told > 1:
		first += fmt.Sprintf(", and %d agents are told of a gap", told)
	}
	switch {
	case lefts == 0 && !a.Check:
		first += ". Nothing is left"
	case lefts > 0:
		first += fmt.Sprintf(". Left: %d", lefts)
	}
	if open {
		first += ". Run the same command again"
	}
	text := first + ".\n" + would.String() + left.String()
	for _, session := range letters {
		text += "  " + session + ":" + strings.TrimPrefix(letterWords, " ")
	}
	return Result{code, text + asideWords(a.Without)}
}
