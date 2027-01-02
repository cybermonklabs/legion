package natsversion

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// HubBuild is a nats-server build as the INFO its server sends a client names it: the version
// (INFO's version, such as 2.15.5) and the commit it was built from (INFO's git_commit, seven hex
// digits).
type HubBuild struct {
	Version   string
	GitCommit string
}

// A HubBuildMark names the fixes, its members, that one patched build carries beyond the
// LoadLastSeq fix, such as fix-closed-client-teardown. Images are the digests of the container images
// that hold this build, each as sha256:<64 lowercase hex digits>: a deploy names an image, and knows
// no build before a server of that image runs.
type HubBuildMark struct {
	Build   HubBuild
	Members []string
	Images  []string
}

// MemberGlobalAccount marks a build that starts with a file whose accounts block names $G. NATS's own
// releases refuse such a file.
const MemberGlobalAccount = "global-account-in-accounts"

// FirstTagWithGlobalAccount is the first tag of our own images whose build carries MemberGlobalAccount.
// Such a tag is <version>-legion.<n> or <version>-legion.<n>.<m>, and one without <m> counts as <m> 0.
// Each later one carries the member too, so a repaired image needs no entry in a list here before a hub
// can run it.
const FirstTagWithGlobalAccount = "2.15.4-legion.5"

// A HubRule is which hub builds carry the fix of nats-server's LoadLastSeq fault, which answers
// "not found" for a block it cannot read, so a write that expects an empty subject can be stored
// over a live one (https://github.com/nats-io/nats-server/issues/9072), and, through its Marks,
// which other fixes each patched build carries.
type HubRule struct {
	// Minimum is the first NATS release that carries the fix, "" for none: a build of that
	// version or a later one by semver passes, a prerelease counting as before its release.
	Minimum string
	// Patched are the builds patched for the hub, each as its INFO names it, version and commit
	// both, since a patched build's version need not differ from a release's. A listed build passes
	// every service the rule checks, and the list alone has the rule check no service: General or
	// Hold says which it checks before Minimum is set.
	Patched []HubBuild
	Marks   []HubBuildMark
	// Refused are the versions of NATS releases whose fault cases show harm, refused whatever
	// Minimum says. They set no rule of their own.
	Refused []string
	// General has Patched check every service, ahead of Minimum: each then passes only a listed
	// patched build until Minimum is set. It rests on a patched build (Invalid).
	General bool
	// Hold has Patched check the services it names, ahead of Minimum: until Minimum is set each
	// passes only a listed patched build, and a service neither Hold nor General names is not
	// checked. Once Minimum is set every service is checked and passes a release from Minimum too.
	// A hold rests on a patched build, and names catch-up and fan-out together (Invalid).
	Hold []Service
}

// A Service is one of the services that serve on the hub only behind its check.
type Service string

// The services on the hub, as a rule's Hold and the gate of each name them.
const (
	ServiceCatchUp     Service = "catch-up"
	ServiceFanOut      Service = "fan-out"
	ServiceRoleService Service = "role-service"
)

// Known is whether s is one of the services on the hub.
func (s Service) Known() bool {
	return s == ServiceCatchUp || s == ServiceFanOut || s == ServiceRoleService
}

var (
	notificationLogServersBuild     = HubBuild{Version: "2.15.4", GitCommit: "7018043"}
	nextNotificationLogServersBuild = HubBuild{Version: "2.15.4", GitCommit: "ef3146f"}
	mailboxServersBuild             = HubBuild{Version: "2.15.4", GitCommit: "4eafb22"}
	nextMailboxServersBuild         = HubBuild{Version: "2.15.4", GitCommit: "c9a39b0"}
)

// hubRule is the hub's rule, set from the first patched build or Minimum on. While it does not
// check a service (SetFor), HubRefusal passes every hub of that service and reads nothing. A test
// of this package holds it to Invalid.
var hubRule = HubRule{
	Patched: []HubBuild{notificationLogServersBuild, nextNotificationLogServersBuild, mailboxServersBuild, nextMailboxServersBuild},
	Marks: []HubBuildMark{
		{Build: notificationLogServersBuild, Members: []string{"fix-numbered-old-block-get"}},
		{Build: nextNotificationLogServersBuild, Members: []string{"fix-numbered-old-block-get"}},
		{Build: mailboxServersBuild, Members: []string{"fix-numbered-old-block-get"}},
		{Build: nextMailboxServersBuild, Members: []string{"fix-numbered-old-block-get", "newest-number-in-memory"}},
	},
}

var (
	imageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	legionTag   = regexp.MustCompile(`:([0-9]+)\.([0-9]+)\.([0-9]+)-legion\.([0-9]+)(?:\.([0-9]+))?$`)
)

// ErrHubNotFixed is what HubRefusal answers, wrapped, for a build the rule does not pass, and
// ErrHubUnread for a build it could not read: no INFO of the connection's server, or no server
// within the wait, which also wraps ErrNotConnected.
var (
	ErrHubNotFixed = errors.New("the hub's nats-server build does not carry the fix of nats-server's LoadLastSeq fault (nats-io/nats-server#9072)")
	ErrHubUnread   = errors.New("the hub's nats-server build cannot be read, so it cannot be checked for the fix of nats-server's LoadLastSeq fault (nats-io/nats-server#9072)")
)

// HubRefusal is the hub's rule's Refusal for service. A service on the hub asks it at start and
// after each reconnect, through internal/bus HubGate, which reads the build from the INFO the bus
// kept when it dialled the server.
func HubRefusal(ctx context.Context, service Service, read func(context.Context) (HubBuild, error)) error {
	return hubRule.Refusal(ctx, service, read)
}

// CurrentHubRule is the hub's rule this build carries, for a reader that judges or logs by it, such
// as the fault cases' judge (internal/lastseqfault), which fails a harm declared against a patch in
// a row a service writes unless the rule holds that service on a listed patched build, and one
// against a minimum record unless its Minimum passes that release.
func CurrentHubRule() HubRule {
	return hubRule.clone()
}

func (r HubRule) clone() HubRule {
	copy := r
	copy.Patched = slices.Clone(r.Patched)
	copy.Marks = slices.Clone(r.Marks)
	for i := range copy.Marks {
		copy.Marks[i].Members = slices.Clone(r.Marks[i].Members)
		copy.Marks[i].Images = slices.Clone(r.Marks[i].Images)
	}
	copy.Refused = slices.Clone(r.Refused)
	copy.Hold = slices.Clone(r.Hold)
	return copy
}

// Refusal answers nil while r does not check service (SetFor), without calling read, and
// otherwise reads the build of the server the caller is connected to with read and answers nil
// only for a build r passes (Passes). It answers ErrHubNotFixed, wrapped, for any other build,
// and ErrHubUnread, wrapped with read's error, for a build read cannot give: a caller turns either
// into not serving.
func (r HubRule) Refusal(ctx context.Context, service Service, read func(context.Context) (HubBuild, error)) error {
	if !r.SetFor(service) {
		return nil
	}
	build, err := read(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHubUnread, err)
	}
	if r.Passes(build) {
		return nil
	}
	return fmt.Errorf("%w: the hub runs nats-server %q at commit %q, which is neither a release from %q on outside the refused %v nor a listed patched build %v (held: %v)", ErrHubNotFixed, build.Version, build.GitCommit, r.Minimum, r.Refused, r.Patched, r.Hold)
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

// Carries is whether build is a patched build r lists whose mark names member.
func (r HubRule) Carries(build HubBuild, member string) bool {
	if build.GitCommit == "" || member == "" || !slices.Contains(r.Patched, build) {
		return false
	}
	for _, mark := range r.Marks {
		if mark.Build == build && slices.Contains(mark.Members, member) {
			return true
		}
	}
	return false
}

// ImageCarries is whether something vouches that the build in image, an image reference, carries member:
// for MemberGlobalAccount a tag of our own from FirstTagWithGlobalAccount on, and for each member the
// digest, where a mark lists it for a build that carries member. The name does not count, since a mirror
// serves the same image.
func (r HubRule) ImageCarries(image, member string) bool {
	name, digest, _ := strings.Cut(image, "@")
	if member == MemberGlobalAccount && tagFrom(name, ":"+FirstTagWithGlobalAccount) {
		return true
	}
	return slices.ContainsFunc(r.Marks, func(mark HubBuildMark) bool {
		return slices.Contains(mark.Images, digest) && r.Carries(mark.Build, member)
	})
}

func tagFrom(name, first string) bool {
	tag, ok := legionTagOf(name)
	since, sinceOK := legionTagOf(first)
	return ok && sinceOK && slices.Compare(tag[:], since[:]) >= 0
}

func legionTagOf(name string) (tag [5]int, ok bool) {
	parts := legionTag.FindStringSubmatch(name)
	if parts == nil {
		return tag, false
	}
	if parts[len(tag)] == "" {
		parts[len(tag)] = "0"
	}
	for i := range tag {
		if tag[i], ok = component(parts[i+1]); !ok {
			return tag, false
		}
	}
	return tag, true
}

// SetFor is whether r checks the hub of service: once it names a Minimum, or lists a patched build
// that General or Hold applies to service. Refused or Patched alone sets nothing, and neither does
// a hold of other services.
func (r HubRule) SetFor(service Service) bool {
	return r.Minimum != "" || len(r.Patched) > 0 && (r.General || slices.Contains(r.Hold, service))
}

// Invalid is why no release may carry r, or nil: a minimum that is no NATS release, which would
// refuse every hub but a listed patched build (Passes); a mark of a build Patched does not list, a
// second mark of one build, a mark with an empty or repeated member, or an image that is no digest or
// is listed twice; a general value or a hold that rests on no patched build, which would refuse every
// hub to the services it applies to; a hold of a service that is none of the hub's; or a hold that
// names one of catch-up and fan-out without the other, since the two release together.
func (r HubRule) Invalid() error {
	if r.Minimum != "" {
		major, minor, patch, _, ok := Parse(r.Minimum)
		if !ok || strings.TrimPrefix(r.Minimum, "v") != fmt.Sprintf("%d.%d.%d", major, minor, patch) {
			return fmt.Errorf("the minimum %q is no NATS release, a major, minor and patch version such as 2.15.5", r.Minimum)
		}
	}
	for i, mark := range r.Marks {
		if !slices.Contains(r.Patched, mark.Build) {
			return fmt.Errorf("mark names an unlisted patched build %+v", mark.Build)
		}
		for _, previous := range r.Marks[:i] {
			if previous.Build == mark.Build {
				return fmt.Errorf("duplicate mark of patched build %+v", mark.Build)
			}
		}
		for j, member := range mark.Members {
			if member == "" {
				return errors.New("a patched build mark names an empty member")
			}
			if slices.Contains(mark.Members[:j], member) {
				return fmt.Errorf("a patched build mark names duplicate member %q", member)
			}
		}
		for j, image := range mark.Images {
			if !imageDigest.MatchString(image) {
				return fmt.Errorf("a patched build mark names the image %q, which is no digest of the form sha256:<64 lowercase hex digits>", image)
			}
			if slices.Contains(mark.Images[:j], image) || slices.ContainsFunc(r.Marks[:i], func(previous HubBuildMark) bool {
				return slices.Contains(previous.Images, image)
			}) {
				return fmt.Errorf("the patched build marks name the image %s twice", image)
			}
		}
	}
	if r.General && len(r.Patched) == 0 {
		return errors.New("the general value rests on no patched build")
	}
	if len(r.Hold) == 0 {
		return nil
	}
	if len(r.Patched) == 0 {
		return fmt.Errorf("the hold %v rests on no patched build", r.Hold)
	}
	if i := slices.IndexFunc(r.Hold, func(s Service) bool { return !s.Known() }); i >= 0 {
		return fmt.Errorf("the hold names %q, which is none of the hub's services", r.Hold[i])
	}
	if slices.Contains(r.Hold, ServiceCatchUp) != slices.Contains(r.Hold, ServiceFanOut) {
		return fmt.Errorf("the hold %v names one of %s and %s without the other, which release together", r.Hold, ServiceCatchUp, ServiceFanOut)
	}
	return nil
}
