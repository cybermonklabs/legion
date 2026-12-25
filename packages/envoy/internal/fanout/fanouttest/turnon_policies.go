//go:build natslive

package fanouttest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
)

// PolicyStore stands in for Cloud Monitoring's alert policies and their notification channels,
// implementing turnon.PolicyReader, each policy as envoy-cluster/ declares it for a stack
// (INFRA-9520's declared form): one for each rule of the rules file at rulesFile that the owner
// marks answers, under its alert name, with one PromQL condition whose query is its expression
// rendered by alertrules for the stack, whose duration is its for and whose evaluation interval is
// 30 seconds; and one for turnon.FanoutTargetDownPolicy, whose query is
// T == 0 or (absent_over_time(T[5m]) and on () (count_over_time(T[20h]) > 0)) for T fan-out's up
// within the stack, with a duration of 300 seconds. Each is enabled, of severity ERROR, with one
// enabled channel of a type that needs no verification. A test changes or removes a policy to plant
// a fault.
type PolicyStore struct {
	mu       sync.Mutex
	policies map[string]turnon.Policy
}

// NewPolicyStore is the stand-in of rulesFile's policies for stack, the hub of release; it fails the
// test where the file does not load or render.
func NewPolicyStore(t testing.TB, rulesFile string, stack turnon.Stack, release string) *PolicyStore {
	t.Helper()
	file, err := alertrules.Load(rulesFile)
	if err != nil {
		t.Fatalf("load the rules file: %v", err)
	}
	group, err := file.RenderForStack(nil, alertrules.Stack{ProjectID: stack.ProjectID, Cluster: stack.Cluster, Namespace: stack.Namespace, CatchupDeployment: release + "-catchup"})
	if err != nil {
		t.Fatalf("render the rules file for the stack: %v", err)
	}
	up := fmt.Sprintf(`up{project_id=%q,cluster=%q,namespace=%q,job=%q}`, stack.ProjectID, stack.Cluster, stack.Namespace, turnon.FanoutJob(release))
	conditions := map[string]turnon.Condition{turnon.FanoutTargetDownPolicy: {
		Query:              up + " == 0 or (absent_over_time(" + up + "[5m]) and on () (count_over_time(" + up + "[20h]) > 0))",
		Duration:           300 * time.Second,
		EvaluationInterval: 30 * time.Second,
	}}
	for _, rule := range group.Rules {
		if rule.Annotations["owner"] != "marks" {
			continue
		}
		duration, err := time.ParseDuration(rule.For)
		if err != nil {
			t.Fatalf("the rule %s's for %q: %v", rule.Alert, rule.For, err)
		}
		conditions[rule.Alert] = turnon.Condition{Query: rule.Expr, Duration: duration, EvaluationInterval: 30 * time.Second}
	}
	p := &PolicyStore{policies: map[string]turnon.Policy{}}
	i := 0
	for name, condition := range conditions {
		p.policies[name] = turnon.Policy{
			Name:        "projects/rig/alertPolicies/" + name,
			DisplayName: name,
			Enabled:     true,
			Severity:    "ERROR",
			Conditions:  []turnon.Condition{condition},
			Channels:    []turnon.Channel{{Name: "projects/rig/notificationChannels/" + strconv.Itoa(i), Type: "pubsub", Enabled: true}},
		}
		i++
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
	policy.Conditions = slices.Clone(policy.Conditions)
	policy.Channels = slices.Clone(policy.Channels)
	return []turnon.Policy{policy}, nil
}

// Change applies change to the policy of displayName.
func (p *PolicyStore) Change(displayName string, change func(*turnon.Policy)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	policy := p.policies[displayName]
	policy.Conditions = slices.Clone(policy.Conditions)
	change(&policy)
	p.policies[displayName] = policy
}

// Remove removes the policy of displayName.
func (p *PolicyStore) Remove(displayName string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.policies, displayName)
}
