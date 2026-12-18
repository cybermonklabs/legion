package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// OwnerRule names one owner operation a request may make: a read or a write that sees what the
// request's caller cannot, through AsOwner, AsOwnerIn or QueueAsOwner. Each route of the API
// declares the rules its handler may run in the API's route table, and the request's context
// carries them (WithOwnerRules): each operation checks its rule against them before it runs, and
// fails with ErrOwnerRuleNotNamed where they do not name it. A context that carries no rules, the
// server's own work, checks nothing.
type OwnerRule string

// ownerRulesKey is the context key WithOwnerRules stores a request's owner rules under.
type ownerRulesKey struct{}

// ownerRules is the owner operations a request may make, and the route (or the layer of its chain)
// that named them, which ErrOwnerRuleNotNamed's error names.
type ownerRules struct {
	route string
	rules []OwnerRule
}

// WithOwnerRules returns ctx carrying rules, the owner operations route may make: route is the
// mounted route that declares them ("GET /api/v2/issues/{key}"), or the layer of a route's chain
// that makes owner operations of its own. Under ctx, AsOwner, each arm of AsOwnerIn and the owner
// sections of a WriteBatch check their rule against rules, and fail with ErrOwnerRuleNotNamed where
// rules do not name it, an empty rules naming none. A context derived from ctx carries the same
// rules, detached request work (context.WithoutCancel) among it.
func WithOwnerRules(ctx context.Context, route string, rules []OwnerRule) context.Context {
	return context.WithValue(ctx, ownerRulesKey{}, &ownerRules{route: route, rules: rules})
}

// ErrOwnerRuleNotNamed is an owner operation that the rules its request's context carries
// (WithOwnerRules) do not name: it fails before it runs, and before any statement of it is sent.
// The error it is wrapped in names the rule and the route.
var ErrOwnerRuleNotNamed = errors.New("store: an owner operation its route's declaration does not name")

// ownerRuleNotNamed is ErrOwnerRuleNotNamed for one rule of one route.
type ownerRuleNotNamed struct {
	rule  OwnerRule
	route string
}

func (e *ownerRuleNotNamed) Error() string {
	return fmt.Sprintf("store: %s makes the owner operation %q, which its declaration's owner rules do not name: %v",
		e.route, string(e.rule), ErrOwnerRuleNotNamed)
}

func (e *ownerRuleNotNamed) Unwrap() error { return ErrOwnerRuleNotNamed }

// names reports whether rules name rule.
func (r *ownerRules) names(rule OwnerRule) bool {
	return slices.Contains(r.rules, rule)
}

// checkOwnerRule answers ErrOwnerRuleNotNamed where ctx carries owner rules that do not name rule,
// and nil where they name it or ctx carries none.
func checkOwnerRule(ctx context.Context, rule OwnerRule) error {
	named, ok := ctx.Value(ownerRulesKey{}).(*ownerRules)
	if !ok || named.names(rule) {
		return nil
	}
	return &ownerRuleNotNamed{rule: rule, route: named.route}
}
