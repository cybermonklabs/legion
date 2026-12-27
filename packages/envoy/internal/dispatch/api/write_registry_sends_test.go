//go:build !race

package api

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func (s *writeGuardGraph) fixtureGuardFindings(root *lockFunction) map[string][]guardDiagnostic {
	reached := s.writeRouteReach([]*lockFunction{root})
	var checked []*lockFunction
	fixtures := s.fixtureFunctions()
	for _, fn := range fixtures {
		lexical := slices.ContainsFunc(fixtures, func(parent *lockFunction) bool {
			return reached[parent] && parent.body.Pos() <= fn.body.Pos() && fn.body.End() <= parent.body.End()
		})
		if reached[fn] || lexical {
			checked = append(checked, fn)
		}
	}
	return map[string][]guardDiagnostic{
		"entry":  s.oneWayIn(checked, reached, nil),
		"rework": s.attemptRework([]*lockFunction{root}, nil),
	}
}

func fixtureTransferReasons(uses []rawUse) map[rawUseKey]rawUseReason {
	reasons := map[rawUseKey]rawUseReason{}
	for _, use := range uses {
		if use.direct || use.forbidden {
			continue
		}
		row := reasons[use.key]
		row.count++
		row.reason = "This fixture lists the exact transfer, not SQL or other effects."
		reasons[use.key] = row
	}
	return reasons
}

func TestRegistrySendsKeepTheirSenderAndSQL(t *testing.T) {
	t.Parallel()
	runRegistryFixtureCatchers(t, newWriteGuardGraph(t))
}

func TestRegistryRecordedControlsRemainRecorded(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	for _, name := range []string{
		"RegistryClassedWrites", "RegistryMixedClassedCaller", "RegistryRecordedCallback", "RegistryRecordedTupleCallback",
		"RegistryCommaOKRecorded", "RegistryRecordedLateCallback", "RegistryDirectBothWays", "RegistryRecordedCopy", "RegistryRecordedBeginStep",
		"RegistryMixedBeginRecorded", "RegistryLimitedEscape", "RegistryRecordedDrain", "RegistryRecordedFill", "RegistryRecordedQueuedTake",
	} {
		t.Run(name, func(t *testing.T) {
			root := s.named["writeguards."+name]
			if root == nil {
				t.Fatal("missing fixture " + name)
			}
			for guard, findings := range s.fixtureGuardFindings(root) {
				for _, d := range findings {
					t.Errorf("%s refused recorded %s at %s: %s", guard, name, d.fn.site, d.why)
				}
			}
		})
	}
}

func TestHelperFilledBatchesRemainUnknown(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	for _, name := range []string{"DirectHelperWriteInTransaction", "DirectHelperWriteBesideRead", "RegistryHelperWriteInTransaction", "RegistryHelperWriteBesideRead"} {
		root := s.named["writeguards."+name]
		if root == nil {
			t.Fatal("missing fixture " + name)
		}
		for guard, findings := range s.fixtureGuardFindings(root) {
			if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
				return d.fn == root && strings.Contains(d.why, "SQL whose class cannot be determined")
			}) {
				t.Errorf("%s treated %s's visible bookends as complete contents", guard, name)
			}
		}
	}
}

func TestRegistrySQLIsJudgedWithoutTransferPermission(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	for _, name := range []string{"RegistryEmbeddedWrite", "RegistryUnknownSQL", "RegistryRecursiveSQL", "RegistryRawDrain", "RegistryRawFill"} {
		root := s.named["writeguards."+name]
		if root == nil {
			t.Fatal("missing fixture " + name)
		}
		reached := s.writeRouteReach([]*lockFunction{root})
		var own []rawUse
		for _, use := range s.rawUses(func(source moduleSource) bool { return source.importPath == guardFixtures }) {
			if s.rawUseReached(use, reached) {
				own = append(own, use)
			}
		}
		reasons := fixtureTransferReasons(own)
		var transfers []rawUse
		for _, use := range own {
			if _, listed := reasons[use.key]; listed {
				transfers = append(transfers, use)
			}
		}
		if got := s.rawEntryAudit(transfers, reached, reasons); len(got) != 0 {
			s.report(t, got)
		}
		if got := s.rawRetryAudit(transfers, reached, reasons); len(got) != 0 {
			s.report(t, got)
		}
		for guard, findings := range s.fixtureGuardFindings(root) {
			if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
				return d.fn == root && (strings.Contains(d.why, "raw write") || strings.Contains(d.why, "write on a separate pool"))
			}) {
				t.Errorf("%s did not judge %s's writing or unknown registry SQL independently of audit reasons", guard, name)
			}
		}
	}
}

func TestRawReadAndLockControlsKeepTheirClasses(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	for _, name := range []string{"RegistryRawLock", "DirectUnaliasedReadBatch", "RegistryUnaliasedReadBatch"} {
		root := s.named["writeguards."+name]
		for guard, findings := range s.fixtureGuardFindings(root) {
			for _, d := range findings {
				t.Errorf("%s refused raw read/lock %s at %s: %s", guard, name, d.fn.site, d.why)
			}
		}
	}
	root := s.named["writeguards.RegistryRecordedNotify"]
	findings := s.fixtureGuardFindings(root)
	if len(findings["entry"]) != 0 {
		s.report(t, findings["entry"])
	}
	if !slices.ContainsFunc(findings["rework"], func(d guardDiagnostic) bool {
		return d.fn == root && strings.Contains(d.why, "NOTIFY to another process")
	}) {
		t.Error("recorded registry read with NOTIFY gained retry permission")
	}
}

func TestRegistryBackgroundSendNeedsItsSourceReason(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	root := s.named["writeguards.RegistryBackgroundRaw"]
	helper := s.named["writeguards.registryBackgroundSend"]
	checked := []*lockFunction{root, helper}
	finds := func(d guardDiagnostic) bool {
		return (d.fn == root || d.fn == helper) && strings.Contains(d.why, "raw write")
	}
	if !slices.ContainsFunc(s.oneWayIn(checked, nil, nil), finds) {
		t.Fatal("missed background raw registry write")
	}
	const reason = "The background fixture uses its own named connection."
	reasons := map[guardSite]string{root.guardSite(): reason}
	if slices.ContainsFunc(s.oneWayIn(checked, nil, reasons), finds) {
		t.Error("ignored background source reason")
	}
	reasons[root.guardSite()] = " "
	if !slices.ContainsFunc(s.oneWayIn(checked, nil, reasons), finds) {
		t.Error("blank background reason passed")
	}
	reasons[root.guardSite()] = reason
	if !slices.ContainsFunc(s.oneWayIn(checked, s.writeRouteReach([]*lockFunction{root}), reasons), finds) {
		t.Error("handler gained a background exception")
	}
}

func TestSharedSQLStillFindsTheReachedCaller(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	for _, row := range []struct{ relay, reached string }{{"sharedSQLOnRaw", "ReachedSharedSQL"}, {"sharedSQLThroughRegistry", "ReachedSharedRegistrySQL"}} {
		relay := s.named["writeguards."+row.relay]
		root := s.named["writeguards."+row.reached]
		param := relay.sig.Params().At(2)
		for _, reverse := range []bool{false, true} {
			graph := *s
			graph.incoming = maps.Clone(s.incoming)
			graph.incoming[param] = slices.Clone(s.incoming[param])
			if reverse {
				slices.Reverse(graph.incoming[param])
			}
			got := graph.attemptRework([]*lockFunction{root}, nil)
			if !slices.ContainsFunc(got, func(d guardDiagnostic) bool {
				return strings.Contains(d.why, "shared-variable") && (d.fn == root || d.fn == relay)
			}) {
				t.Errorf("lost %s's ordinary SQL finding with reverse=%t", row.reached, reverse)
			}
		}
	}
}

func TestRawUseReasonsNeverAuthorizeOrdinarySends(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	root := s.named["writeguards.RegistryCallerOfOwnedWrite"]
	helper := s.named["writeguards.registryOwnedWrite"]
	reached := s.writeRouteReach([]*lockFunction{root})
	uses := s.rawUses(func(source moduleSource) bool { return source.importPath == guardFixtures })
	var own []rawUse
	reasons := map[rawUseKey]rawUseReason{}
	for _, use := range uses {
		if use.key.function == rawAuditFunction(root.object) {
			own = append(own, use)
			row := reasons[use.key]
			row.count++
			row.reason = "The listed transfer alone is approved."
			reasons[use.key] = row
		}
	}
	if len(reasons) == 0 {
		t.Fatal("listed caller has no concrete transfer")
	}
	if findings := s.rawEntryAudit(own, reached, reasons); len(findings) != 0 {
		s.report(t, findings)
	}
	if findings := s.rawRetryAudit(own, reached, reasons); len(findings) != 0 {
		s.report(t, findings)
	}
	for guard, got := range map[string][]guardDiagnostic{"entry": s.oneWayIn([]*lockFunction{helper}, reached, nil), "rework": s.attemptRework([]*lockFunction{root}, nil)} {
		if !slices.ContainsFunc(got, func(d guardDiagnostic) bool { return strings.Contains(d.why, "registry-owned-write") }) {
			t.Errorf("%s lost helper delete after a separately listed transfer", guard)
		}
	}
}

func TestRetryTraceStillReadsStoreEffects(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	graph := *s
	original := s.named["writeguards.ReworkHandler"]
	owned := *original
	for _, pkg := range []string{guardStore, guardRegistry} {
		owned.path = pkg
		graph.calls = maps.Clone(s.calls)
		graph.calls[&owned] = s.calls[original]
		findings := graph.attemptRework([]*lockFunction{&owned}, nil)
		if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool { return d.fn == &owned && strings.Contains(d.why, "HTTP client") }) {
			t.Errorf("R2's boundary hid reached %s HTTP work from R3", pkg)
		}
	}
}

func TestRetryAuditDoesNotUseEntryReasons(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	root := s.named["writeguards.RegistryMapSender"]
	reached := s.writeRouteReach([]*lockFunction{root})
	var own []rawUse
	entry := map[rawUseKey]rawUseReason{}
	for _, use := range s.rawUses(func(source moduleSource) bool { return source.importPath == guardFixtures }) {
		if use.key.function == rawAuditFunction(root.object) {
			own = append(own, use)
			row := entry[use.key]
			row.count++
			row.reason = "The fixture's R2 transfer reason."
			entry[use.key] = row
		}
	}
	if len(own) == 0 {
		t.Fatal("raw map fixture contains no audited use")
	}
	if got := s.rawEntryAudit(own, reached, entry); len(got) != 0 {
		s.report(t, got)
	}
	if got := s.rawRetryAudit(own, reached, nil); len(got) == 0 {
		t.Error("R2 transfer reason supplied missing R3 permission")
	}
	if got := s.rawEntryAudit(own, reached, nil); len(got) == 0 {
		t.Error("R3 reasons supplied missing R2 permission")
	}
	if got := s.rawRetryAudit(own, nil, entry); len(got) == 0 {
		t.Error("unreached retry reason was not stale")
	}
}
