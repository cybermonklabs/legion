package verify

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

// governed are the subject spaces whose every family the protected family table names, the
// notification stream's envoy subjects and every subject the intake receiver's two stores capture
// (intakeCaptures): a capture there passes only as its rows cover it. The table's rows outside
// them, the legion wake and input lanes, keep their closed lists instead.
var governed = governedSpaces()

func governedSpaces() []string {
	spaces := []string{bus.NotificationTopicPrefix + "envoy.>"}
	for _, captures := range intakeCaptures() {
		spaces = append(spaces, captures...)
	}
	return spaces
}

// governedPart is subject's part in a governed space, and false where it meets none. The spaces
// are disjoint, so a capture meets one at most.
func governedPart(subject string) (string, bool) {
	for _, space := range governed {
		if part, ok := natsgrant.SubjectsMeet(subject, space); ok {
			return part, true
		}
	}
	return "", false
}

// Covered is the family table's row that covers subject's whole language, the narrowest such row,
// and false when no row does. A row covers no subject one of its exceptions holds, and covers a
// subject that meets an exception only where another row covers that meeting.
func Covered(subject string) (reviewed.Family, bool) {
	return covered(reviewed.Families(), subject)
}

// UncoveredCaptures are the captures of captures, in their order, whose part in the governed space
// the family table does not cover: a literal capture no row covers, and a wildcard capture no row
// covers whole that holds no row, or holds a row whose family at the capture's first wildcard token
// no row covers whole (so notifications.envoy.deadletter.> passes neither through its two forms
// nor through any wider row, while notifications.envoy.kept.> passes through its one row per
// lane). What a wildcard capture holds besides its rows is judged by the writers that can reach
// it (RuleCaptureResidual).
func UncoveredCaptures(captures []string) []string {
	return uncovered(reviewed.Families(), captures)
}

func covered(rows []reviewed.Family, subject string) (reviewed.Family, bool) {
	best := -1
	for k, row := range rows {
		if !subjectUnder(subject, row.Pattern) || !exceptionsCovered(rows, row, subject) {
			continue
		}
		if best < 0 || subjectUnder(row.Pattern, rows[best].Pattern) {
			best = k
		}
	}
	if best < 0 {
		return reviewed.Family{}, false
	}
	return rows[best], true
}

// exceptionsCovered reports whether every subject of subject that one of row's exceptions holds
// lies under another row, and subject is not wholly an exception's.
func exceptionsCovered(rows []reviewed.Family, row reviewed.Family, subject string) bool {
	for _, except := range row.Except {
		meet, ok := natsgrant.SubjectsMeet(subject, except)
		if !ok {
			continue
		}
		if subjectUnder(subject, except) {
			return false
		}
		if _, ok := covered(rows, meet); !ok {
			return false
		}
	}
	return true
}

func uncovered(rows []reviewed.Family, captures []string) []string {
	var out []string
	for _, c := range captures {
		part, ok := governedPart(c)
		if ok && !coversCapture(rows, part) {
			out = append(out, c)
		}
	}
	return out
}

func coversCapture(rows []reviewed.Family, capture string) bool {
	if _, ok := covered(rows, capture); ok {
		return true
	}
	tokens := strings.Split(capture, ".")
	last := len(tokens) - 1
	if tokens[last] != ">" {
		return false
	}
	holds := false
	for _, row := range rows {
		if !subjectUnder(row.Pattern, capture) {
			continue
		}
		holds = true
		family := row.Pattern
		if rowTokens := strings.Split(row.Pattern, "."); len(rowTokens) > last+1 {
			family = strings.Join(append(slices.Clone(rowTokens[:last+1]), ">"), ".")
		}
		if _, ok := covered(rows, family); !ok {
			return false
		}
	}
	return holds
}
