// Package advice renders the advice that Dispatch puts beside the answer of a write, and runs the
// reads that the advice needs: the related-item check of the write, the ask blocks it added, the
// questions a person declined, and the lines that tell the writer what the issue asks of them next.
// Each hint names a command in the form of the Go dispatch, not a retired one.
package advice

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	wire "github.com/sjawhar/envoy/dispatchwire/advice"
	"github.com/sjawhar/envoy/dispatchwire/search"
)

// Hit is one related match of a related-item check, with its snippet tree left undecoded.
type Hit = search.WriteSuggestion[json.RawMessage]

// Suggestions is the result of one related-item check.
type Suggestions = search.Suggestions[Hit]

// Advice is the advice of one write, of an issue or of a document. IssueStatus is empty for the
// advice of a document.
type Advice = wire.WriteAdvice[Hit]

// Advised is the advice member of a write's answer.
type Advised = wire.Advised[Hit]

// SessionWritesSinceHumanMax is the largest count of session_writes_since_human: the server sends
// it for that many posts or more.
const SessionWritesSinceHumanMax = 100

const (
	editHelpCommand       = "dispatch artifact edit --help"
	approvalCommand       = "dispatch approval-request create"
	openerLineEnd         = ". An opening like `:::ask{…}` makes a block only as a line of its own, also after a list, quote or footnote marker, so as text it asks nobody. Mentioning the syntax on purpose? Put it in code. Run `" + editHelpCommand + "` for how to write one."
	noAskBlockLine        = "This spec holds no ask blocks. A person does not watch your chat. They see that you need them only through an open ask or a spec that waits for their approval. If the design needs a person's choice, add an ask block. If it does not, request approval with `" + approvalCommand + "`."
	supersededDesignLine  = "Meant to change the approved design? Request approval with `" + approvalCommand + "`. Meant a correction beside it? Tell the issue's architect, and keep the next one in a comment or in the plan."
	askQuestionCut        = 80
	openAskLinesMax       = 2
	cadenceStopAt         = 6
	cadenceFrom           = 3
	revertingAskLineTail  = "Dispatch writes back what the person answered when the document next settles, so this change does not last. A different question needs a new ask."
	movedApprovalLineHead = "it waits on an agent now, not on the person, and nothing tells the person."
)

// Options says what the write was: a reply to an ask, a write of an issue's primary spec or of a
// plan, an issue update that sets the status, a reply to the caller's own ask, and whether Legion
// runs the issue (LegionRunsPostedIssue).
type Options struct {
	AskReply        bool
	PrimarySpec     bool
	Plan            bool
	SetsStatus      bool
	ReplyToOwnAsk   bool
	LegionRunsIssue bool
}

// Lines is the advice of a write by tool, the name of today's tool, on key, the issue or project
// that the write names. It is the port of renderAdvice of the TypeScript dispatch: each line names
// the Go form of the command it advises. No advice gives no line.
func Lines(tool, key string, a *Advice, opts Options) []string {
	if a == nil {
		return nil
	}
	issueAdvice := a.IssueStatus != ""
	var lines []string
	issueOrArtifact := tool == "dispatch_issue" || tool == "dispatch_artifact"
	if a.DocumentBlocks != nil {
		if u := a.UnparsedOpeners; u != nil && u.Count > 0 && issueOrArtifact {
			quoted := make([]string, len(u.Examples))
			for i, example := range u.Examples {
				quoted[i] = jsString(example)
			}
			subject := "1 typed-block opening in this document is text, not a block"
			if u.Count != 1 {
				subject = strconv.Itoa(u.Count) + " typed-block openings in this document are text, not blocks"
			}
			lines = append(lines, subject+": "+strings.Join(quoted, ", ")+openerLineEnd)
		}
		if a.DecisionBlocks == 0 && opts.PrimarySpec && issueOrArtifact {
			lines = append(lines, noAskBlockLine)
		}
	}
	if a.IssueStatus == "triage" && !isTrue(a.LegionManagedStatus) && tool != "dispatch_issue" &&
		!(tool == "dispatch_issue_update" && opts.SetsStatus) {
		lines = append(lines, key+" is still in triage — nobody can see its development status. See the `using-dispatch` skill.")
	}
	if issueAdvice && len(a.YourOpenAsks) > 0 && namesOpenAsks(tool, opts) {
		for _, ask := range a.YourOpenAsks[:min(len(a.YourOpenAsks), openAskLinesMax)] {
			lines = append(lines, fmt.Sprintf("You still have an open ask on %s: \"%s\" (%s). Still needed? See the `using-dispatch` skill.", key, cutText(ask.Question, askQuestionCut), ask.ID))
		}
	}
	editsDocument := tool == "dispatch_doc_edit" || tool == "dispatch_artifact"
	if moved := a.MovedApprovalRequest; moved != nil && editsDocument {
		if line, ok := movedApprovalLine(moved); ok {
			lines = append(lines, line)
		}
	}
	if a.EditBlocks != nil {
		for _, ask := range a.AnsweredAsksReverting {
			lines = append(lines, fmt.Sprintf("This edit changed what the answered ask %s asks: \"%s\". %s", ask.ID, cutText(ask.Question, askQuestionCut), revertingAskLineTail))
		}
	}
	if s := a.SupersededApproval; s != nil && editsDocument {
		lines = append(lines, supersededLine(s, key, opts.Plan))
	}
	if count, ok := cadence(tool, a, opts.AskReply); ok && !opts.LegionRunsIssue {
		middle := "Progress ledger or scratchpad? If so, stop."
		if count >= cadenceStopAt {
			middle = "Stop posting here until a human replies or your next check-in reminder comes. Then post what you held back."
		}
		sent := strconv.Itoa(count)
		if count == SessionWritesSinceHumanMax {
			sent += " or more"
		}
		lines = append(lines, fmt.Sprintf("Posted. You've sent %s messages on %s with no human response. %s See the `using-dispatch` skill.", sent, key, middle))
	}
	return lines
}

// OtherLines returns the lines of render, or one line that names why render failed, so a failure
// of the advice never hides the answer of the write.
func OtherLines(render func() ([]string, error)) []string {
	lines, err := render()
	if err != nil {
		return []string{"Other advice could not be shown: " + err.Error()}
	}
	return lines
}

func namesOpenAsks(tool string, opts Options) bool {
	switch tool {
	case "dispatch_message", "dispatch_doc_edit", "dispatch_issue_update", "dispatch_issue_blocker_add", "dispatch_issue_blocker_remove":
		return true
	case "dispatch_comment":
		return !opts.ReplyToOwnAsk
	}
	return false
}

func cadence(tool string, a *Advice, askReply bool) (int, bool) {
	if a == nil || a.IssueStatus == "" || a.SessionWritesSinceHuman == nil {
		return 0, false
	}
	posts := tool == "dispatch_message" || tool == "dispatch_ask" || (tool == "dispatch_comment" && !askReply)
	count := *a.SessionWritesSinceHuman
	return count, posts && count >= cadenceFrom
}

func movedApprovalLine(moved *wire.MovedApprovalRequest) (string, bool) {
	var clauses []string
	firstAsked := 0
	for _, document := range moved.Documents {
		if document.RequestedVersion < document.Version {
			if clauses == nil {
				firstAsked = document.RequestedVersion
			}
			clauses = append(clauses, fmt.Sprintf("%s asked about version %d and is now version %d", document.Name, document.RequestedVersion, document.Version))
		}
	}
	if len(clauses) == 0 || (moved.Issue == "" && moved.Project == "") {
		return "", false
	}
	first := moved.Documents[0]
	verification := false
	for _, document := range moved.Documents[1:] {
		verification = verification || document.Role == "verification"
	}
	command := handBackCommand(moved.Issue, first, verification, firstAsked)
	return fmt.Sprintf("This write moved the open approval request (ask %s): %s %s. Once the human has agreed to every point in it, hand the same request back: %s. Not yours to hand back? Tell the issue's architect.",
		moved.AskID, movedApprovalLineHead, strings.Join(clauses, "; "), command), true
}

func handBackCommand(issue string, first wire.MovedApprovalDocument, verification bool, summaryVersion int) string {
	ref := first.ArtifactID
	flags := ""
	if issue != "" && first.Primary {
		ref = issue + "/spec"
		if verification {
			flags = " --include-verification"
		}
	}
	return fmt.Sprintf("%s --artifact %s%s --summary '<what changed since version %d>'", approvalCommand, ref, flags, summaryVersion)
}

func supersededLine(s *wire.SupersededApproval, key string, plan bool) string {
	parts := []string{fmt.Sprintf("Stored version %d, superseding version %d, which %s approved. That approval is stale until someone approves version %d or a later write stores the text of version %d again exactly, with no ask block in it decided since.",
		s.Version, s.ApprovedVersion, s.ApprovedBy, s.Version, s.ApprovedVersion)}
	if len(s.DesignGates) > 0 {
		named := make([]string, len(s.DesignGates))
		for i, gate := range s.DesignGates {
			named[i] = gate.Issue + ", step " + gate.Step
		}
		tree := "each"
		if len(s.DesignGates) == 1 {
			tree = "its"
		}
		parts = append(parts, fmt.Sprintf("A Legion design gate records this document, so every READY in %s tree is refused until that approval comes back: %s.", tree, strings.Join(named, "; ")))
	}
	if plan {
		parts = append(parts, fmt.Sprintf("A plan is approved by its plan review, and Dispatch refuses a request for a person's approval of a plan. Once a plan review approves version %d, record it with `dispatch artifact approve %s/plan@v%d`.", s.Version, key, s.Version))
	} else {
		parts = append(parts, supersededDesignLine)
	}
	return strings.Join(parts, " ")
}

func isTrue(b *bool) bool { return b != nil && *b }

func cutText(text string, limit int) string {
	units := 0
	for at, r := range text {
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		if units+width > limit {
			return text[:at]
		}
		units += width
	}
	return text
}

func jsString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
