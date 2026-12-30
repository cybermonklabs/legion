// Package natslayout declares the NATS account layout that takes the hub out of the global
// account, and the names it shares: which step a server runs, read from the tags its render writes.
package natslayout

import (
	"fmt"
	"slices"
	"strings"
)

// Step is the layout a hub's render declares. StepNone, the default, declares no account, so the
// auth service places every client in the one account it is configured with.
type Step string

// The steps a render can declare: none, and the containment cut, which moves every store and
// client out of the global account, each store into the account that holds it.
const (
	StepNone        Step = ""
	StepContainment Step = "containment"
)

const StepAnnotation = "envoy-infra.sjawhar.dev/layout-step"

// ParseStep is the step name names: "" for no layout, or a declared step's own name. Any other
// name is refused, naming it.
func ParseStep(name string) (Step, error) {
	switch step := Step(name); step {
	case StepNone, StepContainment:
		return step, nil
	}
	return StepNone, fmt.Errorf("natslayout: %q is no layout step; the step is %q", name, StepContainment)
}

// StepTagPrefix begins the one server tag that names a server's step. nats-server copies a
// server's tags into each authorization request it sends the auth service, lowercased, so the
// prefix and every step's name are lowercase. It is no prefix of the private-projects tag
// (natsgrant.PrivateProjectsServerTag), so that tag is never read as a step's.
const StepTagPrefix = "envoy-layout-"

// StepTag is the server tag that names step, and "" for StepNone, which carries no tag.
func StepTag(step Step) string {
	if step == StepNone {
		return ""
	}
	return StepTagPrefix + string(step)
}

// StepFromTags is the step a server's tags name: StepNone when no tag begins with StepTagPrefix,
// and the step of the one tag that does. A tag under the prefix that names no step, and two tags
// under it, are refused, naming the tags, so a server is never answered under a step its render
// does not declare. Every tag without the prefix is no step tag.
func StepFromTags(tags []string) (Step, error) {
	var stepTags []string
	for _, tag := range tags {
		if strings.HasPrefix(tag, StepTagPrefix) {
			stepTags = append(stepTags, tag)
		}
	}
	switch len(stepTags) {
	case 0:
		return StepNone, nil
	case 1:
		name := strings.TrimPrefix(stepTags[0], StepTagPrefix)
		if step, err := ParseStep(name); err == nil && step != StepNone {
			return step, nil
		}
		return StepNone, fmt.Errorf("natslayout: the server tag %q names no layout step", stepTags[0])
	}
	return StepNone, fmt.Errorf("natslayout: the server tags %q name more than one layout step", stepTags)
}

// ClosedHubTag is the server tag of a new hub that is closed until its stores have moved in: the auth
// service lets the operator alone into it. It names no step and stands beside the step's tag. The
// command that moves the stores writes it and takes it out again; no render does.
const ClosedHubTag = "closed"

// ClosedFromTags reports whether a server's tags close its hub.
func ClosedFromTags(tags []string) bool { return slices.Contains(tags, ClosedHubTag) }
