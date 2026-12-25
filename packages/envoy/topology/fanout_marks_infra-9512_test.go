package topology_test

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Each mark row of envoy_fanout counts, by the FanoutCount constant of each term, the terms that
// FanoutMarkTermsBytes holds for its key form, and a row whose keys fan-out purges also counts the
// markers those purges leave, which FanoutMarkTermsBytes leaves out. At the vectors' populations the
// rows' other terms, each key at the stored size of its form's longest key under a state batch's
// largest header block and the row's MaxBytes, sum to FanoutMarkTermsBytes.
func TestTheFanoutMarkRowsCountTheirTerms(t *testing.T) {
	t.Parallel()
	purge := topology.FanoutPerMarkPurgeMarker
	want := []struct {
		form     string
		maxBytes int
		terms    []topology.FanoutCount
	}{
		{"markcopy.<sid>", native.MarkCopyMaxBytes, []topology.FanoutCount{topology.FanoutPerMarkRecord, topology.FanoutPerMarkTombstone, purge}},
		{"markheld.<sid>", native.MarkHeldMaxBytes, []topology.FanoutCount{topology.FanoutPerMarkHeld, purge}},
		{"answered.<owner>.<sid>", native.EndAnsweredMaxBytes, []topology.FanoutCount{topology.FanoutPerAnsweredEndKey, purge}},
		{"answered.<owner>.<sid>.op", native.EndAnsweredMaxBytes, []topology.FanoutCount{topology.FanoutPerAnsweredEndKey, purge}},
		{"marks-repair.<partition>", native.MarksRepairPartitionMaxBytes, []topology.FanoutCount{topology.FanoutPerPartition}},
		{"marks-repair", native.MarksRepairMaxBytes, []topology.FanoutCount{topology.FanoutOne}},
		{"marks-identity", native.IdentityRecordMaxBytes, []topology.FanoutCount{topology.FanoutOne}},
		{"ends-identity", native.IdentityRecordMaxBytes, []topology.FanoutCount{topology.FanoutOne}},
		{"marks-reconciled", native.MarksReconciledMaxBytes, []topology.FanoutCount{topology.FanoutOne}},
		{"wake-key", native.WakeKeyValueMaxBytes, []topology.FanoutCount{topology.FanoutOne}},
	}

	rows := map[string]topology.FanoutPersistedKind{}
	for _, kind := range topology.FanoutPersistedKinds() {
		if kind.Store != topology.FanoutStateBucket {
			continue
		}
		if _, twice := rows[kind.Form]; twice {
			t.Errorf("envoy_fanout holds two rows of the form %s", kind.Form)
		}
		rows[kind.Form] = kind
	}
	termsOf := func(row topology.FanoutPersistedKind) []topology.FanoutCount {
		if row.Counts == nil {
			return []topology.FanoutCount{row.Count}
		}
		terms := make([]topology.FanoutCount, 0, len(row.Counts))
		for _, term := range row.Counts {
			terms = append(terms, term)
		}
		return terms
	}
	for _, w := range want {
		row, ok := rows[w.form]
		if !ok {
			t.Errorf("envoy_fanout has no row of the mark form %s", w.form)
			continue
		}
		if row.MaxBytes != w.maxBytes {
			t.Errorf("the row %s bounds a value at %d bytes, want %d", w.form, row.MaxBytes, w.maxBytes)
		}
		if row.Count != w.terms[0] {
			t.Errorf("the row %s has Count %q, want %q", w.form, row.Count, w.terms[0])
		}
		got, wantTerms := termsOf(row), slices.Clone(w.terms)
		slices.Sort(got)
		slices.Sort(wantTerms)
		if !slices.Equal(got, wantTerms) {
			t.Errorf("the row %s counts the terms %q, want %q", w.form, got, wantTerms)
		}
	}

	// A mark row's terms are the counts FanoutMarkTermsBytes multiplies its keys by: R, T and R + T
	// at the population, EndKeysMaxCount answered keys for each end-key form, one key for each
	// partition, and single keys.
	termCount := func(term topology.FanoutCount, live, starts, owners uint64, partitions uint32) (uint64, bool) {
		switch term {
		case topology.FanoutPerMarkRecord:
			return topology.MarkRecordsMaxCount(live, starts), true
		case topology.FanoutPerMarkTombstone:
			return topology.MarkTombstonesMaxCount(live, starts), true
		case topology.FanoutPerMarkHeld:
			return topology.MarkRecordsMaxCount(live, starts) + topology.MarkTombstonesMaxCount(live, starts), true
		case topology.FanoutPerAnsweredEndKey:
			return topology.EndKeysMaxCount(live, starts, owners), true
		case topology.FanoutPerPartition:
			return uint64(partitions), true
		case topology.FanoutOne:
			return 1, true
		}
		return 0, false
	}
	longest := strings.NewReplacer("<sid>", longestSession, "<owner>", longestOwner, "<partition>", strconv.FormatUint(math.MaxUint32, 10))
	for _, v := range markCountVectors {
		for _, partitions := range []uint32{1, 64} {
			var sum uint64
			for _, w := range want {
				row, ok := rows[w.form]
				if !ok {
					continue
				}
				key := storedBytes("$KV."+topology.FanoutStateBucket+"."+longest.Replace(row.Form), longestStateBatchHeader, row.MaxBytes)
				for _, term := range termsOf(row) {
					if term == purge {
						continue
					}
					count, ok := termCount(term, v.live, v.starts, v.owners, partitions)
					if !ok {
						t.Errorf("the row %s counts %q, a term FanoutMarkTermsBytes does not hold", row.Form, term)
						continue
					}
					sum += count * key
				}
			}
			// FanoutMarkTermsBytes bounds every answered key at the operator form's key, longer by
			// its suffix than an answered key of an owner's end key.
			sum += topology.EndKeysMaxCount(v.live, v.starts, v.owners) * uint64(len(native.EndOperatorSuffix))
			if terms := topology.FanoutMarkTermsBytes(v.live, v.starts, v.owners, partitions); sum != terms {
				t.Errorf("%s, %d partitions: the mark rows' terms sum to %d bytes, FanoutMarkTermsBytes(%d, %d, %d, %d) to %d", v.name, partitions, sum, v.live, v.starts, v.owners, partitions, terms)
			}
		}
	}
}
