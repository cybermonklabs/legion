package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// machineID is the machine every seeded record names; the script runs the listener under the same
// ENVOY_MACHINE_ID. restore-restart's second listener, which serves beside the first, runs as a
// second machine (e2e-refill-b), since one machine's durable is bound by one process at a time.
const machineID = "e2e-refill"

// recordSet is one named set of records: count records, written at variant.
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

// parseSessionID names the set and index of a seeded session id.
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

// sessionDir is the directory a seeded session's records name: its set's, and the variant they
// were written at. The listener keeps a registration's dir on the interest row it writes and serves
// it on GET /v1/interests/, so a poll reads an interest row's variant from it (variantOf). The
// session record names the same directory, so the two buckets agree.
func sessionDir(set string, variant int) string {
	return fmt.Sprintf("/refill/%s/v%d", set, variant)
}

// topics are the topics a seeded session subscribes to besides its own agent subject: the role
// topic for the first session of a set seeded with a role, which makes that session the role's
// holder in every list row (cmd/listener roleNames), and none for any other. A registration names
// no other topic: a poll reads a row's variant from its directory (sessionDir), not from a topic.
func topics(index int, role string) []string {
	out := []string{}
	if role != "" && index == 0 {
		out = append(out, contracts.RoleTopicPrefix+role)
	}
	return out
}

// sessionRecord is the record a registration of the set's index-th session writes, naming its own
// key as every writer's does (session.SessionEntry.SessionID).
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

// Small known-session records use the same inline JSON head as KnownSessions.writeRecord.
func knownRecord(set recordSet, index int, now int64) session.KnownSession {
	return session.KnownSession{
		SessionID: sessionID(set.name, index), Title: sessionTitle(set.name, index, set.variant),
		Capabilities: []string{}, Topics: interestRecord(set, index, now, "").Topics,
		LastSeen: now, PrincipalRecorded: true,
	}
}
