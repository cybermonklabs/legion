package sessionanswers

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The hosts record this before handing an accepted command to the runtime: Claude Code writes
// an attempt error, and Oh My Pi writes a reply. It is not a generic transport failure.
const stoppedBeforeCommand = "The message was not sent: this session closed before the command ran."

// Claude Code stores final output as a follow-up to this notice, not as the attempt's reply_id.
const commandWaitingSuffix = " is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply."

func commandOutcome(head, line, session string, deliveryError, reply *string) model.SessionAnswerCommandOutcome {
	if deliveryError != nil && *deliveryError == stoppedBeforeCommand {
		return model.SessionAnswerCommandNotSent
	}
	if reply == nil {
		return model.SessionAnswerCommandNotKnown
	}
	// The older Oh My Pi guard (MOVED_SESSION_REFUSAL) can also stop a Send before handoff.
	if *reply == stoppedBeforeCommand || *reply == "The message was not sent: this session is no longer the one open here." {
		return model.SessionAnswerCommandNotSent
	}
	if head == "!" {
		return shellOutcome(line, *reply)
	}

	// typedInputReply's refusals and Claude Code's commandPrintedNothing name the exact token
	// the person sent, not its arguments. The success replies for model and thinking picks
	// have their own frames. Other slash output is passed through without a completion envelope;
	// an arbitrary reply or a still-running notice cannot prove a command ran.
	if *reply == head+" runs only in the session's own terminal; nothing was sent." ||
		hasReplyValue(*reply, head+" was not run: ", "") {
		return model.SessionAnswerCommandRefused
	}
	if *reply == head+" ran in this session and printed nothing." || slashReportedRun(head, session, *reply) {
		return model.SessionAnswerCommandRan
	}
	return model.SessionAnswerCommandNotKnown
}

func slashReportedRun(head, session, reply string) bool {
	switch head {
	case "/model":
		return hasReplyValue(reply, "The session's model is now ", ".") ||
			hasReplyValue(reply, "Model set to ", ".")
	case "/effort":
		return hasReplyValue(reply, "The session's thinking level is now ", ".") ||
			hasReplyValue(reply, "Thinking set to ", ".")
	case "/session":
		first, _, _ := strings.Cut(reply, "\n")
		return first == "Session: "+session
	case "/compact":
		return strings.HasPrefix(reply, "Compaction complete")
	}
	return false
}

func hasReplyValue(reply, prefix, suffix string) bool {
	return len(reply) > len(prefix)+len(suffix) && strings.HasPrefix(reply, prefix) && strings.HasSuffix(reply, suffix)
}

// shellCommandReport and the shell refusals start with the exact stored line, then a blank line.
// Refusals are outside a fence. No words inside stdout can change the outcome of a report.
func shellOutcome(line, reply string) model.SessionAnswerCommandOutcome {
	report, ok := strings.CutPrefix(reply, line)
	if !ok {
		return model.SessionAnswerCommandNotKnown
	}
	report, ok = strings.CutPrefix(report, "\n\n")
	if !ok {
		return model.SessionAnswerCommandNotKnown
	}
	if hasReplyValue(report, "The command was not run: ", "") {
		return model.SessionAnswerCommandRefused
	}
	const nothingPrinted = "The command printed nothing."
	if report == nothingPrinted {
		return model.SessionAnswerCommandRan
	}
	if status, ok := strings.CutPrefix(report, nothingPrinted+"\n\n"); ok {
		if hasReplyValue(status, "The command could not start: ", "") {
			return model.SessionAnswerCommandRefused
		}
		return model.SessionAnswerCommandRan
	}

	fence, output, ok := strings.Cut(report, "\n")
	if ok && len(fence) >= 3 && strings.Trim(fence, "`") == "" {
		end := strings.Index(output, fence)
		if end > 0 && output[end-1] == '\n' {
			after := output[end+len(fence):]
			if after == "" || strings.HasPrefix(after, "\n\n") {
				return model.SessionAnswerCommandRan
			}
		}
	}
	return model.SessionAnswerCommandNotKnown
}
