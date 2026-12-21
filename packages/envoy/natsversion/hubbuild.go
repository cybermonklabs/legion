package natsversion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// HubBuild is a nats-server build as the INFO its server sends a client names it: the version
// (INFO's version, 2.15.5, or 2.15.4-envoy.1 for a build patched for the hub) and the commit it was
// built from (INFO's git_commit, seven hex digits).
type HubBuild struct {
	Version   string
	GitCommit string
}

// A HubRule is which hub builds carry the fix of nats-server's LoadLastSeq fault, which answers
// "not found" for a block it cannot read, so a write that expects an empty subject can be stored
// over a live one (https://github.com/nats-io/nats-server/issues/9072).
type HubRule struct {
	// Minimum is the first NATS release that carries the fix, "" for none: a build of that
	// version or a later one by semver passes, a prerelease counting as before its release.
	Minimum string
	// Patched are the builds patched for the hub, each as its INFO names it, version and commit
	// both; a patched build marks its own version (2.15.4-envoy.1).
	Patched []HubBuild
	// Refused are the versions of NATS releases whose fault cases show harm, refused whatever
	// Minimum says. They set no rule of their own: an empty Minimum and Patched pass every build.
	Refused []string
	// Hold sets the rule with nothing yet that passes: every hub is refused until a Minimum or a
	// patched build is named, which lifts it, since then the rule passes what they pass.
	Hold bool
}

// hubRule is the hub's rule, set from the release hold or the first fixed build on. While it is
// unset HubRefusal passes every hub and reads nothing.
var hubRule = HubRule{}

// ErrHubNotFixed is what HubRefusal answers, wrapped, for a build the rule does not pass, and
// ErrHubUnread for a build it could not read: no INFO of the connection's server, or no server
// within the wait, which also wraps ErrNotConnected.
var (
	ErrHubNotFixed = errors.New("the hub's nats-server build does not carry the fix of nats-server's LoadLastSeq fault (nats-io/nats-server#9072)")
	ErrHubUnread   = errors.New("the hub's nats-server build cannot be read, so it cannot be checked for the fix of nats-server's LoadLastSeq fault (nats-io/nats-server#9072)")
)

// HubRefusal is the hub's rule's Refusal. A service on the hub asks it at start and after each
// reconnect, through internal/bus HubGate, which reads the build from the INFO the bus kept when
// it dialled the server.
func HubRefusal(ctx context.Context, read func(context.Context) (HubBuild, error)) error {
	return hubRule.Refusal(ctx, read)
}

// CurrentHubRule is the hub's rule this build carries, for a reader that judges or logs by it, such
// as the fault cases' judge (internal/lastseqfault), which fails a harm declared against a patch
// while it is unset, and one against a minimum record unless its Minimum passes that release.
func CurrentHubRule() HubRule {
	return HubRule{Minimum: hubRule.Minimum, Patched: slices.Clone(hubRule.Patched), Refused: slices.Clone(hubRule.Refused), Hold: hubRule.Hold}
}

// Refusal answers nil while r is unset, without calling read, and otherwise reads the build of the
// server the caller is connected to with read and answers nil only for a build r passes. It
// answers ErrHubNotFixed, wrapped, for any other build, every build under the hold among them, and
// ErrHubUnread, wrapped with read's error, for a build read cannot give: a caller turns either into
// not serving.
func (r HubRule) Refusal(ctx context.Context, read func(context.Context) (HubBuild, error)) error {
	if !r.Set() {
		return nil
	}
	build, err := read(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHubUnread, err)
	}
	if r.Passes(build) {
		return nil
	}
	return fmt.Errorf("%w: the hub runs nats-server %q at commit %q, which is neither a release from %q on outside the refused %v nor a listed patched build %v (hold %t)", ErrHubNotFixed, build.Version, build.GitCommit, r.Minimum, r.Refused, r.Patched, r.Hold)
}

// Passes is whether build's version is at or after r.Minimum by semver, a prerelease counting as
// before its release, and is not one r.Refused names, or r.Patched names build, version and commit
// both, exactly. A build whose INFO names no commit is never a patched build, since it cannot be
// told from another build of its version; a version Parse cannot read is at or after no release,
// and a Minimum that is no release passes no version.
func (r HubRule) Passes(build HubBuild) bool {
	if build.GitCommit != "" && slices.Contains(r.Patched, build) {
		return true
	}
	if r.Minimum == "" || slices.ContainsFunc(r.Refused, func(v string) bool {
		return strings.TrimPrefix(v, "v") == strings.TrimPrefix(build.Version, "v")
	}) {
		return false
	}
	major, minor, patch, prerelease, ok := Parse(build.Version)
	minMajor, minMinor, minPatch, minPrerelease, minOK := Parse(r.Minimum)
	if !ok || !minOK || minPrerelease {
		return false
	}
	switch {
	case major != minMajor:
		return major > minMajor
	case minor != minMinor:
		return minor > minMinor
	case patch != minPatch:
		return patch > minPatch
	}
	return !prerelease
}

// Set is whether r checks a hub at all: once it holds the release, names a Minimum or lists a
// patched build. Refused alone sets nothing.
func (r HubRule) Set() bool {
	return r.Hold || r.Minimum != "" || len(r.Patched) > 0
}
