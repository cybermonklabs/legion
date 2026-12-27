//go:build !race

package api

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *writeGuardGraph) rawUses(keep func(moduleSource) bool) []rawUse {
	var uses []rawUse
	for _, source := range s.sources {
		if !keep(source) {
			continue
		}
		uses = append(uses, auditRawFile(source.importPath, source.file, s.info, func(expr ast.Expr) string {
			if text, known := s.text(expr); known {
				return fmt.Sprint(store.ClassOf(text))
			}
			return "unknown"
		}, func(f *types.Func) bool {
			body := s.declared[f.Origin()]
			return body != nil && body.body != nil && rawAuditedPackage(body.path) && !s.testPackages[body.path]
		})...)
	}
	for i := range uses {
		if call := uses[i].retryFunction; call != nil {
			if bodies, unread := s.heldBodies(call.Fun); !unread && len(bodies) != 0 {
				uses[i].retryBoundary = ""
			}
		}
	}
	return slices.DeleteFunc(uses, func(use rawUse) bool {
		call, ok := use.at.(*ast.CallExpr)
		return ok && use.direct && use.key.class == "begin" && s.readOnlyOptions(call)
	})
}

func (s *writeGuardGraph) rawUseOwner(use rawUse) *lockFunction {
	if owner := s.enclosingAt(use.at.Pos()); owner != nil {
		return owner
	}
	for _, source := range s.sources {
		if source.importPath == use.key.pkg && source.file.Pos() <= use.at.Pos() && use.at.End() <= source.file.End() {
			return &lockFunction{path: source.importPath, pkg: source.file.Name.Name, site: use.key.function, source: source}
		}
	}
	panic("raw-use audit lost its source: " + rawUseLabel(use.key))
}

func (s *writeGuardGraph) rawUseReached(use rawUse, reached map[*lockFunction]bool) bool {
	if reached[s.rawUseOwner(use)] {
		return true
	}
	for _, fn := range s.functions {
		if fn.object != nil && fn.path == use.key.pkg && rawAuditFunction(fn.object) == use.key.function && reached[fn] {
			return true
		}
	}
	return false
}

func (s *writeGuardGraph) rawReasonFindings(uses []rawUse, reasons map[rawUseKey]rawUseReason) []guardDiagnostic {
	first := map[rawUseKey]rawUse{}
	for _, use := range uses {
		first[use.key] = use
	}
	var out []guardDiagnostic
	for _, failure := range rawReasonFailures(uses, reasons) {
		use, present := first[failure.key]
		if !present {
			for _, source := range s.sources {
				if source.importPath == failure.key.pkg {
					use = rawUse{key: failure.key, at: source.file.Name}
					break
				}
			}
		}
		if use.at == nil {
			if len(uses) == 0 {
				continue
			}
			use = uses[0]
		}
		out = append(out, guardDiagnostic{s.rawUseOwner(use), use.at, failure.why})
	}
	return out
}

func rawEntryApplies(use rawUse, handler bool) bool {
	return !exemptStore(use.key.pkg) && (rawAuditedPackage(use.key.pkg) || handler)
}

func (s *writeGuardGraph) rawEntryAudit(uses []rawUse, reached map[*lockFunction]bool, reasons map[rawUseKey]rawUseReason) []guardDiagnostic {
	out := s.rawReasonFindings(uses, reasons)
	for _, use := range uses {
		owner := s.rawUseOwner(use)
		switch {
		case use.forbidden:
			out = append(out, guardDiagnostic{owner, use.at, "unclassified or embedded raw handle: " + rawUseLabel(use.key)})
		case use.direct && s.rawUseReached(use, reached):
			out = append(out, guardDiagnostic{owner, use.at, "a write handler reaches a direct raw send: " + rawUseLabel(use.key)})
		case use.direct:
			background := reasons[use.key].background
			if background == readOnlyCommand {
				if !s.auditReadOnlyCommand(use) {
					out = append(out, guardDiagnostic{owner, use.at, "read-only command contract is not proved: " + rawUseLabel(use.key)})
				}
				continue
			}
			if resource, proved, cause := s.rawSourceDetails(use.receiver); !proved || resource != background {
				if proved {
					cause = "proved resource " + resource + ", expected " + background
				}
				out = append(out, guardDiagnostic{owner, use.at, "raw send needs its proven store-named background source: " + rawUseLabel(use.key) + ": " + cause})
			}
		}
	}
	return out
}

func (s *writeGuardGraph) rawRetryAudit(uses []rawUse, reached map[*lockFunction]bool, reasons map[rawUseKey]rawUseReason) []guardDiagnostic {
	var overlap []rawUse
	for _, use := range uses {
		if s.rawUseReached(use, reached) {
			overlap = append(overlap, use)
		}
	}
	out := s.rawReasonFindings(overlap, reasons)
	for _, use := range overlap {
		owner := s.rawUseOwner(use)
		if use.retryBoundary != "" {
			out = append(out, guardDiagnostic{owner, use.at, "a write handler reaches an opaque raw boundary: " + use.retryBoundary + ": " + rawUseLabel(use.key)})
		}
		if use.forbidden || use.direct {
			out = append(out, guardDiagnostic{owner, use.at, "a write handler reaches an unclassified or direct raw operation: " + rawUseLabel(use.key)})
		}
	}
	return out
}

func TestRawUseAuditNeedsExactIndependentReasons(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	reached := s.writeRouteReach(writeRouteRoots(t, s))
	all := s.rawUses(func(source moduleSource) bool {
		return s.linked[source.importPath] && !s.testPackages[source.importPath] && source.importPath != guardFixtures
	})
	slices.SortFunc(all, func(a, b rawUse) int { return strings.Compare(rawUseLabel(a.key), rawUseLabel(b.key)) })
	var enforced, retry []rawUse
	for _, use := range all {
		handler := s.rawUseReached(use, reached)
		scope := rawAuditedPackage(use.key.pkg)
		fmt.Printf("RAWUSE\t%s\t%s\tscope=%t\thandler=%t\n", rawUseLabel(use.key), s.line(s.rawUseOwner(use).source, use.at), scope, handler)
		if rawEntryApplies(use, handler) {
			enforced = append(enforced, use)
		}
		if !exemptStore(use.key.pkg) {
			retry = append(retry, use)
		}
	}
	if len(enforced) == 0 {
		t.Fatal("raw-use audit reads no enforced server use")
	}
	s.report(t, s.rawEntryAudit(enforced, reached, rawUseReasons))
	s.report(t, s.rawRetryAudit(retry, reached, rawUseRetryReasons))
	t.Logf("raw-source proof maximum steps=%d limit=%d", s.sourceChecks.max.Load(), rawSourceStepLimit)
}
