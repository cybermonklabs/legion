package store

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// listFirst is the route of a refusal that the list of indexes no longer owed lifts.
const listFirst = "list the index in no_longer_owed_indexes.txt (store.NoLongerOwedIndexes) first, in a release of its own"

// markedBuildRefusals is the written-target rule that keeps later migrations off a marked build's
// index, read with no database. For each migration of set after a build but a baseline and the four
// landed drops (laterMigrationExceptions), where the build's index is owed before the migration
// runs (owedBefore), it refuses each drop, rename, alter index (or its alter table spelling),
// reindex, cluster … using or using index whose written target is the index (writtenIndexTargets),
// since no database where the build is owed holds it; and, since no check can read what it names,
// a text the statement reader cannot read, SQL it cannot read (pgmigrate.DynamicSQL), an execute
// template's placeholder for a whole constraint or where a relation or an index is named, and a
// call it cannot follow. It reads each statement the reader places in the migration, its do
// bodies, the bodies of the functions it defines and execute templates included, and the body of
// each function it calls that an earlier migration defines (pgmigrate.DefinedBelow, followed by
// pgmigrate.FollowCalls). Each refusal names the migration and its line, and the index.
func markedBuildRefusals(set []pgmigrate.Migration, retired, noLongerOwed []string) []string {
	ordered := inVersionOrder(set)
	builds := markedBuildsOf(ordered)
	calls := newCallLookup(ordered)
	var refusals []string
	for _, m := range ordered {
		if m.Baseline != nil || laterMigrationExceptions[m.Version] {
			continue
		}
		owed := owedAt(builds, m.Version, retired, noLongerOwed)
		if len(owed) == 0 {
			continue
		}
		refuse := func(line int, text func(b *markedBuild) string) {
			for _, b := range owed {
				if text := text(b); text != "" {
					refusals = append(refusals, fmt.Sprintf("%s line %d: %s", m.Name, line, text))
				}
			}
		}
		cannotTell := func(line int, why string) {
			refuse(line, func(b *markedBuild) string {
				return fmt.Sprintf("%s, so no check can tell whether it changes the index %s", why, b.described())
			})
		}
		judge := func(line int, st pgmigrate.Statement) {
			if why := unreadTarget(st); why != "" {
				cannotTell(line, why)
			}
			for _, target := range writtenIndexTargets(st) {
				refuse(line, func(b *markedBuild) string { return writtenTargetRefusal(target, b) })
			}
		}
		unread := pieceErrors(m.SQL)
		for i, piece := range readLater(m.SQL).pieces {
			if unread[i] != nil {
				cannotTell(piece.line, fmt.Sprintf("the statement reader cannot read it (%v)", unread[i]))
			}
			for _, st := range piece.statements {
				judge(st.line, st.statement)
			}
			followed, err := calls.follow(piece.calls, m.Version)
			if err != nil {
				cannotTell(piece.line, fmt.Sprintf("a call it makes cannot be followed (%v)", err))
			}
			for _, st := range followed {
				judge(piece.line, st)
			}
		}
	}
	return withoutRepeats(refusals)
}

// pieceErrorReadings keeps each text's pieceErrors, read once per process.
var pieceErrorReadings memo[[]error]

// pieceErrors is why the statement reader cannot read each top-level statement of sql
// (pgmigrate.ReadPieces), nil for one it reads, in readLater's order: one error for the whole text
// where the lexer refuses it.
func pieceErrors(sql string) []error {
	return pieceErrorReadings.get(sql, func(sql string) []error {
		read, err := pgmigrate.ReadPieces(sql)
		if err != nil {
			return []error{err}
		}
		errs := make([]error, len(read.Pieces))
		for i, piece := range read.Pieces {
			errs[i] = piece.Err
		}
		return errs
	})
}

// writtenTargetRefusal is the refusal of target where it names b's index, or "".
func writtenTargetRefusal(target indexTarget, b *markedBuild) string {
	if !b.named(target.name) {
		return ""
	}
	return fmt.Sprintf("%s the index %s, which is owed, so no database where its build is owed holds it, and a later migration changes it only by its retirement (store.RetiredIndexes) or once it is no longer owed; %s",
		target.what, b.described(), listFirst)
}

// unreadTarget is why no check can read what st names, or "": SQL the statement reader cannot read,
// an execute template's placeholder for a whole constraint, which may reference or build any key,
// or a placeholder where a relation or an index is named.
func unreadTarget(st pgmigrate.Statement) string {
	switch st.(type) {
	case pgmigrate.DynamicSQL:
		return "it runs SQL that the statement reader cannot read (pgmigrate.DynamicSQL)"
	case pgmigrate.PlaceholderConstraint:
		return "an execute template's placeholder stands for a whole constraint (pgmigrate.PlaceholderConstraint)"
	}
	if slices.ContainsFunc(pgmigrate.Touches(st), func(t pgmigrate.Touch) bool { return t.Any }) {
		return "a placeholder of an execute template names a relation or an index it changes"
	}
	return ""
}
