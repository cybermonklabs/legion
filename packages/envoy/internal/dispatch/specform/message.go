package specform

import (
	"fmt"
	"strings"
)

type Act string

const (
	ActRequest        Act = "request"
	ActApproval       Act = "approval"
	ActParentApproval Act = "parent_approval"
	ActRestore        Act = "restore"
)

const listedFindings = 20

func ListedFindings() int { return listedFindings }

const (
	fixAndRequest  = "Fix each text, then request approval again."
	requestChanges = "To send these findings to the author, choose Request changes."
)

type Words struct {
	Refusal  string
	NextStep string
}

func (w Words) String() string {
	return w.Refusal + "\n" + w.NextStep
}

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

func ChangesReason(findings []Finding, total int, more string, notes ...string) string {
	return refusal("Dispatch refused my approval", findings, total, more, notes, fixAndRequest).String()
}

func UnreadLine(document string, version int, issue string) string {
	return fmt.Sprintf("Dispatch cannot read %s version %d of %s, an approved document under the root, so no rule compared its texts. "+
		"The list of terms can lack the terms of that version. "+
		"To change that, write a new version of that document and request its approval.", document, version, issue)
}

func UnreadOlderLine(document string, version int, issue string) string {
	return fmt.Sprintf("Dispatch cannot read %s version %d of %s, an older approved version of a document under the root. "+
		"So the list orders the definitions of that document as if that version held no term.", document, version, issue)
}

func UnreadListFinding(document string, version int, issue, cause string) Finding {
	return Finding{
		Node: document, Kind: KindDocument, Where: fmt.Sprintf("%s version %d of %s", document, version, issue), Rule: ruleUnreadable,
		Detail: fmt.Sprintf("Dispatch cannot read this approved version (%s), so it cannot compare its terms with the definitions of this request. "+
			"Write a new version of that document and request its approval. "+
			"If Dispatch refuses that request for the same reason, write that version with no definition first", cause),
		Issue: issue,
	}
}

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
	f.Issue, f.Source = "", ""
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

func textsOf(findings []Finding) int {
	texts := map[[4]string]bool{}
	for _, finding := range findings {
		texts[[4]string{finding.Where, string(finding.Kind), finding.Node, finding.Excerpt}] = true
	}
	return len(texts)
}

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
