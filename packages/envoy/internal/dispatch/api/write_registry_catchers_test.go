//go:build !race

package api

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

type registryFixtureCatcher struct {
	name, r2Owner, r2Effect, r3Owner, r3Effect string
	retryAudit                                 bool
}

var registryFixtureCatchers = []registryFixtureCatcher{
	{"DirectHelperWriteInTransaction", "DirectHelperWriteInTransaction", "raw write by SendBatch", "DirectHelperWriteInTransaction", "write on a separate pool", false},
	{"DirectHelperWriteBesideRead", "DirectHelperWriteBesideRead", "raw write by SendBatch", "DirectHelperWriteBesideRead", "write on a separate pool", false},
	{"RegistryHelperWriteInTransaction", "RegistryHelperWriteInTransaction", "raw write by SendBatch", "RegistryHelperWriteInTransaction", "write on a separate pool", false},
	{"RegistryHelperWriteBesideRead", "RegistryHelperWriteBesideRead", "raw write by SendBatch", "RegistryHelperWriteBesideRead", "write on a separate pool", false},
	{"RegistryEmbeddedWrite", "RegistryEmbeddedWrite", "raw write by Exec", "RegistryEmbeddedWrite", "write on a separate pool", false},
	{"RegistryUnknownSQL", "RegistryUnknownSQL", "raw write by Exec", "RegistryUnknownSQL", "write on a separate pool", false},
	{"RegistryMixedRawCaller", "registrySharedSend", "raw write by Send", "registrySharedSend", "write on a separate pool", false},
	{"RegistryReturnedRaw", "RegistryReturnedRaw", "raw write by Exec", "RegistryReturnedRaw", "write on a separate pool", false},
	{"RegistryAssertedRaw", "RegistryAssertedRaw", "raw write by SendBatch", "RegistryAssertedRaw", "write on a separate pool", false},
	{"RegistryUnresolvedSender", "RegistryUnresolvedSender", "raw write by SendBatch", "RegistryUnresolvedSender", "write on a separate pool", false},
	{"RegistryStoredSQL", "RegistryStoredSQL", "raw write by SendBatch", "RegistryStoredSQL", "write on a separate pool", false},
	{"DirectInterfaceHelperWrite", "DirectInterfaceHelperWrite", "raw write by SendBatch", "DirectInterfaceHelperWrite", "write on a separate pool", false},
	{"RegistryRecursiveSQL", "RegistryRecursiveSQL", "raw write by Exec", "RegistryRecursiveSQL", "write on a separate pool", false},
	{"RegistryInterfaceResult", "RegistryInterfaceResult", "raw write by SendBatch", "RegistryInterfaceResult", "write on a separate pool", false},
	{"RegistryNamedResult", "RegistryNamedResult", "raw write by SendBatch", "RegistryNamedResult", "write on a separate pool", false},
	{"RegistryEmbeddedPointerStore", "RegistryEmbeddedPointerStore", "raw write by SendBatch", "RegistryEmbeddedPointerStore", "write on a separate pool", false},
	{"RegistryFieldElementStore", "RegistryFieldElementStore", "raw write by SendBatch", "RegistryFieldElementStore", "write on a separate pool", false},
	{"RegistryAliasedElementStore", "RegistryAliasedElementStore", "raw write by SendBatch", "RegistryAliasedElementStore", "write on a separate pool", false},
	{"RegistryReceiverElementStore", "RegistryReceiverElementStore", "raw write by SendBatch", "RegistryReceiverElementStore", "write on a separate pool", false},
	{"RegistryFieldPointerStore", "RegistryFieldPointerStore", "raw write by SendBatch", "RegistryFieldPointerStore", "write on a separate pool", false},
	{"DirectCopiedBatch", "DirectCopiedBatch", "raw write by SendBatch", "DirectCopiedBatch", "write on a separate pool", false},
	{"RegistryStoredBatch", "RegistryStoredBatch", "raw write by SendBatch", "RegistryStoredBatch", "write on a separate pool", false},
	{"RegistryCallStoredBatch", "RegistryCallStoredBatch", "raw write by SendBatch", "RegistryCallStoredBatch", "write on a separate pool", false},
	{"RegistryAppendedBatch", "RegistryAppendedBatch", "raw write by SendBatch", "RegistryAppendedBatch", "write on a separate pool", false},
	{"RegistryClosureStoredBatch", "RegistryClosureStoredBatch", "raw write by SendBatch", "RegistryClosureStoredBatch", "write on a separate pool", false},
	{"RegistryCommaOKRaw", "RegistryCommaOKRaw", "raw write by SendBatch", "RegistryCommaOKRaw", "write on a separate pool", false},
	{"RegistryAssignedQueries", "RegistryAssignedQueries", "raw write by SendBatch", "RegistryAssignedQueries", "write on a separate pool", false},
	{"RegistryReassignedSQL", "RegistryReassignedSQL", "raw write by SendBatch", "RegistryReassignedSQL", "write on a separate pool", false},
	{"RegistryAliasedRangeSQL", "RegistryAliasedRangeSQL", "raw write by SendBatch", "RegistryAliasedRangeSQL", "write on a separate pool", false},
	{"DirectAliasedRangeSQL", "DirectAliasedRangeSQL", "raw write by Exec", "DirectAliasedRangeSQL", "write on a separate pool", false},
	{"RegistryVariadicBatch", "RegistryVariadicBatch", "raw write by SendBatch", "RegistryVariadicBatch", "write on a separate pool", false},
	{"RegistryAliasedMapSQL", "RegistryAliasedMapSQL", "raw write by SendBatch", "RegistryAliasedMapSQL", "write on a separate pool", false},
	{"RegistryLateBatchMutation", "RegistryLateBatchMutation", "raw write by SendBatch", "RegistryLateBatchMutation", "write on a separate pool", false},
	{"RegistryChannelRangeSQL", "RegistryChannelRangeSQL", "raw write by SendBatch", "RegistryChannelRangeSQL", "write on a separate pool", false},
	{"RegistryPartlyKnownBatch", "RegistryPartlyKnownBatch", "raw write by SendBatch", "RegistryPartlyKnownBatch", "write on a separate pool", false},
	{"RegistryRawCopy", "registrySharedCopy", "raw write by CopyFrom", "registrySharedCopy", "CopyFrom on a separate pool", false},
	{"RegistryIndexedSender", "RegistryIndexedSender", "stored into a slice literal", "RegistryIndexedSender", "opaque raw boundary", true},
	{"RegistryMapSender", "RegistryMapSender", "stored into a map literal", "RegistryMapSender", "opaque raw boundary", true},
	{"RegistryReassignedMapSender", "RegistryReassignedMapSender", "stored into a map literal", "RegistryReassignedMapSender", "opaque raw boundary", true},
	{"RegistryReassignedReceiveSender", "RegistryReassignedReceiveSender", "sent on a channel", "RegistryReassignedReceiveSender", "opaque raw boundary", true},
	{"RegistryReassignedRangeSender", "RegistryReassignedRangeSender", "stored into a slice literal", "RegistryReassignedRangeSender", "opaque raw boundary", true},
	{"RegistryPointerSender", "RegistryPointerSender", "stored through a pointer", "RegistryPointerSender", "opaque raw boundary", true},
	{"RegistryChannelRangeSender", "RegistryChannelRangeSender", "sent on a channel", "RegistryChannelRangeSender", "opaque raw boundary", true},
	{"RegistryGenericMapSender", "RegistryGenericMapSender", "used as a map key", "RegistryGenericMapSender", "opaque raw boundary", true},
	{"RegistryIteratorRangeSender", "RegistryIteratorRangeSender", "passed to yield", "RegistryIteratorRangeSender", "opaque raw boundary", true},
	{"RegistryMixedBeginRaw", "registryMixedBegin", "raw transaction opened by", "registryMixedBegin", "a write handler begins a raw transaction", false},
	{"RegistryRawTupleCallback", "RegistryRawTupleCallback", "raw transaction opened by", "RegistryRawTupleCallback", "unclassified or direct raw operation", true},
	{"RegistryRawLateCallback", "RegistryRawLateCallback", "raw transaction opened by", "RegistryRawLateCallback", "unclassified or direct raw operation", true},
	{"RegistryRawBothWays", "RegistryRawBothWays", "raw transaction opened by", "RegistryRawBothWays", "unclassified or direct raw operation", true},
	{"RegistryRawBeginCaller", "registryRawBeginCallback", "raw transaction opened by", "registryRawBeginCallback", "unclassified or direct raw operation", true},
	{"RegistryRawBeginStep", "RegistryRawBeginStep", "passed to step", "", "", false},
	{"RegistryUnresolvedBegin", "RegistryUnresolvedBegin", "raw transaction opened by", "", "", false},
}

func runRegistryFixtureCatchers(t *testing.T, s *writeGuardGraph) {
	t.Helper()
	uses := s.rawUses(func(source moduleSource) bool { return source.importPath == guardFixtures })
	for _, row := range registryFixtureCatchers {
		t.Run(row.name, func(t *testing.T) {
			root := s.named["writeguards."+row.name]
			if root == nil {
				t.Fatal("missing fixture " + row.name)
			}
			reached := s.writeRouteReach([]*lockFunction{root})
			ordinary := s.fixtureGuardFindings(root)
			requireRegistryCatcher(t, s, ordinary["entry"], row.r2Owner, row.r2Effect, nil)
			if row.r3Owner == "" {
				if len(ordinary["rework"]) != 0 {
					s.report(t, ordinary["rework"])
				}
				return
			}
			if !row.retryAudit {
				requireRegistryCatcher(t, s, ordinary["rework"], row.r3Owner, row.r3Effect, nil)
				return
			}
			var selected []rawUse
			for _, use := range uses {
				owner := s.rawUseOwner(use)
				if owner.site != "writeguards."+row.r3Owner {
					continue
				}
				if row.r3Effect == "opaque raw boundary" && use.retryBoundary != "" || row.r3Effect != "opaque raw boundary" && use.direct && use.key.class == "begin" {
					selected = append(selected, use)
				}
			}
			if len(selected) == 0 {
				t.Fatal("named retry-audit use missing at " + row.r3Owner)
			}
			reasons := map[rawUseKey]rawUseReason{}
			for _, use := range selected {
				reason := reasons[use.key]
				reason.count++
				reason.reason = "Matching reason must not clear the handler's opaque boundary or direct begin."
				reasons[use.key] = reason
			}
			findings := s.rawRetryAudit(selected, reached, reasons)
			requireRegistryCatcher(t, s, findings, row.r3Owner, row.r3Effect, selected)
		})
	}
}

func requireRegistryCatcher(t *testing.T, s *writeGuardGraph, findings []guardDiagnostic, owner, effect string, uses []rawUse) {
	t.Helper()
	if slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
		if d.fn.site != "writeguards."+owner || !strings.Contains(d.why, effect) {
			return false
		}
		if len(uses) == 0 {
			return true
		}
		return slices.ContainsFunc(uses, func(use rawUse) bool { return use.at == d.at })
	}) {
		return
	}
	t.Errorf("missing exact catcher %s: %s", owner, effect)
	s.report(t, findings)
}

func TestSharedRegistrySenderNeverHidesItsRawCaller(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	root := s.named["writeguards.RegistryMixedRawCaller"]
	helper := s.named["writeguards.registrySharedSend"]
	for _, reverse := range []bool{false, true} {
		graph := *s
		graph.incoming = maps.Clone(s.incoming)
		for parameter := range helper.sig.Params().Variables() {
			graph.incoming[parameter] = slices.Clone(s.incoming[parameter])
			if reverse {
				slices.Reverse(graph.incoming[parameter])
			}
		}
		for guard, findings := range graph.fixtureGuardFindings(root) {
			if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
				return d.fn == helper && (strings.Contains(d.why, "raw write") || strings.Contains(d.why, "write on a separate pool"))
			}) {
				t.Errorf("%s lost raw shared sender with reverse=%t: %v", guard, reverse, findings)
			}
		}
	}
}
