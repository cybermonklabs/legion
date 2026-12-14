package census

import (
	"fmt"
	"io"
	"log/slog"
)

// The report's one line form: `census: versions `, then a kind and key=value fields, or the
// fields alone for a unit's line. A block id is quoted (%q); every other value is an identity, a
// count, a snapshot or an enumerated code. No line holds document text or the text of an error.

// lineWriter writes lines until the first write that fails, and keeps that failure.
type lineWriter struct {
	w   io.Writer
	err error
}

func (l *lineWriter) printf(format string, args ...any) {
	if l.err == nil {
		_, l.err = fmt.Fprintf(l.w, format, args...)
	}
}

// WriteReport writes page: for each document read, a `document` line naming its cut and a line for
// each of its units; for each document not read, an `unknown` line naming why; and last a `page`
// line with the page's counts, its cursor and whether the walk ends with it.
func WriteReport(w io.Writer, page ReportPage) error {
	l := &lineWriter{w: w}
	for _, o := range page.Observations {
		if o.Unknown != "" {
			l.printf("census: versions unknown artifact=%s reason=%s\n", o.ArtifactID, o.Unknown)
			continue
		}
		l.printf("census: versions document artifact=%s cut=%s\n", o.ArtifactID, o.Cut)
		for _, u := range o.Units {
			l.printf("census: versions group=%s artifact=%s %s\n", u.Group, o.ArtifactID, u.identity())
		}
	}
	next := page.Next
	if next == "" {
		next = "none"
	}
	l.printf("census: versions page documents=%d unknown=%d next=%s complete=%t\n",
		page.Deltas.Documents, page.Deltas.Unknown, next, page.Complete)
	return l.err
}

// identity is u's fields after its group and document: its version, or its block with a Keep
// class's basis and transfer outcome.
func (u Unit) identity() string {
	switch {
	case u.Group.isKeepClass():
		transfer := string(u.Transfer)
		if transfer == "" {
			transfer = "none"
		}
		return fmt.Sprintf("block=%q basis=%s transfer=%s", u.BlockID, u.Basis, transfer)
	case u.Group.isKeep():
		return fmt.Sprintf("block=%q", u.BlockID)
	case u.Group == LeadingMarkStamped:
		return fmt.Sprintf("version=%d renderer=%d", u.Version, u.Renderer)
	}
	return fmt.Sprintf("version=%d", u.Version)
}

// Outcome is how a walk that has passed every document ended: complete, or incomplete with the
// unknown documents it could not read.
func (t Totals) Outcome() string {
	if t.Unknown > 0 {
		return "incomplete_with_unknowns"
	}
	return "complete"
}

// WriteTotals writes the totals of a walk that has passed every document: a `total` line for each
// group, then the Markdown versions, the documents read and not read, and the walk's outcome.
func WriteTotals(w io.Writer, totals Totals) error {
	l := &lineWriter{w: w}
	for _, g := range Groups() {
		l.printf("census: versions total group=%s count=%d\n", g, totals.Groups[g])
	}
	l.printf("census: versions markdown_versions=%d documents=%d unknown=%d outcome=%s\n",
		totals.MarkdownVersions(), totals.Documents, totals.Unknown, totals.Outcome())
	return l.err
}

// Walk is one walk of the census over every document as the log runner numbers it: its cycle, and
// the UTC day (YYYY-MM-DD) it walks for.
type Walk struct {
	Cycle int64
	Day   string
}

func (w Walk) attrs(kind string) []any { return []any{"census", kind, "cycle", w.Cycle, "day", w.Day} }

// logIdentities is the most units one log line names. The line says how many more it leaves out,
// so a line stays bounded however many units a document holds.
const logIdentities = 100

// WriteLog logs page, read in walk, as bounded structured lines: a `page` line with the page's
// counts, cursor and whether the walk ends with it; for each document not read an `unknown` line;
// and for each group of each document read an `identities` line naming up to logIdentities of
// its units. Each line's census attribute is its kind.
func WriteLog(logger *slog.Logger, walk Walk, page ReportPage) {
	attrs := append(walk.attrs("page"), "documents", page.Deltas.Documents, "unknown", page.Deltas.Unknown,
		"next", page.Next, "complete", page.Complete)
	logger.Info("dispatch: version census page", append(attrs, groupAttrs(page.Deltas)...)...)
	for _, o := range page.Observations {
		if o.Unknown != "" {
			logger.Warn("dispatch: version census could not read a document",
				append(walk.attrs("unknown"), "artifact", o.ArtifactID, "reason", string(o.Unknown))...)
			continue
		}
		for _, g := range Groups() {
			var units []string
			count := 0
			for _, u := range o.Units {
				if u.Group != g {
					continue
				}
				count++
				if len(units) < logIdentities {
					units = append(units, u.identity())
				}
			}
			if count == 0 {
				continue
			}
			logger.Info("dispatch: version census units", append(walk.attrs("identities"), "artifact", o.ArtifactID,
				"cut", o.Cut, "group", g.String(), "count", count, "units", units, "omitted", count-len(units))...)
		}
	}
}

// WriteLogTotals logs the totals of walk once it has passed every document, as one `completed`
// line: the documents read and not read, the Markdown versions, the walk's outcome and each
// group's count.
func WriteLogTotals(logger *slog.Logger, walk Walk, totals Totals) {
	attrs := append(walk.attrs("completed"), "documents", totals.Documents, "unknown", totals.Unknown,
		"markdown_versions", totals.MarkdownVersions(), "outcome", totals.Outcome())
	logger.Info("dispatch: version census walk completed", append(attrs, groupAttrs(totals)...)...)
}

func groupAttrs(t Totals) []any {
	attrs := make([]any, 0, 2*int(groupCount))
	for _, g := range Groups() {
		attrs = append(attrs, g.String(), t.Groups[g])
	}
	return attrs
}
