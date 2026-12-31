package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/agentedits"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (m *agentEditMeasurement) report(w io.Writer) int {
	var out strings.Builder
	code := m.writeReport(&out)
	if _, err := io.WriteString(w, out.String()); err != nil {
		return 2
	}
	return code
}

func (m *agentEditMeasurement) writeReport(out *strings.Builder) int {
	fmt.Fprintf(out, "%s: window from=%s to=%s hours=%d\n", agentEditShareLabel,
		m.window.from.Format(time.RFC3339), m.window.to.Format(time.RFC3339), m.window.hours)
	fmt.Fprintf(out, "%s: lines read=%d requests=%d other=%d\n", agentEditShareLabel, m.linesRead, m.requestLines, m.otherLines)
	fmt.Fprintf(out, "%s: request lines edits=%d other=%d\n", agentEditShareLabel, m.editLines, m.otherRequestLines)
	fmt.Fprintf(out, "%s: edit lines in_window=%d outside_window=%d other_routes=%d\n", agentEditShareLabel,
		m.inWindow, m.outsideWindow, m.otherRoutes)
	for _, route := range agentEditRoutes {
		if lines := m.routeLines[route]; lines > 0 {
			fmt.Fprintf(out, "%s: route %s lines=%d\n", agentEditShareLabel, route, lines)
		}
	}
	unknownOutcome, byStatus := 0, ""
	for _, status := range slices.Sorted(maps.Keys(m.statusLines)) {
		fmt.Fprintf(out, "%s: status %d lines=%d\n", agentEditShareLabel, status, m.statusLines[status])
		if agentEditUnknownOutcome(status) {
			unknownOutcome += m.statusLines[status]
			byStatus += fmt.Sprintf(" status_%d=%d", status, m.statusLines[status])
		}
	}
	fmt.Fprintf(out, "%s: unknown outcome lines=%d%s\n", agentEditShareLabel, unknownOutcome, byStatus)

	var flagged, notFlagged, uncertain int
	var reasons [agentEditReasons]int
	causes := map[string]int{}
	var causeOrder []string
	documents, flaggedDocuments, uncertainDocuments := map[string]bool{}, map[string]bool{}, map[string]bool{}
	references := 0
	for at := range m.requests {
		request := &m.requests[at]
		switch {
		case request.uncertain():
			uncertain++
			reasons[request.reason()]++
		case request.flagged:
			flagged++
		default:
			notFlagged++
		}
		if request.flagged {
			for _, cause := range request.causes {
				if causes[cause] == 0 {
					causeOrder = append(causeOrder, cause)
				}
				causes[cause]++
			}
		}
		if request.document == "" {
			references++
			continue
		}
		documents[request.document] = true
		switch {
		case request.flagged:
			flaggedDocuments[request.document] = true
			uncertainDocuments[request.document] = true
		case request.uncertain():
			uncertainDocuments[request.document] = true
		}
	}
	agentEdits := flagged + notFlagged + uncertain
	low, high := agentEditShareOf(flagged, agentEdits), agentEditShareOf(flagged+uncertain, agentEdits)

	fmt.Fprintf(out, "%s: agent edits=%d flagged=%d not_flagged=%d uncertain=%d\n", agentEditShareLabel,
		agentEdits, flagged, notFlagged, uncertain)
	fmt.Fprintf(out, "%s: uncertain %s\n", agentEditShareLabel, agentEditCounts(agentEditReasonNames[:], reasons[:]))
	fmt.Fprintf(out, "%s: share low=%.2f high=%.2f\n", agentEditShareLabel, low, high)
	for _, cause := range causeOrder {
		fmt.Fprintf(out, "%s: cause %q flagged=%d\n", agentEditShareLabel, cause, causes[cause])
	}
	fmt.Fprintf(out, "%s: documents edited low=%d high=%d\n", agentEditShareLabel, len(documents), len(documents)+references)
	fmt.Fprintf(out, "%s: flagged documents low=%d high=%d\n", agentEditShareLabel,
		len(flaggedDocuments), len(uncertainDocuments)+references)
	currentEdits := m.currentTreeEdits[agentEditFlagged]
	currentShare := agentEditShareOf(currentEdits, agentEdits)
	fmt.Fprintf(out, "%s: current trees documents=%d flagged=%d not_flagged=%d no_state=%d refused=%d flagged_edits=%d share=%.2f\n",
		agentEditShareLabel, agentEditClassTotal(m.currentTrees), m.currentTrees[agentEditFlagged],
		m.currentTrees[agentEditNotFlagged], m.currentTrees[agentEditNoStateRead],
		m.currentTrees[agentEditStateRefused], currentEdits, currentShare)
	fmt.Fprintf(out, "%s: longest edit line elapsed_ms=%d\n", agentEditShareLabel, m.longestEdit.Milliseconds())
	narrowed := m.narrowedTotals(agentEdits)

	verdict, code := "pass", 0
	switch {
	case agentEdits == 0 || m.pastTheBound:
		verdict, code = "inconclusive", 3
	case max(narrowed.high, narrowed.currentHigh, m.misreadShare(agentEdits)) > agentEditShareBound:
		verdict, code = "fail", 1
	}
	fmt.Fprintf(out, "%s: verdict %s\n", agentEditShareLabel, verdict)
	for _, residue := range agentEditResidue {
		fmt.Fprintf(out, "%s: residue %s\n", agentEditShareLabel, residue)
	}
	fmt.Fprintf(out, "%s: residue settlement duration: %s\n", agentEditShareLabel, agentEditSettlementDuration)
	m.reportNarrowed(out, agentEdits, &narrowed)
	m.reportMisread(out, agentEdits)
	m.diagnostic.report(out)
	return code
}

const agentEditFoldedBound = 0.01

type agentEditNarrowedTotals struct {
	flagged, notFlagged, uncertain       int
	reasons                              [agentEditReasons]int
	low, high                            float64
	currentShare, currentHigh            float64
	currentUnknown                       int
	unknownRoutes                        map[string]int
	flaggedDocuments, uncertainDocuments int
	foldedRequests, undecidedRequests    int
	foldReasons                          [agentEditFoldReasons]int
	foldedDocuments, bracketDocuments    int
}

func (m *agentEditMeasurement) narrowedTotals(agentEdits int) agentEditNarrowedTotals {
	var flagged, notFlagged, uncertain int
	var reasons [agentEditReasons]int
	var foldedRequests, undecidedRequests int
	var foldReasons [agentEditFoldReasons]int
	var references, currentUnknown int
	unknownRoutes := map[string]int{}
	foldedDocuments, bracketDocuments := map[string]bool{}, map[string]bool{}
	flaggedDocuments, uncertainDocuments := map[string]bool{}, map[string]bool{}
	for at := range m.requests {
		request := &m.requests[at]
		switch {
		case request.narrowedUncertain():
			uncertain++
			reasons[request.narrowedReason()]++
		case request.narrowed.flagged:
			flagged++
		default:
			notFlagged++
		}
		if request.narrowed.folded {
			foldedRequests++
		}
		if request.narrowed.folded || request.narrowed.undecided {
			undecidedRequests++
			if !request.narrowed.folded {
				foldReasons[request.narrowed.reason]++
			}
		}
		if request.narrowed.currentUnknown {
			currentUnknown++
			unknownRoutes[request.route]++
		}
		if request.document == "" {
			references++
			continue
		}
		switch {
		case request.narrowed.flagged:
			flaggedDocuments[request.document] = true
			uncertainDocuments[request.document] = true
		case request.narrowedUncertain():
			uncertainDocuments[request.document] = true
		}
		if request.narrowed.folded {
			foldedDocuments[request.document] = true
		}
		if request.narrowed.folded || request.narrowed.undecided {
			bracketDocuments[request.document] = true
		}
	}
	low, high := agentEditShareOf(flagged, agentEdits), agentEditShareOf(flagged+uncertain, agentEdits)
	currentFlagged := m.narrowed.currentEdits[agentEditFlagged]
	return agentEditNarrowedTotals{
		flagged: flagged, notFlagged: notFlagged, uncertain: uncertain, reasons: reasons, low: low, high: high,
		currentShare: agentEditShareOf(currentFlagged, agentEdits), currentHigh: agentEditShareOf(currentFlagged+currentUnknown, agentEdits),
		currentUnknown: currentUnknown, unknownRoutes: unknownRoutes,
		flaggedDocuments: len(flaggedDocuments), uncertainDocuments: len(uncertainDocuments) + references,
		foldedRequests: foldedRequests, undecidedRequests: undecidedRequests, foldReasons: foldReasons,
		foldedDocuments: len(foldedDocuments), bracketDocuments: len(bracketDocuments) + references,
	}
}

func (m *agentEditMeasurement) reportNarrowed(out *strings.Builder, agentEdits int, totals *agentEditNarrowedTotals) {
	fmt.Fprintf(out, "%s: narrowed agent edits=%d flagged=%d not_flagged=%d uncertain=%d\n", agentEditShareLabel,
		totals.flagged+totals.notFlagged+totals.uncertain, totals.flagged, totals.notFlagged, totals.uncertain)
	fmt.Fprintf(out, "%s: narrowed uncertain %s\n", agentEditShareLabel, agentEditCounts(agentEditReasonNames[:], totals.reasons[:]))
	fmt.Fprintf(out, "%s: narrowed share low=%.2f high=%.2f\n", agentEditShareLabel, totals.low, totals.high)
	fmt.Fprintf(out, "%s: narrowed flagged documents low=%d high=%d\n", agentEditShareLabel,
		totals.flaggedDocuments, totals.uncertainDocuments)
	fmt.Fprintf(out, "%s: narrowed states exact=%d exact_flagged=%d markdown=%d markdown_flagged=%d unread=%d\n",
		agentEditShareLabel, m.narrowed.exactStates, m.narrowed.exactFlagged,
		m.narrowed.markdownStates, m.narrowed.markdownFlagged, m.narrowed.unreadStates)
	fmt.Fprintf(out, "%s: narrowed states other_renderer flagged=%d\n", agentEditShareLabel, m.narrowed.otherRendererFlagged)
	fmt.Fprintf(out, "%s: narrowed states markdown unmarked_change=%d\n", agentEditShareLabel, m.narrowed.markdownUnmarked)
	starts := make([]string, 0, len(agentEditHTMLStartKinds))
	outliving := 0
	for _, kind := range agentEditHTMLStartKinds {
		starts = append(starts, fmt.Sprintf("kind_%d=%d", kind, m.narrowed.htmlBlockStarts[kind]))
		outliving += m.narrowed.htmlBlockStarts[kind]
	}
	fmt.Fprintf(out, "%s: narrowed states flagged inline_html block_start %s sum=%d kind_%d=%d\n",
		agentEditShareLabel, strings.Join(starts, " "), outliving,
		agentEditHTMLDeclarationKind, m.narrowed.htmlBlockStarts[agentEditHTMLDeclarationKind])
	fmt.Fprintf(out, "%s: narrowed exact_class flagged_markdown_flagged=%d flagged_markdown_not_flagged=%d not_flagged_markdown_flagged=%d not_flagged_markdown_not_flagged=%d\n",
		agentEditShareLabel, m.narrowed.exact[0][0], m.narrowed.exact[0][1], m.narrowed.exact[1][0], m.narrowed.exact[1][1])
	fmt.Fprintf(out, "%s: narrowed exact_class no_markdown=%d refused=%d dangerous=%d\n", agentEditShareLabel,
		m.narrowed.exactNoMarkdown, m.narrowed.exactRefused, m.narrowed.exact[agentEditTableAt(true)][agentEditTableAt(false)])
	fmt.Fprintf(out, "%s: narrowed current trees documents=%d flagged=%d not_flagged=%d no_state=%d refused=%d flagged_edits=%d unknown_edits=%d share low=%.2f high=%.2f\n",
		agentEditShareLabel, m.narrowed.documents(), m.narrowed.current[agentEditFlagged],
		m.narrowed.current[agentEditNotFlagged], m.narrowed.current[agentEditNoStateRead],
		m.narrowed.current[agentEditStateRefused], m.narrowed.currentEdits[agentEditFlagged],
		totals.currentUnknown, totals.currentShare, totals.currentHigh)
	for _, route := range slices.Sorted(maps.Keys(totals.unknownRoutes)) {
		fmt.Fprintf(out, "%s: narrowed current trees unknown route %s edits=%d\n", agentEditShareLabel, route, totals.unknownRoutes[route])
	}

	foldedLow, foldedHigh := agentEditShareOf(totals.foldedRequests, agentEdits), agentEditShareOf(totals.undecidedRequests, agentEdits)
	fmt.Fprintf(out, "%s: folded labels requests low=%d high=%d share low=%.2f high=%.2f\n", agentEditShareLabel,
		totals.foldedRequests, totals.undecidedRequests, foldedLow, foldedHigh)
	fmt.Fprintf(out, "%s: folded labels documents low=%d high=%d\n", agentEditShareLabel,
		totals.foldedDocuments, totals.bracketDocuments)
	fmt.Fprintf(out, "%s: folded labels undecided %s\n", agentEditShareLabel, agentEditCounts(agentEditFoldReasonNames[:], totals.foldReasons[:]))
	fmt.Fprintf(out, "%s: folded labels current trees documents=%d folded=%d unfolded=%d no_state=%d refused=%d folded_edits=%d share=%.2f\n",
		agentEditShareLabel, m.narrowed.documents(), m.narrowed.currentFolded, m.narrowed.currentUnfolded,
		m.narrowed.current[agentEditNoStateRead], m.narrowed.current[agentEditStateRefused],
		m.narrowed.currentFoldedEdits, agentEditShareOf(m.narrowed.currentFoldedEdits, agentEdits))
	if foldedHigh > agentEditFoldedBound {
		fmt.Fprintf(out, "%s: folded labels above the bound high=%.2f\n",
			agentEditShareLabel, foldedHigh)
	}
}

type agentEditDiagnostic struct {
	requests               int
	before, after, current [agentEditClasses]int
	noLaterVersion         int
	agentEditTable
	flaggedStates, flaggedFromMarkdown int
	writerStates, writerAlone          [len(agentEditWriters)]int
	completeInlineHTML                 int
}

func agentEditTableAt(flagged bool) int {
	if flagged {
		return 0
	}
	return 1
}

type agentEditTable struct {
	exact                         [2][2]int
	exactNoMarkdown, exactRefused int
}

func (t *agentEditTable) count(flagged bool, markdown agentEditClass) {
	switch markdown {
	case agentEditNoStateRead:
		t.exactNoMarkdown++
	case agentEditStateRefused:
		t.exactRefused++
	default:
		t.exact[agentEditTableAt(flagged)][agentEditTableAt(markdown == agentEditFlagged)]++
	}
}

func (t agentEditTable) marksMarkdownUnsure() bool {
	return t.exact[agentEditTableAt(true)][agentEditTableAt(false)] > 0
}

func (d *agentEditDiagnostic) takeFlagged(state agentEditState, tree *pmdoc.Node) {
	if !state.flagged {
		return
	}
	d.flaggedStates++
	if state.fromMarkdown {
		d.flaggedFromMarkdown++
	}
	for _, writer := range state.writers {
		at := slices.Index(agentEditWriters[:], writer)
		if at < 0 {
			continue
		}
		d.writerStates[at]++
		if len(state.writers) == 1 {
			d.writerAlone[at]++
		}
	}
	if slices.Contains(state.writers, agentEditInlineHTMLWriter) && agentEditCompleteHTML(tree) {
		d.completeInlineHTML++
	}
}

func agentEditCompleteHTML(tree *pmdoc.Node) bool {
	complete := true
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "html" {
			attrs, _ := node.Attrs.Core.(pmdoc.HTMLAttrs)
			value := attrs.Value.Value()
			complete = complete && agentEditCompleteHTMLValue(value)
		}
		return complete
	})
	return complete
}

func agentEditCompleteHTMLValue(value string) bool {
	if comment, opens := strings.CutPrefix(value, "<!--"); opens {
		body, closed := strings.CutSuffix(comment, "-->")
		return closed && !strings.Contains(body, "-->")
	}
	if len(value) < 3 || value[0] != '<' || value[len(value)-1] != '>' {
		return false
	}
	name := strings.TrimPrefix(value[1:len(value)-1], "/")
	if name == "" || !agentEditTagLetter(name[0]) {
		return false
	}
	return !strings.ContainsAny(name, "<>")
}

func agentEditTagLetter(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
}

func (d agentEditDiagnostic) report(out *strings.Builder) {
	for _, group := range []struct {
		name, missing string
		counts        [agentEditClasses]int
	}{
		{"before", "no_markdown", d.before},
		{"after", "no_markdown", d.after},
		{"current", "no_state", d.current},
	} {
		fmt.Fprintf(out, "%s: diagnostic unknown_state %s flagged=%d not_flagged=%d %s=%d refused=%d share_flagged=%.2f share_not_flagged=%.2f\n",
			agentEditShareLabel, group.name, group.counts[agentEditFlagged], group.counts[agentEditNotFlagged],
			group.missing, group.counts[agentEditNoStateRead], group.counts[agentEditStateRefused],
			agentEditShareOf(group.counts[agentEditFlagged], d.requests),
			agentEditShareOf(group.counts[agentEditNotFlagged], d.requests))
	}
	fmt.Fprintf(out, "%s: diagnostic unknown_state no_later_version requests=%d\n", agentEditShareLabel, d.noLaterVersion)
	fmt.Fprintf(out, "%s: diagnostic exact_class flagged_markdown_flagged=%d flagged_markdown_not_flagged=%d not_flagged_markdown_flagged=%d not_flagged_markdown_not_flagged=%d\n",
		agentEditShareLabel, d.exact[0][0], d.exact[0][1], d.exact[1][0], d.exact[1][1])
	fmt.Fprintf(out, "%s: diagnostic exact_class no_markdown=%d refused=%d\n",
		agentEditShareLabel, d.exactNoMarkdown, d.exactRefused)
	fmt.Fprintf(out, "%s: diagnostic flagged states=%d folded=%d markdown=%d\n", agentEditShareLabel,
		d.flaggedStates, d.flaggedStates-d.flaggedFromMarkdown, d.flaggedFromMarkdown)
	for at, writer := range agentEditWriters {
		fmt.Fprintf(out, "%s: diagnostic flagged writer %q present=%d alone=%d\n", agentEditShareLabel,
			writer, d.writerStates[at], d.writerAlone[at])
	}
	fmt.Fprintf(out, "%s: diagnostic flagged inline_html complete_values=%d\n",
		agentEditShareLabel, d.completeInlineHTML)
}

type agentEditNarrowedRun struct {
	exactStates, exactFlagged       int
	markdownStates, markdownFlagged int
	markdownUnmarked                int
	unreadStates                    int
	otherRendererFlagged            int
	htmlBlockStarts                 [agentEditHTMLStartKindCount]int
	agentEditTable
	current, currentEdits                              [agentEditClasses]int
	currentFolded, currentUnfolded, currentFoldedEdits int
}

func (n *agentEditNarrowedRun) take(state agentEditNarrowedState) {
	switch {
	case !state.known:
		n.unreadStates++
	case state.fromMarkdown:
		n.markdownStates++
		switch {
		case state.flagged:
			n.markdownFlagged++
			if state.otherRenderer {
				n.otherRendererFlagged++
			}
		case state.unmarkedChange:
			n.markdownUnmarked++
		}
	default:
		n.exactStates++
		if state.flagged {
			n.exactFlagged++
		}
	}
	if state.htmlBlockStart > 0 {
		n.htmlBlockStarts[state.htmlBlockStart]++
	}
}

func (n *agentEditNarrowedRun) takeCurrent(state docs.StoredTree, edits int) agentEditClass {
	var class agentEditClass
	switch {
	case state.Refused != "":
		class = agentEditStateRefused
	case state.Tree == nil:
		class = agentEditNoStateRead
	default:
		blocks, folded, err := pmdoc.NarrowedVerbatimBlocks(state.Tree)
		switch {
		case err != nil:
			class = agentEditStateRefused
		case len(agentEditVerbatimBlocks(state.Tree, blocks)) > 0:
			class = agentEditFlagged
		default:
			class = agentEditNotFlagged
		}
		switch {
		case err != nil:
		case folded:
			n.currentFolded, n.currentFoldedEdits = n.currentFolded+1, n.currentFoldedEdits+edits
		default:
			n.currentUnfolded++
		}
	}
	n.current[class]++
	n.currentEdits[class] += edits
	return class
}

func (n agentEditNarrowedRun) documents() int {
	return agentEditClassTotal(n.current)
}

func agentEditClassTotal(counts [agentEditClasses]int) int {
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

func agentEditShareOf(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole)
}

func agentEditCounts(names []string, counts []int) string {
	counted := make([]string, len(names))
	for at, name := range names {
		counted[at] = fmt.Sprintf("%s=%d", name, counts[at])
	}
	return strings.Join(counted, " ")
}

func agentEditTally(in io.Reader, out io.Writer) int {
	edits, verbatim := 0, 0
	paths, causes := map[string]int{}, map[string]int{}
	var pathOrder, causeOrder []string
	var held []string
	if err := agentedits.Read(in, func(line agentedits.Line) {
		if line.Message != agentedits.AgentEditMessage {
			return
		}
		edits++
		if paths[line.Path] == 0 && !slices.Contains(agentEditPathKinds, line.Path) {
			pathOrder = append(pathOrder, line.Path)
		}
		paths[line.Path]++
		held = held[:0]
		for cause := range strings.SplitSeq(line.WholeCauses, ",") {
			if cause = strings.TrimSpace(cause); cause == "" || slices.Contains(held, cause) {
				continue
			}
			held = append(held, cause)
			if causes[cause] == 0 {
				causeOrder = append(causeOrder, cause)
			}
			causes[cause]++
		}
		if slices.Contains(held, agentEditVerbatimCause) {
			verbatim++
		}
	}); err != nil {
		return agentEditRefuse(out, err.Error())
	}
	var lines strings.Builder
	fmt.Fprintf(&lines, "%s: agent edits=%d\n", agentEditShareLabel, edits)
	counted := make([]string, 0, len(agentEditPathKinds)+len(pathOrder))
	for _, path := range append(slices.Clone(agentEditPathKinds), pathOrder...) {
		counted = append(counted, fmt.Sprintf("%s=%d", path, paths[path]))
	}
	fmt.Fprintf(&lines, "%s: path %s\n", agentEditShareLabel, strings.Join(counted, " "))
	for _, cause := range causeOrder {
		fmt.Fprintf(&lines, "%s: cause %q edits=%d\n", agentEditShareLabel, cause, causes[cause])
	}
	fmt.Fprintf(&lines, "%s: share cause %q=%.2f\n", agentEditShareLabel, agentEditVerbatimCause,
		agentEditShareOf(verbatim, edits))
	if _, err := io.WriteString(out, lines.String()); err != nil {
		return 2
	}
	return 0
}
