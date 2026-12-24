package natsversion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type HubBuild struct {
	Version   string
	GitCommit string
}

type HubRule struct {
	Minimum string
	Patched []HubBuild
	Refused []string
	General bool
	Hold    []Service
}

type Service string

const (
	ServiceCatchUp     Service = "catch-up"
	ServiceFanOut      Service = "fan-out"
	ServiceRoleService Service = "role-service"
)

func (s Service) Known() bool {
	return s == ServiceCatchUp || s == ServiceFanOut || s == ServiceRoleService
}

var hubRule = HubRule{}

var (
	ErrHubNotFixed = errors.New("the hub's nats-server build does not carry the fix of nats-server's LoadLastSeq fault (nats-io/nats-server#9072)")
	ErrHubUnread   = errors.New("the hub's nats-server build cannot be read, so it cannot be checked for the fix of nats-server's LoadLastSeq fault (nats-io/nats-server#9072)")
)

func HubRefusal(ctx context.Context, service Service, read func(context.Context) (HubBuild, error)) error {
	return hubRule.Refusal(ctx, service, read)
}

func CurrentHubRule() HubRule {
	return HubRule{Minimum: hubRule.Minimum, Patched: slices.Clone(hubRule.Patched), Refused: slices.Clone(hubRule.Refused), General: hubRule.General, Hold: slices.Clone(hubRule.Hold)}
}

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

func (r HubRule) SetFor(service Service) bool {
	return r.Minimum != "" || len(r.Patched) > 0 && (r.General || slices.Contains(r.Hold, service))
}

func (r HubRule) Invalid() error {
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
