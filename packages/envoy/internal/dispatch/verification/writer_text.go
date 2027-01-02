package verification

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// checkRunTitleBytes bounds the run's title, which GitHub shows on one line.
const checkRunTitleBytes = 255

// DecidedPR is one deciding pull request at a head, as the check run names it.
type DecidedPR struct {
	Repo     string // owner/name, lower case
	Number   int
	Issue    string // "" where no issue owns the pull request
	Private  bool   // the issue's project is private (projects.visibility = 'private')
	Revision int64  // its stored decision's revision
	Decision Decision
}

// CheckRunText gives the conclusion ("success" or "failure"), title and summary of the one
// Dispatch verification run at a head that prs decide. The run is a success only where at least one
// pull request decides the head and each has an issue and a decision that passes. The summary has,
// for each pull request in number order, its line, the line that tells the assignee to accept it
// where it is not a Legion pull request and misses its acceptance, and the line that reads its
// stored decision. origin is Dispatch's canonical origin (DISPATCH_SERVER_URL): that last line
// links the stored decision there (decisionLink) and names the command that prints it. Where origin
// is "", it names the command alone, since GitHub would read a link with no origin as one of its
// own pages. It names no issue key, check, task or detail of an issue of a private project, and
// neither does the link.
func CheckRunText(origin string, prs []DecidedPR) (conclusion, title, summary string) {
	prs = slices.Clone(prs)
	slices.SortStableFunc(prs, func(a, b DecidedPR) int {
		return cmp.Or(cmp.Compare(a.Number, b.Number), strings.Compare(a.Repo, b.Repo))
	})
	var lines []checkRunLine
	for _, pr := range prs {
		lines = append(lines, pr.lines(origin)...)
	}
	summary = checkRunSummary(lines)
	if len(prs) == 0 {
		return "failure", "No pull request decides this commit", summary
	}
	legion := false
	for _, pr := range prs {
		if !pr.passes() {
			title, _ = text.HeadBytes(fmt.Sprintf("Missing for #%d: %s", pr.Number, pr.firstMissing()), checkRunTitleBytes)
			return "failure", title, summary
		}
		legion = legion || pr.Decision.LegionPR
	}
	if legion {
		return "success", "Checks, attestations and acceptance stand at this commit", summary
	}
	return "success", "Checks and acceptance stand at this commit", summary
}

func (pr DecidedPR) passes() bool {
	return pr.Issue != "" && pr.Decision.Pass
}

// firstMissing is what the title of a run that pr fails names after "Missing for #<n>: ".
func (pr DecidedPR) firstMissing() string {
	switch {
	case pr.Issue == "":
		return pr.noIssue()
	case pr.Private:
		return fmt.Sprintf("%d items of an issue of a private project", len(pr.Decision.Missing))
	case len(pr.Decision.Missing) > 0:
		return pr.Decision.Missing[0].Detail
	}
	return ""
}

func (pr DecidedPR) noIssue() string {
	return fmt.Sprintf("#%d has no issue", pr.Number)
}

// checkRunLine is one line of a run's summary. read marks the line that reads a stored decision,
// which the summary keeps whatever it leaves out.
type checkRunLine struct {
	text string
	read bool
}

// lines is pr's lines of the summary, whose last reads its stored decision on origin. A pull request
// with no issue has no stored decision to read.
func (pr DecidedPR) lines(origin string) []checkRunLine {
	if pr.Issue == "" {
		return []checkRunLine{{text: pr.noIssue()}}
	}
	d := pr.Decision
	var line strings.Builder
	if pr.Private {
		fmt.Fprintf(&line, "#%d (an issue of a private project), decision %d: counted %d records; ", pr.Number, pr.Revision, len(d.Counted))
		if d.Pass {
			line.WriteString("passes")
		} else {
			fmt.Fprintf(&line, "%d items missing", len(d.Missing))
		}
	} else {
		who := "not Legion"
		if d.LegionPR {
			who = "Legion"
		}
		fmt.Fprintf(&line, "#%d (%s, %s), decision %d: counted %d check results, %d attestations, %d acceptance records",
			pr.Number, pr.Issue, who, pr.Revision, countOfKind(d.Counted, KindCheck), countOfKind(d.Counted, KindAttestation), countOfKind(d.Counted, KindAcceptance))
		if d.Pass {
			line.WriteString("; passes")
		}
		for _, m := range d.Missing {
			fmt.Fprintf(&line, "; missing %s: %s", m.Kind, m.Detail)
		}
	}
	lines := []checkRunLine{{text: line.String()}}
	if !pr.Private && !d.LegionPR && slices.ContainsFunc(d.Missing, func(m Missing) bool { return m.Kind == KindAcceptance }) {
		lines = append(lines, checkRunLine{text: fmt.Sprintf("%[1]s's assignee accepts #%[2]d: dispatch accept --issue %[1]s --pull-request %[3]s#%[2]d, or Accept in the Acceptance row of %[1]s's page.",
			pr.Issue, pr.Number, pr.Repo)})
	}
	return append(lines, checkRunLine{text: pr.readLine(origin), read: true})
}

// readLine is the line that reads pr's stored decision: a link to it on origin and the command
// that prints it, or the command alone where origin is "".
func (pr DecidedPR) readLine(origin string) string {
	command := fmt.Sprintf("dispatch verification --repo %s --pr %d --revision %d", pr.Repo, pr.Number, pr.Revision)
	if origin == "" {
		return "Read the decision: " + command
	}
	return fmt.Sprintf("Read the decision: [%s#%d (%s) at revision %d](%s), or %s", pr.Repo, pr.Number, pr.Issue, pr.Revision, pr.decisionLink(origin), command)
}

// decisionLink is the address on origin of pr's stored decision: the route GET
// /api/v2/verification at its repository, number and revision, which answers the decision as it
// was stored. It names nothing of the issue, so a run may carry it where the issue is of a private
// project; the route names the items only to a caller who can see that project.
func (pr DecidedPR) decisionLink(origin string) string {
	return strings.TrimSuffix(origin, "/") + "/api/v2/verification?repo=" + url.QueryEscape(pr.Repo) +
		"&number=" + strconv.Itoa(pr.Number) + "&revision=" + strconv.FormatInt(pr.Revision, 10)
}

func countOfKind(records []Record, kind string) int {
	n := 0
	for _, r := range records {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

// checkRunSeparator parts the lines of a summary, which GitHub renders as Markdown, into paragraphs.
const checkRunSeparator = "\n\n"

// checkRunSummary joins lines within mergewindow.MaxSummaryBytes. Where they do not all fit, it keeps
// every line that reads a decision and each other line that fits whole, in order, and ends with how
// many lines it left out.
func checkRunSummary(lines []checkRunLine) string {
	texts := make([]string, len(lines))
	for i, line := range lines {
		texts[i] = line.text
	}
	if whole := strings.Join(texts, checkRunSeparator); len(whole) <= mergewindow.MaxSummaryBytes {
		return whole
	}
	// The budget holds the Read lines and the longest note this summary can end with; each line
	// costs its separator.
	used := len(checkRunLeftOut(len(lines)))
	for _, line := range lines {
		if line.read {
			used += len(checkRunSeparator) + len(line.text)
		}
	}
	var kept []string
	left := 0
	for _, line := range lines {
		if !line.read {
			if used+len(checkRunSeparator)+len(line.text) > mergewindow.MaxSummaryBytes {
				left++
				continue
			}
			used += len(checkRunSeparator) + len(line.text)
		}
		kept = append(kept, line.text)
	}
	bounded, _ := text.HeadBytes(strings.Join(append(kept, checkRunLeftOut(left)), checkRunSeparator), mergewindow.MaxSummaryBytes)
	return bounded
}

func checkRunLeftOut(left int) string {
	return fmt.Sprintf("%d lines are left out: a summary holds %d bytes at most. The Read lines read each decision whole.", left, mergewindow.MaxSummaryBytes)
}
