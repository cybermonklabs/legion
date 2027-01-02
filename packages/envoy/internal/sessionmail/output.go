package sessionmail

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const notKnown = "not_known_here: the new path does not know this session. It may still be a living session on the old path.\n"

// ReportText formats only the report's declared metadata.
func ReportText(report Report) string {
	if report.Status == "not_known_here" {
		return notKnown
	}
	var out strings.Builder
	unread := make([]string, 0, len(report.Unread))
	for _, name := range report.Unread {
		unread = append(unread, string(name))
	}
	fmt.Fprintf(&out, "unread: %s\n", strings.Join(unread, ", "))
	fmt.Fprintf(&out, "session: %s at: %s\n", report.Session, date(report.At))
	fmt.Fprintf(&out, "mailbox_id: %s log_id: %s\n", known(string(report.MailboxID)), known(string(report.LogID)))
	if len(report.Reasons) == 0 {
		if len(report.Unread) == 0 {
			fmt.Fprintln(&out, "reasons: none; nothing holds it back")
		} else {
			fmt.Fprintln(&out, "reasons: none known; unread facts can hold mail back")
		}
	}
	for _, reason := range report.Reasons {
		fmt.Fprintf(&out, "reason: %s", reason.Code)
		if reason.By != "" {
			fmt.Fprintf(&out, " by: %s", reason.By)
		}
		if reason.Session != "" {
			fmt.Fprintf(&out, " session: %s", reason.Session)
		}
		if reason.Since != nil {
			fmt.Fprintf(&out, " since: %s", date(reason.Since))
		}
		optionalNumber(&out, "change", reason.Change)
		optionalNumber(&out, "seq", reason.Seq)
		optionalNumber(&out, "log_seq", reason.LogSeq)
		optionalNumber(&out, "lag_ms", reason.LagMS)
		optionalNumber(&out, "log_behind", reason.LogBehind)
		if reason.Why != "" {
			fmt.Fprintf(&out, " why: %s", reason.Why)
		}
		if reason.DirectMail != nil {
			fmt.Fprintf(&out, " direct_mail: %t", *reason.DirectMail)
		}
		switch {
		case reason.Code == "replaced" && reason.By == "" && !slices.Contains(report.Unread, "record"):
			fmt.Fprint(&out, "; the chain leads nowhere and mail stays here")
		case reason.Code == "fanout_still" && reason.Why == "":
			fmt.Fprint(&out, "; no owner runs for this slice, or it hangs")
		case reason.Code == "away" && reason.Since == nil:
			fmt.Fprint(&out, "; it stopped by itself or more than an hour ago")
		}
		fmt.Fprintln(&out)
	}
	if report.ReasonsLeftOut != nil {
		fmt.Fprintf(&out, "reasons_left_out: %s\n", num(report.ReasonsLeftOut))
	}
	fmt.Fprintln(&out, "Waiting counts can include copies hidden by rights and entries for a gap.")
	fmt.Fprintf(&out, "mailboxes: %s\n", listSize(report.Mailboxes))
	for _, mailbox := range report.Mailboxes {
		fmt.Fprintf(&out, "  mailbox: %s newest: %s\n", mailbox.Session, num(mailbox.Newest))
		if mailbox.Place == nil {
			fmt.Fprintln(&out, "    place: unknown")
		} else {
			fmt.Fprintf(&out, "    place: %s log_seq: %s log_id: %s\n", num(mailbox.Place.Seq), num(mailbox.Place.LogSeq), known(string(logOf(mailbox.Place.LogID, report.LogID))))
		}
		waiting := num(mailbox.Waiting)
		if mailbox.Waiting != nil && mailbox.WaitingIsLeast != nil && *mailbox.WaitingIsLeast {
			waiting = "at least " + waiting
		}
		fmt.Fprintf(&out, "    waiting: %s\n", waiting)
		fmt.Fprintf(&out, "    log_may_hold_more: %s\n", boolean(mailbox.LogMayHoldMore))
		if mailbox.LogMayHoldMore != nil && *mailbox.LogMayHoldMore {
			fmt.Fprintln(&out, "    Mail may remain in the log without a mailbox copy yet.")
		}
		fmt.Fprint(&out, "    oldest: ")
		switch {
		case !mailbox.Oldest.Present:
			fmt.Fprintln(&out, "unknown")
		case mailbox.Oldest.Value == nil:
			fmt.Fprintln(&out, "none")
		default:
			fmt.Fprintln(&out, copyText(*mailbox.Oldest.Value, report.LogID))
		}
		fmt.Fprintf(&out, "    withheld_newest: %s passed_unseen: %s\n", nullableNumber(mailbox.WithheldNewest), nullableNumber(mailbox.PassedUnseen))
	}
	fmt.Fprintf(&out, "mailboxes_left_out: %s\n", num(report.MailboxesLeftOut))
	fmt.Fprintf(&out, "at_host: %s\n", listSize(report.AtHost))
	for _, copy := range report.AtHost {
		fmt.Fprintf(&out, "  session: %s %s\n", copy.Session, copyText(copy, report.LogID))
	}
	fmt.Fprintf(&out, "at_host_left_out: %s\n", num(report.AtHostLeftOut))
	fmt.Fprintf(&out, "refused_above_place: %s\n", listSize(report.RefusedAbovePlace))
	for _, refusal := range report.RefusedAbovePlace {
		fmt.Fprintf(&out, "  seq: %s notice: %s\n", num(refusal.Seq), refusal.Notice)
	}
	fmt.Fprintf(&out, "refused_left_out: %s\n", num(report.RefusedLeftOut))
	fmt.Fprintln(&out, "Older refusals are omitted: the place has passed them; their dead-letter records remain for 72 hours.")
	fmt.Fprintf(&out, "gaps: %s\n", listSize(report.Gaps))
	for _, gap := range report.Gaps {
		fmt.Fprintf(&out, "  kind: %s session: %s mailbox_id: %s last_lost: %s since: %s noted: %s", gap.Kind, gap.Session, gap.MailboxID, num(gap.LastLost), date(gap.Since), boolean(gap.Noted))
		if gap.To != "" {
			fmt.Fprintf(&out, " to: %s", gap.To)
		}
		if gap.Reason != "" {
			fmt.Fprintf(&out, " reason: %s", gap.Reason)
		}
		fmt.Fprintln(&out)
	}
	fmt.Fprintf(&out, "gaps_left_out: %s\n", num(report.GapsLeftOut))
	progressText(&out, report.GivenAgain)
	fmt.Fprintf(&out, "late: %s\n", num(report.Late))
	fmt.Fprintf(&out, "fanout: %s\n", listSize(report.Fanout))
	for _, f := range report.Fanout {
		sessions := make([]string, 0, len(f.Sessions))
		for _, session := range f.Sessions {
			sessions = append(sessions, string(session))
		}
		fmt.Fprintf(&out, "  slice: %s sessions: %s passed: %s log_last: %s written_at: %s lag_ms: %s\n", num(f.Slice), strings.Join(sessions, ", "), num(f.Passed), num(f.LogLast), date(f.WrittenAt), num(f.LagMS))
	}
	return out.String()
}

// OutcomeText formats a give-again request's mark and what the report after it says of its delivery.
func OutcomeText(outcome Outcome) string {
	mark, report := outcome.Mark, outcome.Report
	switch mark.Status {
	case "marked":
	case "nothing":
		return "nothing: No handled copies were available. This try marked nothing.\n"
	case "not_known_here":
		return notKnown + "This try marked nothing.\n"
	case "replaced":
		return fmt.Sprintf("replaced: by: %s. This try marked nothing.\n", mark.By)
	default:
		return fmt.Sprintf("%s: This try marked nothing.\n", mark.Status)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "marked: given_at: %s from: %s to: %s ends_open: %s\n", date(mark.GivenAt), num(mark.From), num(mark.To), boolean(mark.EndsOpen))
	if *mark.EndsOpen {
		fmt.Fprintln(&out, "An unfinished earlier request was replaced.")
	}
	fmt.Fprintln(&out, "This is a stretch, not a count: copies may be skipped and are judged against present rights when delivered.")
	if outcome.ReportErr == nil {
		progressText(&out, report.GivenAgain)
	}
	if outcome.ReportErr != nil || report.Status != "report" || slices.Contains(report.Unread, "presence") {
		fmt.Fprintln(&out, "The session's present state is unknown.")
	}
	if slices.ContainsFunc(report.Reasons, func(reason Reason) bool { return reason.Code == "away" }) {
		fmt.Fprintln(&out, "delivery: away")
		fmt.Fprintln(&out, "The session gets this mail only at its next start, while retained within 72 hours.")
	}
	return out.String()
}

// PlaceSetText formats what became of a request to repair session's place.
func PlaceSetText(session string, set PlaceSet) string {
	switch set.Status {
	case "set":
		return fmt.Sprintf("set: session: %s place: %s log_seq: %s\nEverything that is still stored comes again, and the agent is told once that mail may be missing.\n", session, num(set.Place.Seq), num(set.Place.LogSeq))
	case "right":
		return fmt.Sprintf("right: session: %s place: %s log_seq: %s\nThe place is not wrong, so this try wrote nothing. A try before it can have set it.\nTo show handled mail again, use give-again.\n", session, num(set.Place.Seq), num(set.Place.LogSeq))
	case "not_there":
		return fmt.Sprintf("not_there: session: %s\nFan-out names a copy that is gone and has not ended by age, so the store has lost something.\nThis try wrote nothing. Follow the store's loss-recovery procedure first.\n", session)
	default:
		return notKnown + "This try wrote nothing.\n"
	}
}

func progressText(out *strings.Builder, progress List[Progress]) {
	switch {
	case progress == nil:
		fmt.Fprintln(out, "given_again: unknown")
	case len(progress) == 0:
		fmt.Fprintln(out, "given_again: none")
	default:
		fmt.Fprintf(out, "given_again: %d\n", len(progress))
		for _, p := range progress {
			fmt.Fprintf(out, "  session: %s since: %s given_at: %s next: %s to: %s\n", p.Session, date(p.Since), date(p.GivenAt), num(p.Next), num(p.To))
		}
	}
}

func copyText(copy Copy, currentLog StoreID) string {
	return fmt.Sprintf("seq: %s log_seq: %s log_id: %s message_id: %s first_at: %s", num(copy.Seq), num(copy.LogSeq), known(string(logOf(copy.LogID, currentLog))), known(string(copy.MessageID)), date(copy.FirstAt))
}
func logOf(own, current StoreID) StoreID {
	if own != "" {
		return own
	}
	return current
}
func known(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}
func num(value *Number) string {
	if value == nil {
		return "unknown"
	}
	return fmt.Sprint(*value)
}
func date(value *Number) string {
	if value == nil {
		return "unknown"
	}
	return time.UnixMilli(int64(*value)).UTC().Format(time.RFC3339Nano)
}
func boolean(value *bool) string {
	if value == nil {
		return "unknown"
	}
	return fmt.Sprint(*value)
}
func nullableNumber(value Nullable[Number]) string {
	if !value.Present {
		return "unknown"
	}
	if value.Value == nil {
		return "none"
	}
	return num(value.Value)
}
func optionalNumber(out *strings.Builder, name string, value *Number) {
	if value != nil {
		fmt.Fprintf(out, " %s: %s", name, num(value))
	}
}
func listSize[T any](list []T) string {
	if list == nil {
		return "unknown"
	}
	return fmt.Sprint(len(list))
}
