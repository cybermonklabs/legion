package specform

import (
	"fmt"
	"strings"
)

type Act string

const (
	ActRequest        Act = "request"  // an agent's approval request
	ActApproval       Act = "approval" // a person's approval
	ActParentApproval Act = "parent_approval"
	ActRestore        Act = "restore" // a reopen or the repair pass, which leaves the request resolved
)

const listedFindings = 20

// ListedFindings returns the most findings listed in the refusal text.
func ListedFindings() int { return listedFindings }

const (
	fixAndRequest  = "Fix each text, then request approval again."
	requestChanges = "To send these findings to the author, choose Request changes."
)

// Words is a refusal of the form in its two parts, so that a client can show the one without the
// other: Refusal is its head, which counts the texts that hold a finding (textsOf), one line for
// each of the first 20 findings, a count of the rest that more says how to list, and each line of
// notes; NextStep is the step that the reader takes next.
type Words struct {
	Refusal  string
	NextStep string
}

func (w Words) String() string {
	return w.Refusal + "\n" + w.NextStep
}

// Message is the refusal of act. findings is every finding, and total counts them.
func Message(act Act, findings []Finding, total int, more string, notes ...string) Words {
	switch act {
	case ActApproval:
		return refusal("Dispatch refused this approval", findings, total, more, notes, requestChanges)
	case ActParentApproval:
		return refusal("Dispatch refused this approval", findings, total, more, notes, "Ask the child architect to fix these findings before you approve the document.")
	case ActRestore:
		return refusal("Dispatch did not open this approval request again", findings, total, more, notes, fixAndRequest)
	default:
		return refusal("Dispatch refused this approval request", findings, total, more, notes, fixAndRequest)
	}
}

// ChangesReason is the reason that a person's Request changes sends to the author after Dispatch
// refused the person's approval, whole.
func ChangesReason(findings []Finding, total int, more string, notes ...string) string {
	return refusal("Dispatch refused my approval", findings, total, more, notes, fixAndRequest).String()
}

func UnreadLine(document string, version int, issue string) string {
	return fmt.Sprintf("Dispatch cannot read %s version %d of %s, an approved document under the root, so no rule compared its texts. "+
		"The list of terms can lack the terms of that version. "+
		"To change that, write a new version of that document and request its approval.", document, version, issue)
}

// UnreadOlderLine is the line that says that Dispatch cannot read version of document, an older
// approved version of a document of issue under the root. No list reads an older version: it only
// orders the definitions of its document, as a version that holds no term. A new version changes
// nothing of it, so the line names no way out.
func UnreadOlderLine(document string, version int, issue string) string {
	return fmt.Sprintf("Dispatch cannot read %s version %d of %s, an older approved version of a document under the root. "+
		"So the list orders the definitions of that document as if that version held no term.", document, version, issue)
}

// UnreadListFinding is the finding of a document that holds a definition of a term while version
// of document, the latest approved version of a document of issue under the root, is a version
// that the parser refuses for cause. No rule can compare the definition with the terms of that
// version, and R50 refuses a second definition, so the judgment refuses the definition: it fails
// closed, where a judgment of a document with no definition skips that version (UnreadLine). The
// way out is a new version of that document. When that document holds a definition too, and
// another such version refuses it in turn, a new version with no definition opens: the detail says
// so.
func UnreadListFinding(document string, version int, issue, cause string) Finding {
	return Finding{
		Node: document, Kind: KindDocument, Where: fmt.Sprintf("%s version %d of %s", document, version, issue), Rule: ruleUnreadable,
		Detail: fmt.Sprintf("Dispatch cannot read this approved version (%s), so it cannot compare its terms with the definitions of this request. "+
			"Write a new version of that document and request its approval. "+
			"If Dispatch refuses that request for the same reason, write that version with no definition first", cause),
		Issue: issue,
	}
}

// WithheldFrom is the finding as it is told to reader, who may not read the other document it
// names (Issue): "you", or "some readers of this request" for words every reader of a request
// reads alike, which a full member who reads that document reads too. Its own text stays, so the
// reader learns which of its texts breaks the form, and the words that name that document are
// replaced by words that name none, which say that a document reader may not read is the cause:
// the detail of a second definition, which for a term line outside Terms keeps that line's own
// cause, and the node, the place and the detail of an approved version Dispatch cannot read, whose
// node is that document's name (UnreadListFinding). A finding of no other document is itself.
func (f Finding) WithheldFrom(reader string) Finding {
	if f.Issue == "" {
		return f
	}
	hidden := "a document under the root that " + reader + " may not read"
	switch {
	case f.Rule == ruleTermSecondDefinition && f.Kind == KindTermLine:
		f.Detail = "an approved " + strings.TrimPrefix(hidden, "a ") + " defines this term. " +
			"This line has the form of a definition, but it is not under a heading Terms. If it is no definition, change its form. " +
			"If it is a definition, use another term, or ask a person who may read that document to change the definition there"
	case f.Rule == ruleTermSecondDefinition:
		f.Detail = "an approved " + strings.TrimPrefix(hidden, "a ") + " already defines this term. " +
			"Use another term, or ask a person who may read that document to change the definition there"
	case f.Rule == ruleUnreadable:
		f.Node = "that " + reader + " may not read"
		f.Where = "an approved version under the root"
		f.Detail = "Dispatch cannot read an approved version of " + hidden + ", " +
			"so it cannot compare its terms with the definitions of this request. " +
			"Ask a person who may read that document to write a new version of it"
	default:
		f.Node, f.Where = "that "+reader+" may not read", "a version under the root"
		f.Detail = hidden + " is part of this finding"
	}
	f.Issue = ""
	return f
}

func refusal(head string, findings []Finding, total int, more string, notes []string, next string) Words {
	var out strings.Builder
	fmt.Fprintf(&out, "%s, because %s the form of The Spec.", head, textsBreak(textsOf(findings), false))
	listed := findings[:min(len(findings), listedFindings)]
	for _, finding := range listed {
		out.WriteString("\n" + findingLine(finding))
	}
	if rest := total - len(listed); rest > 0 {
		if more == "" {
			fmt.Fprintf(&out, "\nAnd %d more.", rest)
		} else {
			fmt.Fprintf(&out, "\nAnd %d more: %s", rest, more)
		}
	}
	for _, note := range notes {
		out.WriteString("\n" + note)
	}
	return Words{Refusal: out.String(), NextStep: next}
}

// textsOf is how many texts hold one of findings. The findings of one text name its node, its
// kind, its place and its excerpt: two definitions of one term in one document share the node.
func textsOf(findings []Finding) int {
	texts := map[[4]string]bool{}
	for _, finding := range findings {
		texts[[4]string{finding.Where, string(finding.Kind), finding.Node, finding.Excerpt}] = true
	}
	return len(texts)
}

// Listing is the lines that list findings, the findings of version of document that a read lists,
// as the read route answers them and `dispatch spec-form` prints them. When refuses, the head
// comes first: it counts the texts that break the form as a refusal's head counts them. Then each
// finding has the line a refusal writes for it (findingLine). When findings is fewer than total,
// a last line says how many it lists, and the head counts those texts "or more", since a finding
// it leaves out can be of another text.
func Listing(document string, version int, refuses bool, findings []Finding, total int) []string {
	partial := total > len(findings)
	lines := make([]string, 0, len(findings)+2)
	if refuses && len(findings) > 0 {
		lines = append(lines, fmt.Sprintf("Dispatch refuses an approval request of %s version %d, because %s the form of The Spec.",
			document, version, textsBreak(textsOf(findings), partial)))
	}
	for _, finding := range findings {
		lines = append(lines, findingLine(finding))
	}
	if partial {
		lines = append(lines, fmt.Sprintf("Dispatch lists the first %d of the %d findings.", len(findings), total))
	}
	return lines
}

func findingLine(finding Finding) string {
	return fmt.Sprintf("- %s %s in %s: %s.", finding.Kind, finding.Node, finding.Where, finding.Detail)
}

func textsBreak(texts int, more bool) string {
	or := ""
	if more {
		or = " or more"
	}
	if texts == 1 {
		return "1 text" + or + " breaks"
	}
	return fmt.Sprintf("%d texts%s break", texts, or)
}
