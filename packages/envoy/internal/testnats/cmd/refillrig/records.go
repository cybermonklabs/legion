package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

const machineID = "e2e-refill"

type recordSet struct {
	name    string
	count   int
	variant int
}

func parseSets(spec string) ([]recordSet, error) {
	var sets []recordSet
	for part := range strings.SplitSeq(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, rest, ok := strings.Cut(part, "=")
		if !ok || name == "" || strings.ContainsAny(name, "_.") {
			return nil, fmt.Errorf("set %q: want name=count[:variant], a name without _ or .", part)
		}
		countText, variantText, hasVariant := strings.Cut(rest, ":")
		count, err := strconv.Atoi(countText)
		if err != nil || count < 0 {
			return nil, fmt.Errorf("set %q: count %q is not a whole number", part, countText)
		}
		variant := 1
		if hasVariant {
			if variant, err = strconv.Atoi(variantText); err != nil || variant < 1 || variant > 9 {
				return nil, fmt.Errorf("set %q: variant %q is not 1-9", part, variantText)
			}
		}
		sets = append(sets, recordSet{name: name, count: count, variant: variant})
	}
	return sets, nil
}

func sessionID(set string, index int) string { return fmt.Sprintf("ses_refill_%s_%d", set, index) }

func parseSessionID(id string) (string, int, bool) {
	rest, ok := strings.CutPrefix(id, "ses_refill_")
	if !ok {
		return "", 0, false
	}
	cut := strings.LastIndexByte(rest, '_')
	if cut <= 0 {
		return "", 0, false
	}
	index, err := strconv.Atoi(rest[cut+1:])
	if err != nil || index < 0 {
		return "", 0, false
	}
	return rest[:cut], index, true
}

func sessionTitle(set string, index, variant int) string {
	return fmt.Sprintf("refill %s %d v%d", set, index, variant)
}

func sessionDir(set string, variant int) string {
	return fmt.Sprintf("/refill/%s/v%d", set, variant)
}

func topics(index int, role string) []string {
	out := []string{}
	if role != "" && index == 0 {
		out = append(out, contracts.RoleTopicPrefix+role)
	}
	return out
}

func sessionRecord(set recordSet, index int, now int64) session.SessionEntry {
	return session.SessionEntry{
		SessionID:      sessionID(set.name, index),
		MachineID:      machineID,
		Dir:            sessionDir(set.name, set.variant),
		Title:          sessionTitle(set.name, index, set.variant),
		UpdatedAt:      now,
		SelfSubscribed: true,
	}
}

func interestRecord(set recordSet, index int, now int64, role string) store.Interest {
	id := sessionID(set.name, index)
	return store.Interest{
		SessionID: id,
		MachineID: machineID,
		Dir:       sessionDir(set.name, set.variant),
		Topics:    append(topics(index, role), contracts.LegacyAgentSubject(id)),
		UpdatedAt: now,
	}
}
