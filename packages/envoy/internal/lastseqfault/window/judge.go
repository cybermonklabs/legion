package window

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/module"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/cuts"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

// A Rule is one rule of the head judge, as a Finding names it.
type Rule string

// The rules of the head judge (Head.Judge).
const (
	// RuleCutUnrecorded: the replace names a cut with no record, or names no cut at all.
	RuleCutUnrecorded Rule = "cut-unrecorded"
	// RuleCutRecordIncomplete: the cut's record lacks a statement, or holds another line.
	RuleCutRecordIncomplete Rule = "cut-record-incomplete"
	// RuleBaseWithoutShippedFix: the cut's record says that its base carries the fix while the
	// cut's line has no shipped-fix record.
	RuleBaseWithoutShippedFix Rule = "base-without-shipped-fix"
	// RuleBaseDisagrees: the cut's base statement disagrees with its VERSION compared with its
	// line's FirstFixed.
	RuleBaseDisagrees Rule = "base-disagrees"
	// RuleRecordsInvalid: the records of asks are out of their form (asks.Invalid), an -RC build
	// as a FirstFixed among them.
	RuleRecordsInvalid Rule = "records-invalid"
	// RuleHubRuleInvalid: the hub rule is one no release may carry (natsversion.HubRule.Invalid), a
	// minimum that is no release among them, so no plan of the head is made.
	RuleHubRuleInvalid Rule = "hub-rule-invalid"
	// RuleReplaceElsewhere: go.work or a used module's go.mod names a nats-server replace that
	// Envoy's go.mod does not name.
	RuleReplaceElsewhere Rule = "replace-elsewhere"
	// RuleReleaseElsewhere: with no replace in Envoy's go.mod, a used module's go.mod names
	// another nats-server release.
	RuleReleaseElsewhere Rule = "release-elsewhere"
	// RuleVersionedReplace: a file names a nats-server replace with a version on its left side.
	RuleVersionedReplace Rule = "versioned-replace"
	// RuleNoSecondBuild: inside the window, the files declare no second build of a package that
	// holds fault cases.
	RuleNoSecondBuild Rule = "no-second-build"
	// RuleHoldShort: from the first listing of a cut that carries the fix, the hold names fewer
	// services than the answered patch asks' records.
	RuleHoldShort Rule = "hold-short-of-services"
	// RuleServicesShort: from that listing, an answered patch ask's record names fewer services
	// than the rows that declare harm against it.
	RuleServicesShort Rule = "services-short-of-declarations"
)

// A Finding is one rule a head breaks, and the words that say how.
type Finding struct {
	Rule Rule
	Text string
}

// Judge is every rule h breaks, with r's records and hub rule and p's declaration, none where it
// keeps them all.
//
// Of the module files, go.work and the go.mod of each module it uses: a nats-server replace with
// a version on its left side covers that version only, so a raise elsewhere would step past it,
// and is refused in every file; a replace with none links its replacement for the whole
// workspace, so another file may name only Envoy's own; and with no replace in Envoy's go.mod,
// another module may require only the release Envoy's requires, while under Envoy's replace a
// module's require links the replacement whatever it says.
//
// Of the cut the replace names: it has a record, which makes both statements; a base statement of
// yes stands only with a shipped-fix record of the cut's line, and where that record exists the
// statement agrees with the cut's VERSION compared with its FirstFixed. The line is the cut's
// VERSION's, never the require's, and each comparison reads that line's record alone.
//
// The hub rule is one a release may carry, since no plan is made on any other. Inside the window
// (Head.Plan), the files declare a second build of every package that holds fault cases.
//
// From the pull request that first lists a cut that carries the fix, until General or the
// minimum is set, which by the files is while the hub rule lists a patched build and sets
// neither (natsversion's tests hold the rule to listing only cuts whose record says that they
// carry the member): the hold names every service an answered patch ask's record names among its
// Services, and each such record names every service whose row declares harm against it. A
// declaration against a decline or a minimum counts for neither, and a row only the listener
// writes holds no service.
func (h Head) Judge(r Records, p Placement) []Finding {
	var found []Finding
	add := func(rule Rule, format string, args ...any) {
		found = append(found, Finding{Rule: rule, Text: fmt.Sprintf(format, args...)})
	}

	envoy := EnvoyModule + "/go.mod"
	for _, f := range h.Files {
		for _, replace := range f.Replaces {
			switch {
			case replace.Old != "":
				add(RuleVersionedReplace, "%s replaces %s %s alone, with %s: a replace with a version on its left side covers that version only, so a raise elsewhere steps past it", f.Path, NATSServer, replace.Old, replaced(replace.New))
			case f.Path != envoy && (h.Replace == nil || replace.New != h.Replace.New):
				add(RuleReplaceElsewhere, "%s replaces %s with %s, which %s does not name", f.Path, NATSServer, replaced(replace.New), envoy)
			}
		}
		if f.Path != envoy && h.Replace == nil && f.Require != "" && f.Require != h.Require {
			add(RuleReleaseElsewhere, "%s requires %s %s, while %s names no replace and requires %s, the release every rule of the window reads", f.Path, NATSServer, f.Require, envoy, h.Require)
		}
	}

	recordsErr := asks.Invalid(r.Asks)
	if recordsErr != nil {
		add(RuleRecordsInvalid, "the records of asks are out of their form: %v", recordsErr)
	}
	if err := r.Hub.Invalid(); err != nil {
		add(RuleHubRuleInvalid, "the hub's rule is one no release may carry: %v", err)
	}
	if h.Replace != nil {
		commit, record, err := h.cut()
		switch {
		case err != nil && (commit == "" || errors.Is(err, fs.ErrNotExist)):
			add(RuleCutUnrecorded, "%v", err)
		case err != nil:
			add(RuleCutRecordIncomplete, "%v", err)
		case recordsErr == nil:
			line := LineOf(h.Release)
			first := firstFixed(r.Asks, line)
			switch {
			case first == "" && record.Base:
				add(RuleBaseWithoutShippedFix, "the record of the cut %s says that its base %s carries the fix, and line %s has no shipped-fix record", commit, h.Release, line)
			case first != "" && record.Base != atOrAbove(h.Release, first):
				where := "below"
				if !record.Base {
					where = "at or above"
				}
				add(RuleBaseDisagrees, "the record of the cut %s says base: %s, and its base %s is %s %s, line %s's first fixed release", commit, yesNo(record.Base), h.Release, where, first, line)
			}
		}
	}

	if plan, err := h.Plan(r); err == nil && plan.Window {
		missing := slices.DeleteFunc(slices.Clone(p.FaultCases), func(pkg string) bool { return slices.Contains(p.SecondBuild, pkg) })
		switch {
		case len(p.SecondBuild) == 0:
			add(RuleNoSecondBuild, "the head is inside the two-build window (%s), and %s declares no second build: SECOND_BUILD_PACKAGES is missing or empty", plan.Why, Declaration)
		case len(missing) > 0:
			add(RuleNoSecondBuild, "the head is inside the two-build window (%s), and %s declares no second build of %v, which FAULT_CASE_PACKAGES names", plan.Why, Declaration, missing)
		}
	}

	if !r.Hub.General && r.Hub.Minimum == "" && len(r.Hub.Patched) > 0 {
		var recorded []natsversion.Service
		for _, link := range slices.Sorted(maps.Keys(r.Asks)) {
			ask := r.Asks[link]
			if !strings.EqualFold(ask.Answer, asks.AnswerPatch) {
				continue
			}
			for _, s := range ask.Services {
				if !slices.Contains(recorded, s) {
					recorded = append(recorded, s)
				}
			}
			var unrecorded []natsversion.Service
			for _, d := range r.Declared {
				s := natsversion.Service(d.Writer)
				if d.Ask == link && s.Known() && !slices.Contains(ask.Services, s) && !slices.Contains(unrecorded, s) {
					unrecorded = append(unrecorded, s)
				}
			}
			if len(unrecorded) > 0 {
				add(RuleServicesShort, "the record %q of an answered patch names the services %v, and not %v, whose rows declare harm against it on build (2)", link, ask.Services, unrecorded)
			}
		}
		unheld := slices.DeleteFunc(recorded, func(s natsversion.Service) bool { return slices.Contains(r.Hub.Hold, s) })
		if len(unheld) > 0 {
			add(RuleHoldShort, "the hub rule lists %v and sets neither General nor the minimum, and its hold %v does not name %v, which the records of answered patches name among their services", r.Hub.Patched, r.Hub.Hold, unheld)
		}
	}
	return found
}

func (h Head) cut() (string, cuts.Record, error) {
	rev, err := module.PseudoVersionRev(h.Replace.New.Version)
	if h.Replace.New.Version == "" || err != nil || len(rev) < 7 {
		return "", cuts.Record{}, fmt.Errorf("%s/go.mod replaces %s with %s, which names no cut: a cut is a module version whose pseudo-version names its commit", EnvoyModule, NATSServer, replaced(h.Replace.New))
	}
	commit := rev[:7]
	record, err := cuts.Read(filepath.Join(h.Root, filepath.FromSlash(CutRecords)), commit)
	return commit, record, err
}

func replaced(m module.Version) string {
	if m.Version == "" {
		return "the directory " + m.Path
	}
	return m.Path + " " + m.Version
}
