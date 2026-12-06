package store

import (
	_ "embed"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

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

// heldTables are the relations on which the release a deploy replaces holds locks with so few gaps
// that every attempt of the runner's retry budget meets a holder with a chance of 1 % or more, so
// that the pre-deploy census refuses every pending migration not named in heldExemptFile that takes
// ACCESS EXCLUSIVE on one of them (pgmigrate.CensusOptions.Held). That release keeps serving while
// the new release migrates at boot, so a migration taking ACCESS EXCLUSIVE waits behind every read
// and holds off every read after it until it ends. The list is every relation whose free share is
// below heldCut in lockSample or in anyLockSample (heldBySample), named once with the measurement
// of the sample that puts it there, lockSample's where both do, so it follows the
// runner's constants: cmd/dispatch/README.md ("Relations read without a gap") gives the rule, the
// list and how to take each sample again. A relation comes off only in the pull request that makes
// its reads short, with each sample that holds it taken again.
var heldTables = pgmigrate.HeldRelations{
	Exempt:    strings.Fields(heldExemptFile),
	Section:   `cmd/dispatch/README.md, "Relations read without a gap"`,
	Relations: heldBySample(heldBySample(nil, lockSample), anyLockSample),
}

// heldAttempts is n, how many attempts the runner makes at a migration within its retry budget
// when each attempt waits LockTimeout for its lock and times out (pgmigrate.AttemptsWithin): 14
// under the three-minute budget. LockTimeout is the wait of a migration that sets no lock_timeout
// of its own; one that sets a shorter one gets more attempts, up to pgmigrate.AttemptsWithin(0),
// 20.
var heldAttempts = pgmigrate.AttemptsWithin(pgmigrate.LockTimeout)

// heldMiss is the chance, 1 in 100, from which the census holds a relation: the chance that each
// of the heldAttempts attempts meets a holder of it, and so that the migration never gets in.
const heldMiss = 0.01

// heldCut is the free share p below which the census holds a relation: where (1 − p)^n, the
// chance that all n = heldAttempts attempts meet a holder, is heldMiss or more, so p < 1 −
// 0.01^(1/n), 28.0 % at n = 14. The reading treats the samples as independent: each attempt finds
// the relation free with the chance p, whatever the attempt before it found.
var heldCut = 1 - math.Pow(heldMiss, 1/float64(heldAttempts))

// sampled is one relation of a sample of pg_locks that heldTables comes from: its name, its free
// share p and the measurement that puts it on the list, which a refusal quotes.
type sampled interface {
	relation() string
	share() float64
	measurement() string
}

// heldBySample appends to held the relations of sample whose free share is below heldCut, in the
// sample's order, each with its measurement. It skips a relation whose name held already holds,
// keeping the first measurement.
func heldBySample[R sampled](held []pgmigrate.HeldRelation, sample []R) []pgmigrate.HeldRelation {
	for _, r := range sample {
		if r.share() < heldCut {
			name := r.relation()
			if slices.ContainsFunc(held, func(h pgmigrate.HeldRelation) bool { return h.Name == name }) {
				continue
			}
			held = append(held, pgmigrate.HeldRelation{Name: name, Measurement: r.measurement()})
		}
	}
	return held
}

// lockSampleCount is how many samples lockSample took.
const lockSampleCount = 3000

// sampledRelation is one relation of lockSample: free, how many of the samples found no session
// holding it; gap, its longest run of such samples; and p50, p95 and most, its oldest holder's
// transaction age in seconds at the 50th and the 95th percentile and at most, as the sample
// printed them, empty where the sample read no holder's age.
type sampledRelation struct {
	name           string
	free           int
	gap            time.Duration
	p50, p95, most string
}

func (r sampledRelation) relation() string { return r.name }

// share is r's free share p: the share of lockSample's samples that found no holder of it.
func (r sampledRelation) share() float64 { return float64(r.free) / lockSampleCount }

// measurement words what puts r on the list, which a refusal quotes.
func (r sampledRelation) measurement() string {
	oldest := "the sample read no holder's age"
	if r.p50 != "" {
		oldest = fmt.Sprintf("its oldest holder's transaction was %s s old at p50, %s s at p95 and %s s at most", r.p50, r.p95, r.most)
	}
	return fmt.Sprintf("a sample of pg_locks on 2026-12-03 from 14:58Z to 15:10Z, while build e778a6d640 served two pods: of 3,000 read-only samples a median 236 ms apart, %d, %.2f%%, found no session holding AccessShareLock on it, in runs of at most %v, and %s", r.free, 100*r.share(), r.gap, oldest)
}

// lockSample is the first sample of pg_locks that heldTables comes from (anyLockSample is the
// second): 3,000 read-only samples of Dispatch's production database on 2026-12-03 from 14:58:25Z
// to 15:10:44Z, a median 236 ms apart and at most 771 ms, while two pods of build e778a6d640
// served. Each sample counted, for each relation of schema public, the sessions holding a granted
// AccessShareLock on it, joined to their transactions' starts. It holds each of the 117 tables and
// views the sample found a holder of at least once, the least free first; a relation of public it
// does not name had no holder in any sample.
var lockSample = []sampledRelation{
	{"artifacts", 9, 459 * time.Millisecond, "10.7", "14.8", "17.8"},
	{"issues", 14, 459 * time.Millisecond, "10.5", "14.7", "17.8"},
	{"comments", 15, 240 * time.Millisecond, "10.6", "14.7", "17.8"},
	{"asks", 16, 459 * time.Millisecond, "10.6", "14.7", "17.8"},
	{"graph_tuples", 18, 459 * time.Millisecond, "10.7", "14.8", "17.8"},
	{"graph_nodes", 23, 459 * time.Millisecond, "10.6", "14.8", "17.8"},
	{"message_blocks", 26, 680 * time.Millisecond, "10.5", "14.7", "17.8"},
	{"projects", 35, 1642 * time.Millisecond, "10.5", "14.7", "16.6"},
	{"document_blocks", 48, 912 * time.Millisecond, "10.6", "14.7", "17.8"},
	{"artifact_versions", 50, 1348 * time.Millisecond, "10.6", "14.7", "16.6"},
	{"messages", 53, 1810 * time.Millisecond, "10.5", "14.7", "17.8"},
	{"events", 106, 1407 * time.Millisecond, "18.4", "110.3", "138.4"},
	{"document_block_texts", 120, 8942 * time.Millisecond, "10.6", "14.7", "16.6"},
	{"embeddings", 136, 10262 * time.Millisecond, "11.0", "14.9", "26.9"},
	{"document_search", 140, 9778 * time.Millisecond, "10.7", "14.7", "16.6"},
	{"comment_block_texts", 143, 12874 * time.Millisecond, "10.7", "14.7", "16.6"},
	{"ask_block_texts", 143, 12874 * time.Millisecond, "10.7", "14.7", "16.6"},
	{"refs", 479, 2133 * time.Millisecond, "1.5", "8.4", "17.8"},
	{"block_refs", 506, 2106 * time.Millisecond, "1.5", "8.4", "17.8"},
	{"comment_blocks", 596, 2243 * time.Millisecond, "1.2", "6.6", "17.8"},
	{"comment_block_refs", 626, 2243 * time.Millisecond, "1.2", "6.6", "17.8"},
	{"message_block_refs", 639, 2243 * time.Millisecond, "1.2", "6.6", "17.8"},
	{"ask_blocks", 639, 2243 * time.Millisecond, "1.2", "6.6", "17.8"},
	{"ask_block_refs", 640, 2243 * time.Millisecond, "1.2", "6.6", "17.8"},
	{"issue_components", 762, 2387 * time.Millisecond, "1.1", "7.1", "17.8"},
	{"issue_links", 762, 2387 * time.Millisecond, "1.1", "7.1", "17.8"},
	{"components", 787, 2387 * time.Millisecond, "1.0", "6.8", "17.8"},
	{"issue_component_members", 788, 2387 * time.Millisecond, "1.0", "6.8", "17.8"},
	{"priority_tuples", 1024, 3691 * time.Millisecond, "0.8", "6.0", "10.4"},
	{"priority_nodes", 1063, 4073 * time.Millisecond, "0.7", "5.7", "9.9"},
	{"issue_external_links", 1155, 5538 * time.Millisecond, "0.8", "5.9", "9.9"},
	{"pull_request_heads", 1203, 5538 * time.Millisecond, "0.8", "5.9", "9.9"},
	{"design_gates", 1208, 5538 * time.Millisecond, "0.8", "5.9", "9.9"},
	{"server_processes", 1311, 5153 * time.Millisecond, "0.5", "7.8", "14.4"},
	{"owner_lock_legacy_mark", 1313, 5153 * time.Millisecond, "0.5", "7.8", "14.4"},
	{"ask_followers", 1775, 6594 * time.Millisecond, "0.8", "7.6", "17.8"},
	{"document_indexed_versions", 1880, 7640 * time.Millisecond, "1.1", "9.3", "14.4"},
	{"doc_updates", 1915, 12391 * time.Millisecond, "0.8", "9.5", "14.4"},
	{"artifact_reviews", 1934, 17384 * time.Millisecond, "0.6", "9.5", "14.4"},
	{"graph_edges", 1995, 9178 * time.Millisecond, "1.1", "7.8", "17.8"}, // a view
	{"architecture_snapshots", 1996, 9178 * time.Millisecond, "1.1", "7.8", "17.8"},
	{"component_depends", 1996, 9178 * time.Millisecond, "1.1", "7.8", "17.8"},
	{"doc_checkpoints", 2196, 12391 * time.Millisecond, "1.2", "10.5", "14.4"},
	{"schema_migrations", 2304, 25711 * time.Millisecond, "0.3", "3.3", "10.4"},
	{"post_body_history", 2311, 25711 * time.Millisecond, "0.3", "3.4", "10.4"},
	{"document_block_versions", 2354, 16481 * time.Millisecond, "1.4", "11.1", "14.4"},
	{"duty_holds", 2433, 10742 * time.Millisecond, "0.1", "0.5", "1.3"},
	{"search_text_versions_fill", 2450, 11863 * time.Millisecond, "0.1", "0.5", "1.3"},
	{"legion_observations", 2534, 117097 * time.Millisecond, "1.4", "6.2", "9.3"},
	{"doc_closed_edit_sources", 2544, 23468 * time.Millisecond, "2.2", "11.7", "14.4"},
	{"doc_settlements_pending", 2603, 23497 * time.Millisecond, "0.4", "2.2", "11.4"},
	{"issue_facts", 2629, 130713 * time.Millisecond, "1.9", "8.5", "12.1"},
	{"comment_deliveries", 2635, 12187 * time.Millisecond, "0.0", "0.3", "0.7"},
	{"message_deliveries", 2664, 12187 * time.Millisecond, "0.0", "0.2", "0.6"},
	{"search_text_versions", 2701, 16239 * time.Millisecond, "0.1", "0.6", "1.3"},
	{"legion_current", 2735, 33405 * time.Millisecond, "0.7", "4.3", "7.2"},
	{"issue_facts_computed", 2736, 142983 * time.Millisecond, "1.8", "6.9", "9.3"},
	{"legion_settings", 2736, 142983 * time.Millisecond, "1.8", "6.9", "9.3"},
	{"doc_pending_authors", 2736, 25896 * time.Millisecond, "0.6", "2.3", "4.1"},
	{"workflow_tuples", 2801, 122260 * time.Millisecond, "1.0", "3.9", "6.0"},
	{"workflow_nodes", 2802, 122260 * time.Millisecond, "1.0", "3.9", "6.0"},
	{"search_coverage_counts", 2830, 237861 * time.Millisecond, "5.3", "14.4", "15.6"},
	{"issue_filings", 2890, 133969 * time.Millisecond, "2.1", "10.9", "12.1"},
	{"comment_block_state", 2892, 39732 * time.Millisecond, "0.1", "0.3", "0.6"},
	{"search_term_stats", 2904, 257501 * time.Millisecond, "2.5", "12.1", "13.2"},
	{"search_term_queue", 2910, 496570 * time.Millisecond, "2.8", "12.3", "13.2"},
	{"write_suggestions", 2913, 119355 * time.Millisecond, "0.9", "2.6", "3.7"},
	{"issue_role_holders", 2915, 73360 * time.Millisecond, "0.2", "1.1", "2.1"},
	{"user_threads", 2935, 48297 * time.Millisecond, "0.1", "0.5", "0.6"},
	{"legion_event_parts", 2940, 47729 * time.Millisecond, "0.0", "0.2", "0.4"},
	{"search_items_queue", 2944, 51540 * time.Millisecond, "0.1", "0.2", "0.4"},
	{"project_role_holder_marks", 2945, 108647 * time.Millisecond, "0.4", "1.1", "2.1"},
	{"check_results", 2957, 165087 * time.Millisecond, "0.3", "3.7", "4.1"},
	{"embedding_issue_sources", 2959, 185691 * time.Millisecond, "0.8", "2.9", "3.2"},
	{"comment_mentions", 2962, 73600 * time.Millisecond, "0.2", "0.3", "0.7"},
	{"doc_ask_block_authors", 2966, 87935 * time.Millisecond, "0.2", "0.6", "3.9"},
	{"user_ask_snooze", 2976, 149189 * time.Millisecond, "0.1", "0.3", "0.4"},
	{"pg_stat_statements", 2979, 586563 * time.Millisecond, "1.8", "5.0", "5.3"}, // a view
	{"handoffs", 2982, 91268 * time.Millisecond, "0.1", "0.1", "0.3"},
	{"route_roster", 2983, 182473 * time.Millisecond, "0.0", "0.6", "0.6"},
	{"agent_read_tokens", 2983, 223945 * time.Millisecond, "0.0", "0.1", "0.1"},
	{"agent_tokens", 2983, 223945 * time.Millisecond, "0.0", "0.1", "0.1"},
	{"issue_facts_cursor", 2985, 133956 * time.Millisecond, "0.1", "0.3", "0.5"},
	{"user_issue_state", 2986, 207603 * time.Millisecond, "0.1", "0.3", "0.4"},
	{"search_coverage_issues", 2987, 255844 * time.Millisecond, "0.5", "1.2", "1.4"},
	{"refs_forms_owed", 2988, 240046 * time.Millisecond, "0.4", "2.2", "2.5"},
	{"user_agent_read", 2988, 156318 * time.Millisecond, "0.1", "0.2", "0.2"},
	{"user_agent_reply_read", 2988, 156318 * time.Millisecond, "0.1", "0.2", "0.2"},
	{"user_agent_state", 2988, 156318 * time.Millisecond, "0.1", "0.2", "0.2"},
	{"user_agent_thread_dismissed", 2990, 235542 * time.Millisecond, "0.0", "0.2", "0.2"},
	{"comment_watermarks", 2990, 220022 * time.Millisecond, "0.0", "0.0", "0.0"},
	{"session_reached_projects", 2992, 260637 * time.Millisecond, "0.1", "0.1", "0.1"},
	{"text_trees", 2993, 224492 * time.Millisecond, "0.1", "0.5", "0.5"},
	{"search_term_totals", 2994, 311007 * time.Millisecond, "0.3", "0.6", "0.6"},
	{"ask_block_state", 2994, 272102 * time.Millisecond, "0.1", "0.1", "0.1"},
	{"session_titles", 2994, 505013 * time.Millisecond, "0.1", "0.1", "0.1"},
	{"github_rate_limits", 2994, 198667 * time.Millisecond, "0.1", "0.1", "0.1"},
	{"request_keys", 2995, 380232 * time.Millisecond, "0.0", "0.0", "0.0"},
	{"message_block_state", 2996, 401828 * time.Millisecond, "0.1", "0.1", "0.1"},
	{"people", 2996, 411227 * time.Millisecond, "0.0", "0.0", "0.0"},
	{"server_build_announcements", 2996, 277420 * time.Millisecond, "0.0", "0.0", "0.0"},
	{"outbox_role_undelivered_notes", 2996, 347161 * time.Millisecond, "", "", ""},
	{"search_coverage_deltas", 2997, 637490 * time.Millisecond, "0.3", "0.6", "0.6"},
	{"search_coverage_filled", 2997, 637490 * time.Millisecond, "0.3", "0.6", "0.6"},
	{"check_result_retractions", 2997, 471272 * time.Millisecond, "0.1", "0.1", "0.1"},
	{"comment_fallback_copies", 2997, 268375 * time.Millisecond, "", "", ""},
	{"graph_backfill_horizon", 2998, 418085 * time.Millisecond, "0.0", "0.1", "0.1"},
	{"block_index_event_cursors", 2998, 418085 * time.Millisecond, "0.0", "0.1", "0.1"},
	{"user_agent_pin", 2998, 659685 * time.Millisecond, "0.1", "0.1", "0.1"},
	{"outbox_role_copy_expiries", 2998, 409254 * time.Millisecond, "", "", ""},
	{"block_grammar_owed", 2999, 499217 * time.Millisecond, "0.0", "0.0", "0.0"},
	{"reference_excerpt_backoff", 2999, 512746 * time.Millisecond, "0.0", "0.0", "0.0"},
	{"doc_retired_clients", 2999, 601684 * time.Millisecond, "", "", ""},
	{"delivery_changes_pending", 2999, 459213 * time.Millisecond, "", "", ""},
	{"user_sessions", 2999, 390087 * time.Millisecond, "", "", ""},
	{"delivery_pull_requests", 2999, 446685 * time.Millisecond, "", "", ""},
	{"architecture_sources", 2999, 572508 * time.Millisecond, "", "", ""},
}

// anyLockSampleCount is how many samples anyLockSample took.
const anyLockSampleCount = 44228

// anyLockRelation is one relation of anyLockSample: free, how many of the samples found no other
// session holding a granted lock of any mode on it; and gap, the time from the first to the last
// sample of its longest run of such samples.
type anyLockRelation struct {
	name string
	free int
	gap  time.Duration
}

func (r anyLockRelation) relation() string { return r.name }

// share is r's free share p: the share of anyLockSample's samples that found no other session
// holding a lock on it.
func (r anyLockRelation) share() float64 { return float64(r.free) / anyLockSampleCount }

// measurement words what puts r on the list, which a refusal quotes.
func (r anyLockRelation) measurement() string {
	return fmt.Sprintf("a read of pg_locks on 2026-12-06 from 11:49Z to 12:54Z, while build 7db24532 served: of 44,228 read-only samples a median 80 ms apart, %d, %.2f%%, found no other session holding a granted lock of any mode on it, in runs of at most %v, as cmd/dispatch/README.md records under \"Relations read without a gap\"", r.free, 100*r.share(), r.gap)
}

// anyLockSample is the second sample of pg_locks that heldTables comes from, whose free share
// counts a lock of every mode, since ACCESS EXCLUSIVE conflicts with each, where lockSample counts
// AccessShareLock alone: 44,228 read-only samples of Dispatch's production database on 2026-12-06
// from 11:49:48Z to 12:54:51Z, a median 80 ms apart and at most 2,565 ms, while build 7db24532
// (legion-envoy-v35.125.0) served. Each sample read every relation lock, of any mode, on 17
// tables, leaving out the sampler's own sessions. It holds each of the 16 tables on which the
// sample found another session holding a granted lock at least once, the least free first; the
// 17th, project_access, had no holder in any sample. cmd/dispatch/README.md ("Relations read
// without a gap") records the read and gives the query and the psql command that take it again.
var anyLockSample = []anyLockRelation{
	{"artifacts", 0, 0},
	{"asks", 0, 0},
	{"comments", 0, 0},
	{"embeddings", 0, 0},
	{"issues", 0, 0},
	{"graph_tuples", 5, 160 * time.Millisecond},
	{"graph_nodes", 9, 320 * time.Millisecond},
	{"projects", 31, 800 * time.Millisecond},
	{"messages", 39, 480 * time.Millisecond},
	{"document_blocks", 64, 640 * time.Millisecond},
	{"artifact_versions", 73, 640 * time.Millisecond},
	{"issue_components", 2473, 1600 * time.Millisecond},
	{"priority_tuples", 4977, 2709 * time.Millisecond},
	{"server_processes", 8254, 4160 * time.Millisecond},
	{"session_titles", 43143, 54639 * time.Millisecond},
	{"priority_members", 43573, 60001 * time.Millisecond},
}
