package sessionmove

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	goesOnWhereItWas = "It goes on where it was."
	letterWords      = "  a letter about its way back may never have been sent. Tell its agent that messages may be missing\n"
	mailWords        = "  its mail on legacy does not come along. Tell its agent that messages may be missing\n"
	placeWordsOfNone = "  place: unknown, so the listener starts at the oldest kept message, and messages may be missing\n"
	topicsOfNoList   = "  topics: nobody knows any longer which it followed last, so messages may be missing, and the agent is told\n"
)

func servesWords(sessionID string, side native.Side, change *native.TransferChange) string {
	if change == nil {
		return fmt.Sprintf("%s serves %s", side, sessionID)
	}
	return fmt.Sprintf("%s serves %s, change %d", side, sessionID, change.Place)
}

func (r *run) foundWords(entry Entry) string {
	record := entry.Record
	switch {
	case entry.Revision == 0:
		return "is missing"
	case entry.Damage != nil:
		return "is damaged"
	case record.State == native.TransferUnknown:
		return saysUnknown
	}
	return "is behind and names " + changeWords(recorded(record.Change))
}

func signInWords(path Path) string {
	newest := path.newest()
	switch {
	case newest != nil:
		return changeWords(newest)
	case path.Path == PathNone:
		return "no path and no change"
	}
	return path.Path + ", and no change"
}

func oneReason(all []Reason) *Reason {
	one := all[0]
	for _, more := range all[1:] {
		one.Text += fmt.Sprintf("; %s: %s", more.Code, more.Text)
	}
	return &one
}

func (r *repairing) sayToTell(say func(label, text string)) {
	if r.letter {
		say("tell", strings.TrimSpace(letterWords))
	}
	if r.leavesMail {
		say("tell", strings.TrimSpace(mailWords))
	}
}

func (r *run) repaired() Result {
	record := r.record
	_, start := stayOf(record.Change)
	var result Result
	switch change := record.Change; {
	case change != nil && change.Side == native.SideLegacy && start != nil, r.To == native.SideLegacy && !r.repair.stands:
		result = wentBack(record, r.notBrought(start), r.why, r.Clock.Now())
	case change != nil && change.Side == native.SideNative:
		result = handedOver(record, r.behind)
	default:
		result = endedOnOldSide(record, r.moved, r.why)
	}
	first, rest, _ := strings.Cut(result.Text, "\n")
	if r.repair.stands {
		first, rest = r.standsWords(rest)
	} else {
		_, first, _ = strings.Cut(first, ": ")
	}
	if result.Code == ExitRefused {
		result.Code = ExitDone
	}
	result.Text = "repaired: " + first + "\n" + rest
	return result
}

func (r *run) standsWords(rest string) (first, lines string) {
	change := r.record.Change
	side := sideOf(r.record, r.path)
	first = servesWords(r.Session, side, change) + ". " + goesOnWhereItWas
	switch {
	case change == nil:
		if side == native.SideLegacy && !r.record.Kept {
			lines += placeWordsOfNone
		}
		if r.repair.letter {
			lines += letterWords
		}
		if r.repair.leavesMail {
			lines += mailWords
		}
	case side == native.SideNative:
		if change.Start.Reason == native.FloorUnknownNoList {
			lines += topicsOfNoList
		}
		lines += lossWords(change.Start.Lost)
	case change.Start != nil:
		lines = rest
	}
	return first, lines
}

func (r *run) wouldBe() Result {
	first, rest, _ := strings.Cut(strings.TrimPrefix(r.repaired().Text, "repaired: "), "\n")
	return Result{ExitDone, "would repair: " + strings.TrimSuffix(first, ".") + ". Nothing was written.\n" + rest}
}

func (r *run) wouldRepair(record native.Transfer, old OldState) Result {
	if record.State == native.TransferClosed {
		r.record, r.repair.stands = record, true
		return r.wouldBe()
	}
	text := fmt.Sprintf("would repair: %s goes on as a move, and nobody serves %s until it is over. Nothing was written.\n%s",
		changeWords(recorded(record.Change)), r.Session, lossWords(r.repair.untold))
	if record.To == native.SideLegacy {
		return Result{ExitDone, text}
	}
	return r.wouldGoOn(text, old)
}

func (r *run) wouldGoOn(text string, old OldState) Result {
	if r.repair.oldPathEnded {
		return Result{ExitDone, text}
	}
	if against := r.Served.sort(r.Session, old).against; len(against) > 0 {
		return Result{ExitRefused, text + "It would stay open for a person:\n" + lines(against)}
	}
	return Result{ExitDone, text}
}
