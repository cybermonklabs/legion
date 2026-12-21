package citarget

import (
	"fmt"
	"strings"
)

// MaxRecords bounds one atomic report, including raw Bazel retry attempts.
// Larger invocations use multiple bounded batches; no row is silently dropped.
const MaxRecords = 4096

// ValidateGroupMembers checks the staging worker's member bound and exact member identities.
// Ordinary runs have no group members.
func ValidateGroupMembers(members []GroupMember) error {
	const maxGroupMembers = 64
	if len(members) > maxGroupMembers {
		return fmt.Errorf("a staging report holds at most %d members", maxGroupMembers)
	}
	if len(members) == 0 {
		return nil
	}
	seen := make(map[int]bool, len(members))
	for _, member := range members {
		if member.Number < 1 || seen[member.Number] || len(member.Head) != 40 || strings.IndexFunc(member.Head, func(r rune) bool {
			return (r < '0' || r > '9') && (r < 'a' || r > 'f')
		}) >= 0 {
			return fmt.Errorf("each staging member needs a distinct positive pull request number and a lowercase 40-hex head")
		}
		seen[member.Number] = true
	}
	return nil
}

// ValidateReport checks observations before a transaction stores any of them.
func ValidateReport(records []Record, summaries []Summary) error {
	if len(records) > MaxRecords || len(summaries) > MaxRecords {
		return fmt.Errorf("a report holds at most %d records and %d summaries", MaxRecords, MaxRecords)
	}
	if len(records) == 0 && len(summaries) == 0 {
		return fmt.Errorf("a target report names at least one record or target summary")
	}
	held := map[ResultID]Record{}
	for _, record := range records {
		record = record.Canonical()
		if !ValidLabel(record.ID.Label) || record.ID.Configuration.ID == "" || record.ID.Run < 1 || record.ID.Shard < 1 || record.ID.Attempt < 1 {
			return fmt.Errorf("each result names an absolute target, configuration, and positive run, shard and Bazel attempt")
		}
		if record.Status == "" {
			return fmt.Errorf("target %s has no Bazel status", record.ID.Label)
		}
		if !knownExecution(record.Execution) {
			return fmt.Errorf("target %s has an unknown execution kind %q", record.ID.Label, record.Execution)
		}
		if earlier, ok := held[record.ID]; ok && !sameRecord(earlier, record) {
			return fmt.Errorf("target %s has contradictory duplicates of one immutable result identity", record.ID.Label)
		}
		held[record.ID] = record
		// Real JUnit/Bun reports can contain repeated unnamed hooks. Keep
		// them all; a selector matching more than one proves no exact case.
		for _, test := range record.Cases {
			if strings.TrimSpace(test.Name) == "" {
				return fmt.Errorf("target %s has an empty case identity", record.ID.Label)
			}
			switch test.Status {
			case "pass", "fail", "skip", "unfinished":
			default:
				return fmt.Errorf("case %q has an unknown terminal status %q", test.Name, test.Status)
			}
		}
	}
	type key struct{ label, configuration string }
	seen := map[key]Summary{}
	for _, summary := range summaries {
		summary = summary.Canonical()
		if !ValidLabel(summary.Label) || summary.Configuration == "" || summary.Status == "" || summary.Runs < 0 || summary.Shards < 0 || summary.Total < 0 {
			return fmt.Errorf("each target summary names a target, configuration and status with nonnegative counts")
		}
		identity := key{summary.Label, summary.Configuration}
		if earlier, ok := seen[identity]; ok && earlier != summary {
			return fmt.Errorf("target %s has conflicting completed summaries", summary.Label)
		}
		seen[identity] = summary
	}
	return nil
}

func knownExecution(execution string) bool {
	return execution == "executed" || execution == "reused-local" || execution == "reused-remote"
}

// ValidateSelection requires an explicit, complete universe/reached complement.
// A caller cannot turn a held-back lane, a failed query or a missing report into
// a nonselection fact by leaving targets out of the reached set.
func ValidateSelection(universe []SelectionTargetInput, reached, notSelected []string) error {
	if len(universe) > MaxRecords || len(reached) > MaxRecords || len(notSelected) > MaxRecords {
		return fmt.Errorf("a selection batch holds at most %d targets", MaxRecords)
	}
	members := map[string]bool{}
	for _, target := range universe {
		label := NormalizeLabel(target.Label)
		if !ValidLabel(label) || members[label] {
			return fmt.Errorf("selection universe has an invalid or repeated target %q", target.Label)
		}
		members[label] = true
	}
	seen := map[string]bool{}
	for _, set := range [][]string{reached, notSelected} {
		for _, target := range set {
			label := NormalizeLabel(target)
			if !members[label] || seen[label] {
				return fmt.Errorf("selection sets overlap, repeat, or name a target outside the universe: %q", target)
			}
			seen[label] = true
		}
	}
	if len(seen) != len(members) {
		return fmt.Errorf("selection reached and not_selected are not a complete complement of the universe")
	}
	return nil
}
