package sessionmove

import (
	"errors"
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
	groups, stored, givenUp := map[group]int{}, 0, 0
	var aside []string
	for _, s := range a.sessions {
		if hasChangedNothing(s.entry) && s.pathToBe() != string(s.entry.Record.To) {
			givenUp++
		}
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
	if givenUp > 0 {
		fmt.Fprintf(&text, "%6d with an open move that had changed nothing, which is given up\n", givenUp)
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
	text.WriteString(wouldSetAside(a.Without))
	return Result{code, fmt.Sprintf("would set %s while nobody may sign in. Nothing was written.\n%s", counted(sum, "session"), text.String())}
}

func (s *oneOfAll) pathToBe() string {
	if s.choice.ask != nil {
		return string(s.choice.ask.To)
	}
	return s.path.Path
}

func gavePaths(looksAt []*oneOfAll, aside []asideOne) Result {
	var text strings.Builder
	named, set, left := 0, 0, 0
	for _, s := range looksAt {
		if s.choice.by != byNobody {
			named++
		}
		switch {
		case s.left != "":
			left++
			fmt.Fprintf(&text, "  left %s: %s\n", printable(s.session), printable(s.left))
		case s.choice.by != byNobody:
			set++
		}
	}
	first := fmt.Sprintf("set and read back: %d of %d. ", set, named)
	unmarked, words := asideWords(aside)
	text.WriteString(words)
	if left += unmarked; left > 0 {
		return Result{ExitOpen, fmt.Sprintf("%sLeft: %d. Run the same command again.\n%s", first, left, text.String())}
	}
	return Result{ExitOpen, first + "None left.\n" + text.String() + "Now let sessions sign in, and then run the same command again: it repairs the records.\n"}
}

func asideWords(aside []asideOne) (unmarked int, words string) {
	var left, text strings.Builder
	for _, s := range aside {
		note := ""
		switch {
		case errors.Is(s.unmarked, ErrNotReturned):
			note = fmt.Sprintf(" (its record could not be written: %v)", s.unmarked)
		case s.unmarked != nil:
			unmarked++
			fmt.Fprintf(&left, "  left %s: its record does not say unknown yet (%s)\n", printable(s.session), printable(s.unmarked.Error()))
			continue
		}
		fmt.Fprintf(&text, "  set aside %s%s. End its agent, and give the agent a new session\n", printable(s.session), note)
	}
	return unmarked, left.String() + text.String()
}

func wouldSetAside(sessions []string) string {
	var text strings.Builder
	for _, session := range sessions {
		fmt.Fprintf(&text, "  would set aside %s: its record then says unknown, also where it is in order, and neither side serves it\n", printable(session))
	}
	return text.String()
}

func (a *everyone) repairedAll(broken []*oneOfAll, aside []asideOne) Result {
	var left, would, toTell strings.Builder
	done, told, open, lefts, code := 0, 0, false, 0, ExitDone
	for _, s := range broken {
		text := strings.ReplaceAll(strings.TrimRight(s.result.Text, "\n"), "\n", "\n  ")
		switch {
		case s.result.Text == "":
			lefts, open = lefts+1, true
			fmt.Fprintf(&left, "  left %s: not begun\n", printable(s.session))
		case s.result.Code == ExitDone && a.Check:
			done++
			fmt.Fprintf(&would, "  %s %s\n", printable(s.session), text)
		case s.result.Code == ExitDone:
			if done++; tellsOfAGap(s.repair.record) {
				told++
			}
			if s.repair.repair.letter {
				fmt.Fprintf(&toTell, "  %s:%s", printable(s.session), strings.TrimPrefix(letterWords, " "))
			}
			if s.repair.repair.leavesMail {
				fmt.Fprintf(&toTell, "  %s:%s", printable(s.session), strings.TrimPrefix(mailWords, " "))
			}
		default:
			lefts++
			open = open || s.result.Code == ExitOpen
			if s.result.Code == ExitRefused {
				code = ExitRefused
			}
			fmt.Fprintf(&left, "  left %s: %s\n", printable(s.session), text)
		}
	}
	unmarked, words := asideWords(aside)
	if a.Check {
		words = wouldSetAside(a.Without)
	}
	lefts, open = lefts+unmarked, open || unmarked > 0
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
	return Result{code, first + ".\n" + would.String() + left.String() + toTell.String() + words}
}
