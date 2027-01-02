package sessionmove

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The exit codes of a run.
const (
	ExitDone    = 0
	ExitRefused = 1
	ExitUsage   = 2
	ExitOpen    = 75
)

// Result is how a run ended: the exit code, and the text for stdout.
type Result struct {
	Code int
	Text string
}

// Reason is why a run stopped: a word for programs and a line for a person.
type Reason struct {
	Code, Text string
}

func (r Reason) line() string { return printable(fmt.Sprintf("  %s: %s", r.Code, r.Text)) + "\n" }

func (r Reason) words() string { return printable(strings.TrimPrefix(r.Code+": "+r.Text, ": ")) }

func printable(text string) string {
	var out strings.Builder
	for len(text) > 0 {
		char, size := utf8.DecodeRuneInString(text)
		if char >= ' ' && char <= '~' {
			out.WriteByte(text[0])
		} else {
			out.WriteString(strings.Trim(quoted(text[:size]), `"`))
		}
		text = text[size:]
	}
	return out.String()
}

func quoted(name string) string { return strconv.QuoteToASCII(name) }

var plainName = regexp.MustCompile(`^[A-Za-z0-9_.:~*>-]+$`)

func shown(names ...string) string {
	texts := make([]string, len(names))
	for i, name := range names {
		if texts[i] = name; !plainName.MatchString(name) {
			texts[i] = quoted(name)
		}
	}
	return strings.Join(texts, ", ")
}

func lines(reasons []Reason) string {
	var text strings.Builder
	for _, reason := range reasons {
		text.WriteString(reason.line())
	}
	return text.String()
}

func refusalReason(code string, to native.Side) Reason {
	text, known := map[string]string{
		"not_offered":     "the stack does not offer native to it",
		"program_too_old": fmt.Sprintf("its program has not said that it can run %s. Start or update the program", to),
		"no_path":         "the sign-in service stores no path for it",
		"other_path":      "another request has changed its path",
		"transfer_used":   "the id of the move belongs to another session",
		"old_path_ended":  "the stack has ended the old path",
		"invalid":         "the sign-in service does not accept the request of this command",
		"not_operator":    "the login of this command may not move a session. Give it the right",
		"service_ended":   "an operator has ended this pod, or the tokens of its account up to this one. Start the same command in another pod, or with a token made since",
	}[code]
	if !known {
		text = "the sign-in service refused the request with a word that this command does not know"
	}
	return Reason{code, text}
}

func sessionEnded(path Path) Reason {
	next := "At its next connection it gets native where its program can run it and new sessions get native"
	if path.newest() != nil {
		next = "It had gone back to the old path, so it gets no new one. Start a new session in its place"
	}
	return Reason{"session_ended", "its old path has ended, by a person's decision or while it was long away. " + next}
}

func wrongPath(path string, wanted native.Side) *Reason {
	return &Reason{"other_path", fmt.Sprintf("another request has set its path to %s. Set it to %s with the operator's own entry, then run the same command again", path, wanted)}
}

func sideWords(path string) string {
	switch path {
	case "", PathUnknown:
		return "The sign-in service has not named a side."
	case PathNone:
		return "The sign-in service stores no path for it."
	case PathEnded:
		return "The sign-in service says that it has ended."
	}
	return fmt.Sprintf("The sign-in service says %s.", path)
}

func refused(sessionID, path, record string, reasons ...Reason) Result {
	var who string
	switch {
	case path == "" || path == PathUnknown:
		who = "the sign-in service has not named a side of " + sessionID
	case path == PathNone:
		who = "the sign-in service stores no path for " + sessionID
	case path == PathEnded:
		who = fmt.Sprintf("the sign-in service says that %s has ended", sessionID)
	case record == "":
		who = fmt.Sprintf("%s serves %s", path, sessionID)
	default:
		who = "the sign-in service says " + path
	}
	if record != "" {
		who += fmt.Sprintf(", the record of %s %s", sessionID, record)
	}
	return Result{ExitRefused, fmt.Sprintf("refused: %s. Nothing was written.\n%s", who, lines(reasons))}
}

// NotReached is the result of a call that found no hub, for err.
func NotReached(sessionID string, err error) Result {
	why := Reason{"no_hub", err.Error()}
	return Result{ExitRefused, fmt.Sprintf("refused: the hub was not reached, so the record of %s was not read, and a move can be open. Nothing was written.\n%s", sessionID, why.line())}
}

const (
	unreadRecord = "cannot be read"
	saysUnknown  = "does not say who serves it"
	noRecord     = "is missing"
)

func (r *run) recordWords() string {
	entry := r.stored
	switch {
	case r.storedErr != nil || entry.Damage != nil:
		return unreadRecord
	case entry.Record.State == native.TransferUnknown:
		return saysUnknown
	case entry.Revision == 0 && (r.revision > 0 || r.newest != nil):
		return noRecord
	}
	side := sideOf(entry.Record, r.path)
	if entry.Revision == 0 || string(side) == r.path || side == native.SideLegacy && (r.path == PathNone || r.path == PathEnded) {
		return ""
	}
	return fmt.Sprintf("says %s", side)
}

func notKnown(sessionID, path, record string, why *Reason, fault Reason) Result {
	reasons := fault.line()
	if why != nil && why.Code != fault.Code {
		reasons = why.line() + reasons
	}
	next := " Run the same command again: it says whether a move is open."
	if fault == laterRecord {
		next = ""
	}
	return Result{ExitOpen, fmt.Sprintf("not known: the record of %s %s, so a move can be open.\n%s  %s%s\n", sessionID, record, reasons, sideWords(path), next)}
}

func handedOver(record native.Transfer, left []behind) Result {
	change := record.Change
	text := fmt.Sprintf("handed over: native serves %s after %d, change %d\n", record.SessionID, change.Start.Seq, change.Place)
	if change.Start.Reason != "" {
		text = fmt.Sprintf("handed over: native serves %s from the oldest kept message, change %d\n  place: unknown (%s), so messages may be missing\n", record.SessionID, change.Place, change.Start.Reason)
	}
	text += lossWords(change.Start.Lost)
	for _, topic := range left {
		text += fmt.Sprintf("  left behind: %s (%s)\n", shown(topic.topic), topic.code)
	}
	return Result{ExitDone, text}
}

func endedOnOldSide(record native.Transfer, moved bool, why []Reason) Result {
	var text string
	switch {
	case moved && record.Change != nil:
		text = fmt.Sprintf("went back: legacy serves %s, change %d\n", record.SessionID, record.Change.Place)
	case moved:
		text = fmt.Sprintf("went back: legacy serves %s\n", record.SessionID)
	default:
		text = fmt.Sprintf("given up: legacy serves %s. The record of move %s is closed.\n", record.SessionID, record.TransferID)
	}
	switch {
	case why == nil:
		text += "  reason: an earlier run of this move ended it here, and its output says why\n"
	case moved:
		for _, reason := range why {
			text += fmt.Sprintf("  reason: %s\n", reason.words())
		}
	default:
		text += lines(why)
	}
	switch from := stayOnOldSide(record); {
	case from != nil && from.Start.Back != nil && (from.Start.Back.EndOwed != nil || from.Start.Back.Places != nil):
		text += "  owed: what its way back before this move has left open. Run the command with --to legacy.\n"
	case from == nil && !record.Kept:
		text += "  place: unknown, so the listener starts at the oldest kept message, and messages may be missing\n"
	}
	return Result{ExitRefused, text}
}

func waitsFor(record native.Transfer) string {
	if record.Request != nil {
		return "the sign-in service"
	}
	switch record.Step {
	case native.TransferStepEnd:
		return "the end of its list on native"
	case native.TransferStepLogins:
		if record.To == native.SideLegacy {
			return "the native logins to end"
		}
		return "the old logins to end"
	case native.TransferStepRead:
		if record.To == native.SideLegacy {
			return "the stores of the native side"
		}
		return "the old side's place and topics"
	case native.TransferStepDelete:
		return "the listener to delete the old consumer"
	}
	return "the end on the old side"
}

func timeText(at, now time.Time) string {
	at, now = at.UTC(), now.UTC()
	if at.Truncate(24*time.Hour) == now.Truncate(24*time.Hour) {
		return at.Format("15:04:05Z")
	}
	return at.Format(time.RFC3339)
}

func stillOpen(record native.Transfer, path string, person *Reason, now time.Time) Result {
	since := timeText(record.StepSince, now)
	text := fmt.Sprintf("still open: stopped while move %s waited for %s, since %s.\n", record.TransferID, waitsFor(record), since)
	if person != nil {
		text = fmt.Sprintf("still open: move %s waits for a person, since %s.\n%s", record.TransferID, since, person.line())
	}
	return Result{ExitOpen, fmt.Sprintf("%s  %s %s Run the same command again.\n", text, sideWords(path), servedWords(record))}
}

func stoppedBeforeTheMove(sessionID, path, record string) Result {
	says := sideWords(path)
	if record != "" {
		says += fmt.Sprintf(" The record %s.", record)
	}
	return Result{ExitOpen, fmt.Sprintf("stopped: no move of %s is open. Nothing was written.\n  %s Run the same command again.\n", sessionID, says)}
}

func takenOver(record native.Transfer, path string) Result {
	if record.State == native.TransferOpen {
		return Result{ExitOpen, fmt.Sprintf("still open: run %s took over, and it works on move %s.\n  %s %s\n", record.Run, record.TransferID, sideWords(path), servedWords(record))}
	}
	return Result{ExitOpen, fmt.Sprintf("taken over: run %s has ended move %s. The record says that %s serves %s.\n", record.Run, record.TransferID, sideOf(record, path), record.SessionID)}
}

func placeWords(start native.TransferStart) string {
	switch start.Source {
	case native.StartSourceServer:
		return fmt.Sprintf("%d, confirmed by the server", start.Seq)
	case native.StartSourceLogEnd:
		return fmt.Sprintf("%d, the end of the log, since the old side owes nothing", start.Seq)
	case native.StartSourceNote:
		return fmt.Sprintf("%d, from the listener's note", start.Seq)
	}
	if !start.At.IsZero() && start.Reason == "" {
		return fmt.Sprintf("%d, where legacy began, since legacy holds no later place", start.Seq)
	}
	return fmt.Sprintf("unknown (%s), so native starts at the oldest kept message, after %d", start.Reason, start.Seq)
}

func topicWords(list topicList) string {
	text := fmt.Sprintf("%d taken along, %d refused", len(list.taken), len(list.left))
	if len(list.left) > 0 {
		text += ": " + shown(list.left...)
	}
	return text
}
