// Package natslayout declares the NATS account layout of each step of the hub's move out of the
// global account, and the names those steps share: which step a server runs, read from the tags
// its render writes.
package natslayout

import (
	"fmt"
	"slices"
	"strings"
)

// Step is one step of the layout a hub's render declares. StepNone, the default, declares no
// account, so the auth service places every client in the one account it is configured with.
type Step string

// The steps a render can declare: none, the first hold, which moves every store and client out of
// the global account, and the containment cut. StepNative follows none of them: servers start with it, and it
// has each store that stays once every session has left the old way, the notification stream among them.
const (
	StepNone        Step = ""
	StepFirstHold   Step = "first-hold"
	StepContainment Step = "containment"
	StepNative      Step = "native"
)

const StepAnnotation = "envoy-infra.sjawhar.dev/layout-step"

// Steps are the steps that declare accounts. The last one is the newest.
func Steps() []Step { return []Step{StepFirstHold, StepContainment, StepNative} }

// ParseStep is the step name names: "" for no layout, or a declared step's own name. Any other
// name is refused, naming it.
func ParseStep(name string) (Step, error) {
	if step := Step(name); step == StepNone || slices.Contains(Steps(), step) {
		return step, nil
	}
	return StepNone, fmt.Errorf("natslayout: %q is no layout step; the steps are %q", name, Steps())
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
