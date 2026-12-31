package mentions

import "github.com/sjawhar/envoy/internal/dispatch/text"

// CandidateScan keeps address and unresolved bare candidates beside their original text.
// Copies may select disjoint ranges without changing the source scan.
type CandidateScan struct {
	body  string
	spans [][]int
	bare  []bareMention
	keys  []string
	hasID bool
}

// ScanCandidates enumerates reference candidates once, without resolving their targets.
func ScanCandidates(body string) CandidateScan {
	spans := text.ReferenceSpans(body)
	bare, keys, hasID := bareCandidates(body, spans)
	return CandidateScan{body: body, spans: spans, bare: bare, keys: keys, hasID: hasID}
}

// Offsets lists this scan's address and unresolved bare candidates in byte order.
func (s CandidateScan) Offsets() []int {
	spans, bare := s.spans, s.bare
	offsets := make([]int, 0, len(spans)+len(bare))
	for len(spans) > 0 || len(bare) > 0 {
		if len(bare) == 0 || len(spans) > 0 && spans[0][0] < bare[0].offset {
			offsets, spans = append(offsets, spans[0][0]), spans[1:]
			continue
		}
		offsets, bare = append(offsets, bare[0].offset), bare[1:]
	}
	return offsets
}

// Within selects candidates wholly inside ascending, disjoint half-open ranges.
// It declines when a range boundary cuts through a candidate.
func (s CandidateScan) Within(ranges [][2]int) (CandidateScan, bool) {
	for at, bounds := range ranges {
		if bounds[0] < 0 || bounds[1] < bounds[0] || bounds[1] > len(s.body) || at > 0 && bounds[0] < ranges[at-1][1] {
			return CandidateScan{}, false
		}
	}
	selected := s
	var ok bool
	selected.spans, ok = candidatesWithin(s.spans, ranges, func(span []int) (int, int) { return span[0], span[1] })
	if !ok {
		return CandidateScan{}, false
	}
	selected.bare, ok = candidatesWithin(s.bare, ranges, func(bare bareMention) (int, int) {
		if bare.key != "" {
			return bare.offset, bare.offset + len(bare.key)
		}
		return bare.offset, bare.offset + 1 + len(bare.id)
	})
	if !ok {
		return CandidateScan{}, false
	}
	if len(selected.bare) != len(s.bare) {
		selected.keys, selected.hasID = nil, false
		seen := make(map[string]struct{})
		for _, bare := range selected.bare {
			if bare.key == "" {
				selected.hasID = true
				continue
			}
			if _, held := seen[bare.key]; !held {
				selected.keys = append(selected.keys, bare.key)
				seen[bare.key] = struct{}{}
			}
		}
	}
	return selected, true
}

func candidatesWithin[T any](all []T, ranges [][2]int, extent func(T) (int, int)) ([]T, bool) {
	var kept []T
	next, omitted := 0, false
	for position, candidate := range all {
		from, to := extent(candidate)
		for next < len(ranges) && ranges[next][1] <= from {
			next++
		}
		inside := next < len(ranges) && from >= ranges[next][0]
		if inside && to > ranges[next][1] || !inside && next < len(ranges) && to > ranges[next][0] {
			return nil, false
		}
		if !inside {
			if !omitted {
				kept = make([]T, 0, len(all)-1)
				kept = append(kept, all[:position]...)
				omitted = true
			}
		} else if omitted {
			kept = append(kept, candidate)
		}
	}
	if !omitted {
		return all, true
	}
	return kept, true
}
