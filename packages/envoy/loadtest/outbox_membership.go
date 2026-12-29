package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type outboxIDRange struct {
	first int64
	last  int64
}

type outboxIDSet []outboxIDRange

func parseOutboxIDs(text string) (outboxIDSet, int64, bool) {
	if text == "" {
		return nil, 0, true
	}
	var ranges outboxIDSet
	var count, previous int64
	for part := range strings.SplitSeq(text, ",") {
		left, right, span := strings.Cut(part, "-")
		first, err := strconv.ParseInt(left, 10, 64)
		if err != nil || first <= 0 || first <= previous {
			return nil, 0, false
		}
		last := first
		if span {
			last, err = strconv.ParseInt(right, 10, 64)
			if err != nil || last <= first {
				return nil, 0, false
			}
		}
		n := last - first + 1
		if count > int64(1<<63-1)-n {
			return nil, 0, false
		}
		count += n
		ranges = append(ranges, outboxIDRange{first: first, last: last})
		previous = last
	}
	return ranges, count, true
}

func (s outboxIDSet) contains(id int64) bool {
	for _, r := range s {
		if id >= r.first && id <= r.last {
			return true
		}
	}
	return false
}

func (b outboxSentBatch) publishedMembership() ([4]outboxIDSet, string) {
	var sets [4]outboxIDSet
	if b.Unmeasured != "" {
		return sets, b.Unmeasured
	}
	var total int64
	var all outboxIDSet
	for i, text := range []string{b.TimedIDs, b.UnstampedIDs, b.NoSendIDs, b.UnackedIDs} {
		set, n, valid := parseOutboxIDs(text)
		if !valid {
			return sets, "the sent batch has invalid compact ID ranges"
		}
		if total > int64(1<<63-1)-n {
			return sets, "the sent batch membership count overflows"
		}
		total += n
		sets[i] = set
		all = append(all, set...)
	}
	slices.SortFunc(all, func(a, b outboxIDRange) int {
		if a.first < b.first {
			return -1
		}
		if a.first > b.first {
			return 1
		}
		return 0
	})
	for i, r := range all {
		if r.first < b.FirstID || r.last > b.LastID || (i > 0 && r.first <= all[i-1].last) {
			return sets, "the sent batch membership overlaps or is outside first_id/last_id"
		}
	}
	if b.Published < 0 || total != int64(b.Published) {
		return sets, "the four membership cardinalities do not sum to published"
	}
	if (len(all) == 0 && (b.FirstID != 0 || b.LastID != 0)) ||
		(len(all) > 0 && (b.FirstID != all[0].first || b.LastID != all[len(all)-1].last)) {
		return sets, "a sent batch has invalid first_id/last_id"
	}
	if len(sets[0]) > 0 && (!b.Stamped || !sets[0].contains(b.MaxCommitToAckID)) {
		return sets, "the maximum does not identify an event in timed_ids"
	}
	if len(sets[0]) == 0 && b.Stamped {
		return sets, "the maximum has no timed_ids population"
	}
	before, _, valid := parseOutboxIDs(b.BeforeCommitIDs)
	if !valid {
		return sets, "invalid commit_to_ack_before_commit_ids"
	}
	if len(before) > 0 && !(b.BeforeCommitGapMS > 10) {
		return sets, "the sent batch line has no valid commit_to_ack_before_commit_gap_ms"
	}
	for _, r := range before {
		covered := false
		for _, u := range sets[1] {
			if r.first >= u.first && r.last <= u.last {
				covered = true
				break
			}
		}
		if !covered {
			return sets, "commit_to_ack_before_commit_ids is not a subset of unstamped_ids"
		}
	}
	return sets, ""
}

func (r *attributionPassesRecord) withPublishedMembership(batches []outboxSentBatch) {
	r.AckLines = len(batches)
	for i := range r.Passes {
		p := &r.Passes[i]
		p.AckBatches, p.AckUnstamped, p.AckNoSend, p.AckAtMost = 0, 0, 0, false
		p.CommitToLastAckMS, p.AckUnmeasured = nil, ""
		p.CommitToOwnAckMS = nil
		if len(p.EventIDs) == 0 || len(p.EventIDs) != p.Events {
			p.AckUnmeasured = "the pass has no complete event-id list"
			continue
		}
		for j, id := range p.EventIDs {
			if id <= 0 || (j > 0 && id <= p.EventIDs[j-1]) {
				p.AckUnmeasured = "the pass's event-id list is not distinct and increasing"
			}
		}
		if p.AckUnmeasured != "" {
			continue
		}
		seen := map[outboxSentBatch]bool{}
		covered := map[int64]string{}
		var ownMaximum, outsideMaximum *float64
		var outsideID int64
		var problems []string
		for _, b := range batches {
			if seen[b] && b.Instance != "" && b.Started != "" && b.Logged != "" {
				continue
			}
			seen[b] = true
			if b.Published == 0 {
				if b.Membership {
					if _, why := b.publishedMembership(); why != "" {
						problems = append(problems, why)
					}
				}
				continue
			}
			at, _ := slices.BinarySearch(p.EventIDs, b.FirstID)
			if b.FirstID <= 0 || b.LastID < b.FirstID {
				problem := b.Unmeasured
				if problem == "" {
					problem = "a sent batch has invalid first_id/last_id"
				}
				problems = append(problems, problem)
				continue
			}
			if at == len(p.EventIDs) || p.EventIDs[at] > b.LastID {
				continue
			}
			sets, why := b.publishedMembership()
			if !b.Membership {
				why = b.coverageProblem()
				sets = [4]outboxIDSet{{{first: b.FirstID, last: b.LastID}}}
			}
			if why != "" {
				problems = append(problems, why)
				continue
			}
			used, timed := false, false
			for _, id := range p.EventIDs[at:] {
				if id > b.LastID {
					break
				}
				for kind, set := range sets {
					if !set.contains(id) {
						continue
					}
					used = true
					if _, duplicate := covered[id]; duplicate {
						problems = append(problems, fmt.Sprintf("distinct sent batches overlap at event %d", id))
					}
					label := []string{"timed", "unstamped", "no-send", "unacked"}[kind]
					covered[id] = label
					switch kind {
					case 0:
						timed = true
					case 1:
						p.AckUnstamped++
						problems = append(problems, fmt.Sprintf("event %d is unstamped", id))
					case 2:
						p.AckNoSend++
					case 3:
						problems = append(problems, fmt.Sprintf("event %d is unacked", id))
					}
				}
			}
			if used {
				p.AckBatches++
			}
			if timed {
				if _, own := slices.BinarySearch(p.EventIDs, b.MaxCommitToAckID); own {
					if ownMaximum == nil || b.MaxCommitToAckMS > *ownMaximum {
						ownMaximum = new(b.MaxCommitToAckMS)
					}
				} else if outsideMaximum == nil || b.MaxCommitToAckMS > *outsideMaximum {
					outsideMaximum, outsideID = new(b.MaxCommitToAckMS), b.MaxCommitToAckID
				}
			}
		}
		timed := 0
		for _, id := range p.EventIDs {
			switch covered[id] {
			case "":
				problems = append(problems, fmt.Sprintf("event %d is absent from published membership", id))
			case "timed":
				timed++
			}
		}
		if timed == 0 {
			problems = append(problems, "no positive timed ACK population for the pass")
		}
		if len(problems) > 0 {
			p.AckUnmeasured = strings.Join(problems, "; ")
		} else {
			p.CommitToOwnAckMS = ownMaximum
			maximum := 0.0
			if ownMaximum != nil {
				maximum = *ownMaximum
			}
			if outsideMaximum != nil && (ownMaximum == nil || *outsideMaximum > *ownMaximum) {
				maximum = *outsideMaximum
				if maximum > 1000 && (ownMaximum == nil || *ownMaximum <= 1000) {
					p.AckUnmeasured = fmt.Sprintf("maximum event %d is outside the pass and exceeds 1 s", outsideID)
					continue
				}
				p.AckAtMost = true
			}
			p.CommitToLastAckMS = new(maximum)
		}
	}
}
