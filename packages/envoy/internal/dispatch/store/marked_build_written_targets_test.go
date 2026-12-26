package store

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const listFirst = "list the index in no_longer_owed_indexes.txt (store.NoLongerOwedIndexes) first, in a release of its own"

func markedBuildRefusals(set []pgmigrate.Migration, retired, noLongerOwed []string) []string {
	return readLaterMigrations(set).refusals(retired, noLongerOwed)
}

type laterMigrations struct {
	set     *markedBuildSet
	refused []buildRefusal
}

func readLaterMigrations(set []pgmigrate.Migration) *laterMigrations {
	ordered := inVersionOrder(set)
	r := &laterMigrations{set: readMarkedBuildSet(ordered)}
	r.judge(ordered)
	return r
}

// A migration's verdict rests only on the migrations before it, since a later drop leaves a build
// owed (owedBefore) and a call resolves only to definitions below its version (callLookup.define),
// so with judges only the added migrations, and r, which it does not change, serves parallel rows.
func (r *laterMigrations) with(added []pgmigrate.Migration) *laterMigrations {
	added = inVersionOrder(added)
	w := &laterMigrations{set: r.set.with(added), refused: slices.Clip(r.refused)}
	w.judge(added)
	return w
}

func (s *markedBuildSet) with(added []pgmigrate.Migration) *markedBuildSet {
	builds := make([]*markedBuild, len(s.builds))
	for i, b := range s.builds {
		copied := *b
		builds[i] = &copied
	}
	return &markedBuildSet{builds: appendBuildsOf(builds, added), calls: s.calls.with(added)}
}

func (r *releaseOrder) with(added []pgmigrate.Migration) *releaseOrder {
	added = inVersionOrder(added)
	w := &releaseOrder{set: r.set.with(added), refused: slices.Clip(r.refused)}
	w.dropped = make([]bool, len(w.set.builds))
	copy(w.dropped, r.dropped)
	w.judge(added)
	return w
}

func (c *callLookup) with(added []pgmigrate.Migration) *callLookup {
	w := &callLookup{definers: make(map[string]definitions, len(c.definers))}
	for name, d := range c.definers {
		w.definers[name] = definitions{migrations: slices.Clip(d.migrations), pieces: slices.Clip(d.pieces)}
	}
	w.read(added)
	return w
}

func (r *laterMigrations) refusals(retired, noLongerOwed []string) []string {
	return withoutRepeats(r.set.unlisted(r.refused, retired, noLongerOwed))
}

func (r *laterMigrations) judge(ordered []pgmigrate.Migration) {
	for _, m := range ordered {
		if m.Baseline != nil || laterMigrationExceptions[m.Version] {
			continue
		}
		owed := r.set.owedAt(m.Version)
		if len(owed) == 0 {
			continue
		}
		refuse := func(line int, text func(b *markedBuild) string) {
			for _, i := range owed {
				if text := text(r.set.builds[i]); text != "" {
					r.refused = append(r.refused, buildRefusal{i, fmt.Sprintf("%s line %d: %s", m.Name, line, text)})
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
			followed, err := r.set.calls.follow(piece.calls, m.Version)
			if err != nil {
				cannotTell(piece.line, fmt.Sprintf("a call it makes cannot be followed (%v)", err))
			}
			for _, st := range followed {
				judge(piece.line, st)
			}
		}
	}
}

var pieceErrorReadings memo[[]error]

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

func writtenTargetRefusal(target indexTarget, b *markedBuild) string {
	if !b.named(target.name) {
		return ""
	}
	return fmt.Sprintf("%s the index %s, which is owed, so no database where its build is owed holds it, and a later migration changes it only by its retirement (store.RetiredIndexes) or once it is no longer owed; %s",
		target.what, b.described(), listFirst)
}

func unreadTarget(st pgmigrate.Statement) string {
	switch st.(type) {
	case pgmigrate.DynamicSQL:
		return "it runs SQL that the statement reader cannot read (pgmigrate.DynamicSQL)"
	case pgmigrate.PlaceholderConstraint:
		return "an execute template's placeholder stands for a whole constraint (pgmigrate.PlaceholderConstraint)"
	}
	if slices.ContainsFunc(pgmigrate.Touches(st), func(t pgmigrate.Touch) bool { return t.Relation.Placeholder != "" }) {
		return "a placeholder of an execute template names a relation or an index it changes"
	}
	return ""
}
