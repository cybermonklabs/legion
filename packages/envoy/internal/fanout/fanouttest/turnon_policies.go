//go:build natslive

package fanouttest

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
)

// PolicyStore stands in for Cloud Monitoring's alert policies and their notification channels,
// implementing turnon.PolicyReader: from the rules file at rulesFile, rendered by alertrules as the
// cluster deployment installs it, one enabled policy for each rule the owner marks answers, under
// its alert name, and one for turnon.FanoutTargetDownPolicy, each with one enabled channel of a type
// that needs no verification. A test changes or removes a policy to plant a fault.
type PolicyStore struct {
	mu       sync.Mutex
	policies map[string]turnon.Policy
}

// NewPolicyStore is the stand-in of rulesFile's policies; it fails the test where the file does not
// load or render.
func NewPolicyStore(t testing.TB, rulesFile string) *PolicyStore {
	t.Helper()
	file, err := alertrules.Load(rulesFile)
	if err != nil {
		t.Fatalf("load the rules file: %v", err)
	}
	group, err := file.Render(nil)
	if err != nil {
		t.Fatalf("render the rules file: %v", err)
	}
	names := []string{turnon.FanoutTargetDownPolicy}
	for _, rule := range group.Rules {
		if rule.Annotations["owner"] == "marks" {
			names = append(names, rule.Alert)
		}
	}
	p := &PolicyStore{policies: map[string]turnon.Policy{}}
	for i, name := range names {
		p.policies[name] = turnon.Policy{
			Name:        "projects/rig/alertPolicies/" + name,
			DisplayName: name,
			Enabled:     true,
			Channels:    []turnon.Channel{{Name: "projects/rig/notificationChannels/" + strconv.Itoa(i), Type: "pubsub", Enabled: true}},
		}
	}
	return p
}

// Policies answers the policies of displayName.
func (p *PolicyStore) Policies(_ context.Context, displayName string) ([]turnon.Policy, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	policy, ok := p.policies[displayName]
	if !ok {
		return nil, nil
	}
	policy.Channels = slices.Clone(policy.Channels)
	return []turnon.Policy{policy}, nil
}

// Change applies change to the policy of displayName.
func (p *PolicyStore) Change(displayName string, change func(*turnon.Policy)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	policy := p.policies[displayName]
	change(&policy)
	p.policies[displayName] = policy
}

// Remove removes the policy of displayName.
func (p *PolicyStore) Remove(displayName string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.policies, displayName)
}
