package main

import (
	"cmp"
	"context"
	"log"
	"slices"
	"strings"
)

// copyBuilds names the commits that the loadgen of each part of a copy was built from, several where
// another build went on with a part. The digest of the scrub leaves out what the multiply replaces, so
// that a fault of the multiply costs no second scrub, and these names say where to compare it.
type copyBuilds struct {
	Scrub    []string `json:"scrub"`
	Multiply []string `json:"multiply,omitempty"`
}

const copyBuildUnknown = "unknown"

// recordBuild adds commit to part, one of rec's builds, before that part's first write by this run.
func (p copyProgress) recordBuild(ctx context.Context, rec *copyRecord, part *[]string, commit string) error {
	commit = cmp.Or(commit, copyBuildUnknown)
	if slices.Contains(*part, commit) {
		return nil
	}
	*part = append(*part, commit)
	return p.mark(ctx, p.pool, copyStepCensus, "", 0, rec)
}

func logCopyBuilds(logger *log.Logger, rec *copyRecord) {
	builds := slices.Concat(rec.Builds.Scrub, rec.Builds.Multiply)
	if !slices.ContainsFunc(builds, func(build string) bool { return build != builds[0] }) {
		return
	}
	logger.Printf("copy %s is made by more than one build of loadgen: its scrub by %s, its multiply by %s; compare copy_multiply.go of these commits, which holds what the multiply replaces",
		rec.CopyID, strings.Join(rec.Builds.Scrub, ", "), cmp.Or(strings.Join(rec.Builds.Multiply, ", "), "none yet"))
}
