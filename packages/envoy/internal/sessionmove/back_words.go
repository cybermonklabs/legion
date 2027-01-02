package sessionmove

import (
	"fmt"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func servedWords(record native.Transfer) string {
	if record.To == native.SideLegacy && (record.Step == native.TransferStepAsk || record.Step == native.TransferStepLogins) {
		return fmt.Sprintf("Only a program of %s that is connected to native is served now.", record.SessionID)
	}
	return fmt.Sprintf("Nobody serves %s now.", record.SessionID)
}

func startWords(start native.TransferStart) string {
	switch start.Source {
	case native.StartSourceEnd:
		return fmt.Sprintf("the end of its list, since another session gets its mail from %d on", start.Seq)
	case native.StartSourceNone:
		return fmt.Sprintf("unknown (%s), so legacy starts after %d, and messages may be missing", start.Reason, start.Seq)
	}
	return fmt.Sprintf("%d, up to which native has settled all", start.Seq)
}

func wentBack(record native.Transfer, notBrought []string, why []Reason, now time.Time) Result {
	change := record.Change
	if change == nil || change.Side == native.SideNative {
		if why == nil {
			why = []Reason{{Text: "an earlier run of this move ended it here, and its output says why"}}
		}
		return Result{ExitRefused, fmt.Sprintf("given up: native serves %s. The record of move %s is closed.\n%s", record.SessionID, record.TransferID, reasonLines(why))}
	}
	if change.Start == nil {
		return Result{ExitDone, fmt.Sprintf("legacy serves %s, change %d\n", record.SessionID, change.Place)}
	}
	start := *change.Start
	text := fmt.Sprintf("handed back: legacy serves %s after %d, change %d\n", record.SessionID, start.Seq, change.Place)
	if start.Reason != "" {
		text += fmt.Sprintf("  place: unknown (%s), so messages may be missing\n", start.Reason)
	}
	text += lossWords(start.Lost) + leftWords(start, notBrought)
	if start.Back == nil {
		return Result{ExitDone, text}
	}
	back, code := *start.Back, ExitDone
	if back.WentTo != nil {
		text += fmt.Sprintf("  its mail went to %s since %s\n", shown(back.WentTo.SessionID), back.WentTo.Since.Format(time.RFC3339))
	}
	if back.EndOwed != nil {
		code = ExitOpen
		text += "  owed: the end of its list on native. Run the same command again.\n"
	}
	switch places := back.Places; {
	case places == nil:
	case now.Before(places.Until):
		code = ExitOpen
		text += fmt.Sprintf("  owed: whether fan-out had read all. Run the same command again before %s.\n", timeText(places.Until, now))
	default:
		text += fmt.Sprintf("  nobody could tell whether fan-out had read all, so the agent hears that messages since %s may be missing\n", places.Since.Format(time.RFC3339))
	}
	return Result{code, text}
}

func lossWords(lost []native.TransferLoss) string {
	var text strings.Builder
	for _, loss := range lost {
		orEarlier := ""
		if loss.OpenStart {
			orEarlier = " or earlier"
		}
		fmt.Fprintf(&text, "  messages may be missing since %s%s, and the agent is told\n", loss.Since.Format(time.RFC3339), orEarlier)
	}
	return text.String()
}

func reasonLines(why []Reason) string {
	var text strings.Builder
	for _, reason := range why {
		fmt.Fprintf(&text, "  reason: %s\n", reason.words())
	}
	return text.String()
}

func leftLines(start native.TransferStart, notBrought []string) []Reason {
	var texts []Reason
	if start.Reason == native.FloorUnknownNoList {
		texts = append(texts, Reason{Text: "topics: nobody knows any longer which it followed last, so the agent is told to check its topics"})
	}
	if len(notBrought) > 0 {
		texts = append(texts, Reason{Text: "topics: legacy does not bring " + shown(notBrought...) + ", and the agent is told"})
	}
	if start.Back == nil {
		return texts
	}
	if unread := start.Back.UnreadSince; !unread.IsZero() {
		texts = append(texts, Reason{Text: fmt.Sprintf("stays behind: its own unread mail since %s, as far as it is on topics that it no longer follows", unread.Format(time.RFC3339))})
	}
	left := start.Back.Left
	if left == nil {
		return texts
	}
	if !left.Known {
		texts = append(texts, Reason{Text: "stays behind: nobody could count it, so unread mail of sessions that it replaced can be there"})
	}
	if left.Messages > 0 {
		text := fmt.Sprintf("stays behind: %d unread messages since %s", left.Messages, left.OldestAt.Format(time.RFC3339))
		text += among(" for the replaced sessions ", left.Sessions, left.MoreSessions)
		text += among(" from ", left.Senders, 0)
		if left.MoreSenders {
			text += " and others"
		}
		texts = append(texts, Reason{Text: text})
	}
	if text := among("stays behind: mail for its subagents ", left.Subagents, left.MoreSubagents); text != "" {
		texts = append(texts, Reason{Text: text})
	}
	return texts
}

func among(before string, names []string, more uint64) string {
	switch {
	case len(names) == 0 && more == 0:
		return ""
	case len(names) == 0:
		return fmt.Sprintf("%s%d of them", before, more)
	case more == 0:
		return before + shown(names...)
	}
	return fmt.Sprintf("%s%s and %d more", before, shown(names...), more)
}

func leftWords(start native.TransferStart, notBrought []string) string {
	var text strings.Builder
	for _, line := range leftLines(start, notBrought) {
		text.WriteString("  " + line.words() + "\n")
	}
	return text.String()
}
