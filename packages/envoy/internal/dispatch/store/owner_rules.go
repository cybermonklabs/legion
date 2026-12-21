package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// OwnerRule names one owner operation a request may make, a read or a write that sees what its
// caller cannot (AsOwner, AsOwnerIn, QueueAsOwner). The API's route table declares each route's
// rules and the request's context carries them (WithOwnerRules); a context that carries none, the
// server's own work, checks nothing.
type OwnerRule string

const (
	// OwnerCreateProject covers the one new project that the request's earlier viewer cannot name.
	OwnerCreateProject OwnerRule = "create-project-and-rank"
	// OwnerIssueAncestors keeps cycles and rules about a parent from missing hidden ancestors.
	OwnerIssueAncestors OwnerRule = "issue-ancestors"
	// OwnerIssueDescendants keeps a write's repairs and events from missing hidden descendants.
	OwnerIssueDescendants OwnerRule = "issue-descendants"
	// OwnerIssueParentDepth counts links through projects the caller does not see.
	OwnerIssueParentDepth OwnerRule = "issue-parent-depth"
	// OwnerIssueWaitPath rejects dependency cycles that cross a hidden issue.
	OwnerIssueWaitPath OwnerRule = "issue-wait-path"
	// OwnerForeignChildren keeps an open child from being closed over merely because it is hidden.
	OwnerForeignChildren OwnerRule = "issue-open-foreign-children"
	// OwnerIssueParentStatus judges a status change against every affected parent-child pair.
	OwnerIssueParentStatus OwnerRule = "issue-parent-status"
	// OwnerIssueOpenChildren keeps the close rule aware of open children of hidden projects.
	OwnerIssueOpenChildren OwnerRule = "issue-open-children"
	// OwnerIssuePriorityStanding reads an inherited priority even through an unreadable ancestor.
	OwnerIssuePriorityStanding OwnerRule = "issue-priority-standing"
	// OwnerStatusCascade sees the full ancestry before dropping moves through an unreadable issue.
	OwnerStatusCascade OwnerRule = "issue-status-cascade"
)

type ownerRulesKey struct{}

type ownerRules struct {
	route string
	rules []OwnerRule
}

// WithOwnerRules returns ctx carrying rules, the owner operations route may make: the mounted route
// that declares them ("GET /api/v2/issues/{key}"), or a layer of its chain. Contexts derived from
// ctx, detached ones (context.WithoutCancel) among them, carry the same rules; empty rules name none.
func WithOwnerRules(ctx context.Context, route string, rules []OwnerRule) context.Context {
	return context.WithValue(ctx, ownerRulesKey{}, &ownerRules{route: route, rules: rules})
}

// ErrOwnerRuleNotNamed is an owner operation its request's rules (WithOwnerRules) do not name,
// refused before any statement of it is sent. Its wrapper names the rule and the route.
var ErrOwnerRuleNotNamed = errors.New("store: an owner operation its route's declaration does not name")

type ownerRuleNotNamed struct {
	rule  OwnerRule
	route string
}

func (e *ownerRuleNotNamed) Error() string {
	return fmt.Sprintf("store: %s makes the owner operation %q, which its declaration's owner rules do not name: %v",
		e.route, string(e.rule), ErrOwnerRuleNotNamed)
}

func (e *ownerRuleNotNamed) Unwrap() error { return ErrOwnerRuleNotNamed }

func (r *ownerRules) names(rule OwnerRule) bool {
	return slices.Contains(r.rules, rule)
}

func checkOwnerRule(ctx context.Context, rule OwnerRule) error {
	named, ok := ctx.Value(ownerRulesKey{}).(*ownerRules)
	if !ok || named.names(rule) {
		return nil
	}
	return &ownerRuleNotNamed{rule: rule, route: named.route}
}
