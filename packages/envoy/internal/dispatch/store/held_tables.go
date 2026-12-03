package store

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// heldExemptFile lists, one per line, the 424 migration files main held at commit 20f7ea15e3,
// which heldTables exempts from the list by name. Every one of them has applied in production,
// where the list matters, so a database that is behind, a test's database at version 52 among
// them, still catches up through them, as each did on its way to production. Every migration
// added later is held to the list whatever its version, so a branch that waits in review and
// merges with an older timestamp is not exempted.
//
//go:embed held_exempt.txt
var heldExemptFile string

// heldExemptNames reads the migration file names from heldExemptFile, one per non-empty line.
func heldExemptNames(text string) []string {
	var names []string
	for line := range strings.Lines(text) {
		if name := strings.TrimSpace(line); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// heldTables are the tables that the release a deploy replaces reads without a gap, so that the
// pre-deploy census refuses every pending migration not named in heldExemptFile that takes ACCESS
// EXCLUSIVE on one of them (pgmigrate.CensusOptions.Held). That release's searches and backlink
// closures each hold a table for 10 to 30 s, with no gap between the reads long enough for a
// migration's lock, and it keeps serving while the new release migrates at boot, so such a
// migration either times out at every attempt of the runner's retry budget
// (pgmigrate.LockTimeoutRetryBudget helps only where the reads leave a gap) or holds off every
// read of the table until it ends.
//
// Each entry carries what put it here, measured by one or both of the two reads that
// cmd/dispatch/README.md ("Relations read without a gap") gives to run again: a sample of pg_locks
// (sampled), and the database log of the statements cancelled at their statement timeout
// (logged), which puts here every table one of those statements read. That README section also
// records why the remaining tables are left off: their reads leave gaps that a migration's lock
// gets in through. A table comes off only in the pull request that makes its reads short, with its
// measurement run again.
var heldTables = pgmigrate.HeldRelations{
	Exempt:  heldExemptNames(heldExemptFile),
	Section: `cmd/dispatch/README.md, "Relations read without a gap"`,
	Relations: []pgmigrate.HeldRelation{
		{Name: "graph_nodes", Measurement: measured(sampled("06:45Z to 06:58Z", "a holder in every one", "12.5", "17.8", "29.8"), logged("1,000"))},
		{Name: "artifacts", Measurement: measured(sampled("08:22Z to 08:34Z", "no holder in 0.43% of them, the longest gap 660 ms", "10.7", "15.0", "27.5"), logged("997"))},
		{Name: "comments", Measurement: measured(logged("987"))},
		{Name: "messages", Measurement: measured(logged("979"))},
		{Name: "message_blocks", Measurement: measured(logged("979"))},
		{Name: "asks", Measurement: measured(sampled("06:45Z to 06:58Z", "a holder in every one", "12.5", "19.2", "29.8"), logged("979"))},
		{Name: "document_blocks", Measurement: measured(logged("979"))},
		{Name: "issues", Measurement: measured(sampled("06:45Z to 06:58Z", "a holder in every one", "12.7", "23.6", "46.6"), logged("581"))},
		{Name: "artifact_versions", Measurement: measured(logged("580"))},
		{Name: "graph_tuples", Measurement: measured(sampled("06:45Z to 06:58Z", "a holder in every one", "12.6", "19.2", "29.8"), logged("570"))},
		{Name: "document_block_texts", Measurement: measured(logged("570"))},
		{Name: "ask_block_texts", Measurement: measured(logged("570"))},
		{Name: "comment_block_texts", Measurement: measured(logged("570"))},
		{Name: "projects", Measurement: measured(logged("570"))},
		{Name: "document_search", Measurement: measured(logged("570"))},
		{Name: "embeddings", Measurement: measured(logged("515"))},
		{Name: "refs", Measurement: measured(logged("409"))},
		{Name: "block_refs", Measurement: measured(logged("409"))},
		{Name: "ask_block_refs", Measurement: measured(logged("409"))},
		{Name: "comment_block_refs", Measurement: measured(logged("409"))},
		{Name: "message_block_refs", Measurement: measured(logged("409"))},
		{Name: "comment_blocks", Measurement: measured(logged("409"))},
		{Name: "ask_blocks", Measurement: measured(logged("409"))},
		{Name: "events", Measurement: measured(logged("59"))},
	}}

// measured words the measurements of a table, each taken on 2026-12-03 while build e778a6d640
// served two pods.
func measured(measurements ...string) string {
	return "measured on 2026-12-03 while build e778a6d640 served two pods: " + strings.Join(measurements, "; ")
}

// sampled words a measurement by the sample of pg_locks over window: 3,000 read-only samples about
// 245 ms apart of the table's granted AccessShareLock holders, joined to pg_stat_activity, found
// what free says of the samples' holders, and the oldest holder's age at the 50th and the 95th
// percentile and at most, in seconds.
func sampled(window, free, p50, p95, most string) string {
	return fmt.Sprintf("3,000 read-only samples of its AccessShareLock holders in pg_locks, joined to pg_stat_activity, about 245 ms apart from %s, found %s, its oldest holder %s s old at p50, %s s at p95 and %s s at most", window, free, p50, p95, most)
}

// logged words a measurement by the database log: how many of the statements cancelled at their
// 15 s statement timeout from 07:12Z to 08:10Z, paired with their text, read the table.
func logged(read string) string {
	return fmt.Sprintf("of the 1,094 statements the database log shows cancelled at their 15 s statement timeout from 07:12Z to 08:10Z, 1,078 paired with their text (among them 569 searches, 430 backlink closures and 56 last-human reads), %s read it", read)
}
