// Package window reads, from a head's files alone, the nats-server that Envoy links and whether
// CI runs the fault cases of nats-server's LoadLastSeq fault (nats-io/nats-server#9072)
// on two hooked builds: build (1), the nats-server that the head links, the release that go.mod
// requires or the cut that its replace names, judged as a fixed build, and build (2), the same
// server without the fix, on which the declarations of harm apply. Both
// packages/envoy/scripts/forced-order.sh, through cmd/plan, and the head judge (Head.Judge) read
// the window here, so the script and the judge cannot read it two ways, and neither reads anything
// but the repository's files and the linked module's server/const.go, so each decides at any
// prefix with no build.
//
// The window is open at a head where the replace names a cut whose record says that it carries
// the fix's member, or where the release Envoy links is at or above the first fixed release that
// the shipped-fix record of its own line names (asks.Ask.FirstFixed), whatever a cut's record
// says, until the hub rule's General or Minimum is set (Head.Plan). Outside it the fault cases run
// on one build and no build value is set.
//
// forced-order.sh hands each run of the fault cases its build through the environment: EnvBuild
// is BuildLinked or BuildWithoutFix inside the window and unset outside it, EnvNATSVersion the
// version the build runs, and build (2)'s identity, by its kind (WithoutFix), in EnvPatchSHA256,
// EnvModuleSum and EnvReverted.
//
// CI runs each fault case one trial a target, on each build, and the census of each build (Census)
// holds those targets to every trial of each case once, and each case's planted controls to the
// harm the case names for them. A target of build (2) is cmd/secondbuild. It refuses root, and at
// every head it fails where its runfiles lack an input of build (2) (Head.SecondBuildInputs) and
// where its build directory is not what the head's plan decides (Head.CheckWithoutFixBuild). It
// then asks no trial where the head's files put it outside the window, and inside it fails where
// the run of its wrapper shows no pass of a test it runs or counts (CheckPassed) and, for a trial's
// target, where that run left no report of exactly the trials it selects, each on that build, its
// planted controls showing the harm they state (CheckReport).
//
// forced-order.sh reads the copy's base release from VERSION in its server/const.go and applies
// one hook set of internal/testnats/testdata/hooked/v<base>/: the stock set at the directory's top,
// or a ported set in a subdirectory named for the change it ports (v2.15.4/loadlastseq-fix/). A set
// whose server.patch hooks lastSeqLocked fits only a copy whose lastSeqLocked is, byte for byte,
// the one its zz_measure_write.go holds between /*lastSeqLocked and lastSeqLocked*/, and any set
// fits only a copy its server.patch applies to with --fuzz=0; a copy that no set fits, or two do,
// is refused, and none runs unhooked. v2.15.4/loadlastseq-fix.patch is the change that upstream's
// ef851475debdb9aebf6add5f7d19ef495331d60a makes to server/filestore.go, at v2.15.4's line
// numbers; that commit's other file, server/filestore_test.go, is left out, since its hunk does
// not apply to v2.15.4 and no build here compiles it.
package window

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/asks"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

// What a head's window and its judge read, each file by its path from the repository's root:
// nats-server's module path, the module file, the directory of cut records (package cuts), and the
// declaration of the packages whose fault cases CI runs on build (1) and on build (2) (Placement).
const (
	NATSServer  = "github.com/nats-io/nats-server/v2"
	ModuleFile  = "go.mod"
	CutRecords  = "packages/envoy/internal/testnats/testdata/hooked/cuts"
	Declaration = "packages/envoy/scripts/lastseqfault.bzl"
)

// The two builds of the window, as EnvBuild names them. The judge treats BuildLinked as a fixed
// build whatever the list of patched builds says, so no declaration applies there, and
// BuildWithoutFix as the release it runs, unlisted, with the declarations applied and no
// regression rule.
const (
	BuildLinked     = "linked"
	BuildWithoutFix = "without-fix"
)

// The environment forced-order.sh gives each run of the fault cases. EnvNATSVersion is the module
// version the build runs: build (1)'s linked version, the replace's version under a replace;
// build (2)'s linked version for ReverseMember, the release it copies for LastRelease, and the
// first fixed release for RevertedRelease. EnvBuild is set only inside the window. EnvPatchSHA256
// is the sha256, in hex, of the member's patch that a ReverseMember build (2) applied in reverse
// (testdata/hooked/v<base>/loadlastseq-fix.patch); EnvModuleSum the h1: module sum, as the Go
// module download gives it, of the release a LastRelease or RevertedRelease build (2) copies; and
// EnvReverted the full hashes of the commits a RevertedRelease build (2) reverts, joined by commas.
// Each is unset on a build that has none.
const (
	EnvNATSVersion = "ENVOY_FORCED_ORDER_NATS_VERSION"
	EnvBuild       = "ENVOY_FORCED_ORDER_BUILD"
	EnvPatchSHA256 = "ENVOY_FORCED_ORDER_PATCH_SHA256"
	EnvModuleSum   = "ENVOY_FORCED_ORDER_MODULE_SUM"
	EnvReverted    = "ENVOY_FORCED_ORDER_REVERTED"
)

// WithoutFix is how the window's build (2), the build without the fix, is made.
type WithoutFix string

const (
	// ReverseMember is the linked cut with the fix member's own diff applied in reverse, for a cut
	// whose record says that it carries the member, on a base below its line's first fixed release.
	ReverseMember WithoutFix = "reverse-member"
	// LastRelease is NATS's release before the first fixed release of the linked release's line,
	// stock, where Envoy links that first fixed release, a later one or a cut on such a base.
	LastRelease WithoutFix = "last-release"
	// RevertedRelease is the first fixed release with the commits that bring the fix reverted,
	// where its line has no release before it.
	RevertedRelease WithoutFix = "reverted-release"
)

// Records are what a head's window and its judge read beside its files: the records of asks
// (asks.Asks), the declarations of harm (asks.Declared) and the hub's rule.
type Records struct {
	Asks     map[string]asks.Ask
	Declared []asks.Declaration
	Hub      natsversion.HubRule
}

// CurrentRecords are this build's records.
func CurrentRecords() Records {
	return Records{Asks: asks.Asks, Declared: asks.Declared, Hub: natsversion.CurrentHubRule()}
}

// A Plan is what a head's files decide of the fault cases' builds. Linked is the module build (1)
// copies, Release the release Envoy links (Head.Release) and Line its major and minor version;
// Cut is the cut the replace names, by its commit's first seven hex digits, "" with no replace,
// and Member its record's statement of the fix's member. FirstFixed is the FirstFixed of Line's
// shipped-fix record, "" where the line has none. Window is whether the window is open, and Why
// says why in words. WithoutFix and WithoutFixModule are how build (2) is made and the module it
// copies, empty outside the window. SourceRead is whether forced-order.sh reads the linked
// module's source against the cut's record, which it does for every cut whose base is below its
// line's first fixed release or whose line has no shipped-fix record, and for none on a fixed base.
type Plan struct {
	Linked           module.Version
	Release, Line    string
	Cut              string
	Member           bool
	FirstFixed       string
	Window           bool
	Why              string
	WithoutFix       WithoutFix
	WithoutFixModule module.Version
	SourceRead       bool
}

// Plan is the plan h's files decide with r's records and hub rule. It refuses records out of
// asks' form, an -RC build as a FirstFixed among them, a hub rule no release may carry
// (natsversion.HubRule.Invalid), a replace that names no cut, and a cut whose record is missing or
// lacks a statement: none of them decides a plan.
func (h Head) Plan(r Records) (Plan, error) {
	if err := asks.Invalid(r.Asks); err != nil {
		return Plan{}, fmt.Errorf("the records of asks are out of their form: %w", err)
	}
	if err := r.Hub.Invalid(); err != nil {
		return Plan{}, fmt.Errorf("the hub's rule is one no release may carry: %w", err)
	}
	p := Plan{Linked: module.Version{Path: NATSServer, Version: h.Require}, Release: h.Release, Line: LineOf(h.Release)}
	p.FirstFixed = firstFixed(r.Asks, p.Line)
	if h.Replace != nil {
		cut, record, err := h.cut()
		if err != nil {
			return Plan{}, err
		}
		p.Linked, p.Cut, p.Member = h.Replace.New, cut, record.Member
	}
	fixedBase := FixedRelease(p.Release, r.Asks) != ""
	p.SourceRead = p.Cut != "" && !fixedBase
	below := fmt.Sprintf("line %s has no shipped-fix record", p.Line)
	if p.FirstFixed != "" {
		below = fmt.Sprintf("below %s, line %s's first fixed release", p.FirstFixed, p.Line)
	}
	switch {
	case r.Hub.General:
		p.Why = "the hub rule's general value is set, which ends the window whatever the records say"
	case r.Hub.Minimum != "":
		p.Why = fmt.Sprintf("the hub rule's minimum %s is set, which ends the window whatever the records say", r.Hub.Minimum)
	case fixedBase:
		p.Window = true
		major, minor, patch, _, _ := natsversion.Parse(p.FirstFixed)
		if patch > 0 {
			p.WithoutFix, p.WithoutFixModule = LastRelease, module.Version{Path: NATSServer, Version: fmt.Sprintf("v%d.%d.%d", major, minor, patch-1)}
		} else {
			p.WithoutFix, p.WithoutFixModule = RevertedRelease, module.Version{Path: NATSServer, Version: "v" + p.FirstFixed}
		}
		p.Why = fmt.Sprintf("Envoy links %s, at or above %s, line %s's first fixed release", p.Release, p.FirstFixed, p.Line)
	case p.Cut != "" && p.Member:
		p.Window = true
		p.WithoutFix, p.WithoutFixModule = ReverseMember, p.Linked
		p.Why = fmt.Sprintf("the replace names the cut %s, whose record says that it carries the fix's member", p.Cut)
	case p.Cut != "":
		p.Why = fmt.Sprintf("the replace names the cut %s, whose record says that it does not carry the fix's member, on the base %s, %s", p.Cut, p.Release, below)
	default:
		p.Why = fmt.Sprintf("go.mod names the release %s, %s", p.Release, below)
	}
	return p, nil
}

// String is p's printed form, which forced-order.sh reads: one "<key>: <value>" line each, in
// this order, "none" where p has no value:
//
//	window: open or closed
//	why: the words of Why
//	linked: the module build (1) copies, <path>@<version>
//	release: the release Envoy links
//	line: its major and minor version
//	cut: the cut's seven hex digits
//	member: yes or no, the cut record's member statement
//	first-fixed: the line's first fixed release
//	source-read: yes or no
//	without-fix: reverse-member, last-release or reverted-release
//	without-fix-module: the module build (2) copies, <path>@<version>
func (p Plan) String() string {
	value := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}
	mod := func(m module.Version) string {
		if m.Path == "" {
			return "none"
		}
		return m.String()
	}
	window, member := "closed", "none"
	if p.Window {
		window = "open"
	}
	if p.Cut != "" {
		member = yesNo(p.Member)
	}
	return fmt.Sprintf("window: %s\nwhy: %s\nlinked: %s\nrelease: %s\nline: %s\ncut: %s\nmember: %s\nfirst-fixed: %s\nsource-read: %s\nwithout-fix: %s\nwithout-fix-module: %s\n",
		window, p.Why, mod(p.Linked), value(p.Release), value(p.Line), value(p.Cut), member, value(p.FirstFixed), yesNo(p.SourceRead), value(string(p.WithoutFix)), mod(p.WithoutFixModule))
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// RefuseWithoutFix is why m may not run as p's build (2), or nil for p's own: outside the window
// no build (2) runs, and inside it a pre-release is never a build without the fix, nor is a
// release at or above the line's first fixed release but the reverted first fixed release of a
// line with none before it, nor any module but the one p copies.
func (p Plan) RefuseWithoutFix(m module.Version) error {
	switch {
	case !p.Window:
		return fmt.Errorf("%s: the head is outside the two-build window (%s), so no build without the fix runs", m, p.Why)
	case m == p.WithoutFixModule:
		return nil
	case m.Path == NATSServer && semver.Prerelease(m.Version) != "":
		return fmt.Errorf("%s is a pre-release, which is never a build without the fix", m)
	case m.Path == NATSServer && p.FirstFixed != "" && LineOf(strings.TrimPrefix(m.Version, "v")) == p.Line && atOrAbove(strings.TrimPrefix(m.Version, "v"), p.FirstFixed):
		return fmt.Errorf("%s is at or above %s, line %s's first fixed release, so it carries the fix", m, p.FirstFixed, p.Line)
	}
	return fmt.Errorf("%s is not the plan's build without the fix, %s (%s)", m, p.WithoutFixModule, p.WithoutFix)
}

// LineOf is release's release line, its major and minor version, such as "2.15".
func LineOf(release string) string {
	return strings.TrimPrefix(semver.MajorMinor("v"+release), "v")
}

func atOrAbove(release, first string) bool {
	return semver.Compare("v"+release, "v"+first) >= 0
}

// FixedRelease is the first fixed release of release's own line, as records' shipped-fix record of
// that line names it (asks.Ask.FirstFixed), where release is at or above it, and "" where release
// is below it or its line has no such record: a release's fix is judged by its own line's record
// alone, never by another line's or by the release a record's Build names.
func FixedRelease(release string, records map[string]asks.Ask) string {
	first := firstFixed(records, LineOf(release))
	if first == "" || !atOrAbove(release, first) {
		return ""
	}
	return first
}

func firstFixed(records map[string]asks.Ask, line string) string {
	for _, link := range slices.Sorted(maps.Keys(records)) {
		ask := records[link]
		if strings.EqualFold(ask.Answer, asks.AnswerMinimum) && ask.Line == line {
			return ask.FirstFixed
		}
	}
	return ""
}
