package issuecmd

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	issueUpdateFieldsRule = "Issue update requires at least one field besides issue: status, title, labels, labels_add, priority, assignee, external_links, remove_external_link, route, parent, advances, components, repo, due_date, before, or after."
	issueUpdateDoneRule   = "status done requires a nonblank reason. An ordinary close sends it in the same write as the state; a fold records it on the event; an ended close sends it as the reason of Dispatch's close request"
	issueUpdateReasonRule = "reason goes only with status done"
	issueFoldSequence     = "A fold or an ended close requires --expected-sequence. Before the first attempt, read the child's last_seq with dispatch api --path '/api/v2/issues/<child>?exclude=artifacts' and pass it as --expected-sequence. " +
		"If a fold's reply is lost, repeat the same command with the original value. If an ended close's reply is lost, read the issue and run the command again only if it is not closed: " +
		"each run sends a new request_id, so Dispatch answers a repeat of a close that took effect with CLOSE_REVISION_STALE."
	issueEndedRule          = "ended goes with status done, reason and expected_sequence alone, and without folded_into"
	issueEndedRefusal       = issueEndedRule + ": an ended close sends one close request to Dispatch for work that was abandoned or superseded, and names no carrier. Use folded_into alone for a fold, and send other fields in a call of their own."
	issueEndedReasonRefusal = "an ended close's reason needs a visible character, a letter, digit, punctuation mark or symbol: Dispatch records it on the cancelled close for the person who reads why the work ended."
	issueLabelsRefusal      = "labels_add goes without labels. Use labels_add to keep existing labels or labels to replace the full set."
	issueRemoveLinkRefusal  = "remove_external_link goes without external_links, reason and status done. Remove the link in a separate call."
)

type updateArgs struct {
	status             *string
	reason             *string
	foldedInto         *string
	ended              bool
	includeChildren    bool
	unlinkChildren     bool
	title              *string
	labels             *[]string
	labelsAdd          *[]string
	priority           issues.Clearable[int]
	assignee           issues.Clearable[string]
	externalLinks      *[]string
	removeExternalLink *string
	route              *string
	parent             issues.Clearable[string]
	advances           *[]string
	advancesRevision   *int64
	expectedSequence   *int64
	components         json.RawMessage
	repo               *string
	dueDate            issues.Clearable[string]
	before             *string
	after              *string
	actor              *issues.Actor
}

func (a updateArgs) done() bool { return a.status != nil && *a.status == "done" }

func (a updateArgs) options() []string {
	var named []string
	if a.includeChildren {
		named = append(named, "include_children")
	}
	if a.unlinkChildren {
		named = append(named, "unlink_children")
	}
	return named
}

func (a updateArgs) patchFields() []string {
	var named []string
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"title", a.title != nil}, {"labels", a.labels != nil}, {"labels_add", a.labelsAdd != nil}, {"priority", a.priority.Set},
		{"assignee", a.assignee.Set}, {"external_links", a.externalLinks != nil}, {"folded_into", a.foldedInto != nil}, {"ended", a.ended},
		{"remove_external_link", a.removeExternalLink != nil}, {"route", a.route != nil}, {"parent", a.parent.Set},
		{"advances", a.advances != nil}, {"advances_revision", a.advancesRevision != nil}, {"components", a.components != nil},
		{"repo", a.repo != nil}, {"due_date", a.dueDate.Set}, {"before", a.before != nil}, {"after", a.after != nil},
	} {
		if field.set {
			named = append(named, field.name)
		}
	}
	return named
}

func (a updateArgs) changesAField() bool {
	return a.status != nil || a.title != nil || a.labels != nil || a.labelsAdd != nil || a.priority.Set || a.assignee.Set ||
		a.externalLinks != nil || a.removeExternalLink != nil || a.route != nil || a.parent.Set || a.advances != nil ||
		a.components != nil || a.repo != nil || a.dueDate.Set || a.before != nil || a.after != nil
}

func issueReasonProblem(a updateArgs) string {
	if a.done() {
		if a.reason == nil || strings.TrimSpace(*a.reason) == "" {
			return issueUpdateDoneRule + "."
		}
		return ""
	}
	if a.reason == nil {
		return ""
	}
	status := "an update without status done"
	if a.status != nil {
		status = "status " + *a.status
	}
	return fmt.Sprintf("%s: it is the note posted on the issue as it closes, and %s closes nothing. Drop reason, or set status done to close the issue.", issueUpdateReasonRule, status)
}

func issueStatusOptionsProblem(a updateArgs) string {
	options := a.options()
	if len(options) == 0 {
		return ""
	}
	named := strings.Join(options, " and ")
	var broken []string
	if a.includeChildren && a.unlinkChildren {
		broken = append(broken, "include_children does not go with unlink_children. The open children move with the issue or leave it, so name one of the two.")
	}
	if a.status == nil {
		broken = append(broken, fmt.Sprintf("status is required with %s. Add status, or drop %s.", named, named))
	}
	if others := a.patchFields(); len(others) > 0 {
		broken = append(broken, fmt.Sprintf("With %s, give status alone, with reason when the status is done or expected_sequence when it is not. This call also names %s. Send those fields in a call of their own.", named, strings.Join(others, ", ")))
	}
	return strings.Join(broken, " ")
}

func issueUpdateProblem(a updateArgs) string {
	endedAlone := len(a.options()) == 0 && !slices.ContainsFunc(a.patchFields(), func(field string) bool { return field != "ended" })
	var broken []string
	add := func(kept bool, message string) {
		if !kept && message != "" {
			broken = append(broken, message)
		}
	}
	reason := issueReasonProblem(a)
	add(reason == "", reason)
	add(a.foldedInto == nil || a.done(), "folded_into goes only with status done.")
	add(!a.ended || a.done() && endedAlone, issueEndedRefusal)
	add(!a.ended || a.reason == nil || visibleText(*a.reason), issueEndedReasonRefusal)
	add(a.foldedInto == nil && !a.ended || a.expectedSequence != nil, issueFoldSequence)
	add(a.labels == nil || a.labelsAdd == nil, issueLabelsRefusal)
	add(a.removeExternalLink == nil || a.externalLinks == nil && a.reason == nil && !a.done(), issueRemoveLinkRefusal)
	options := issueStatusOptionsProblem(a)
	add(options == "", options)
	if len(broken) > 0 {
		return strings.Join(broken, " ")
	}
	if !a.changesAField() {
		return issueUpdateFieldsRule
	}
	return ""
}

func closingReasonProblem(a updateArgs) string {
	if !a.done() || a.ended || a.foldedInto != nil || a.reason == nil {
		return ""
	}
	if n := units16(*a.reason); n > contracts.DispatchEventBodyMax {
		return fmt.Sprintf("--reason holds %d UTF-16 units; give at most 32,000", n)
	}
	return ""
}

var blankVisibleGlyphs = map[rune]bool{0x115F: true, 0x1160: true, 0x3164: true, 0xFFA0: true, 0x2800: true}

func visibleText(text string) bool {
	return strings.IndexFunc(text, func(character rune) bool {
		switch {
		case unicode.In(character, unicode.L, unicode.N, unicode.P, unicode.S):
			return !blankVisibleGlyphs[character]
		case unicode.Is(unicode.Cn, character):
			return !unicode.In(character, unicode.Noncharacter_Code_Point, unicode.Other_Default_Ignorable_Code_Point)
		}
		return false
	}) >= 0
}
