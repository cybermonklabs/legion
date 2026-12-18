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

// ownerRulesKey is the context key WithOwnerRules stores a request's owner rules under.
type ownerRulesKey struct{}

// ownerRules is a request's owner rules and the route, or chain layer, that named them.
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

func (r *ownerRules) names(rule OwnerRule) bool {
	return slices.Contains(r.rules, rule)
}

// checkOwnerRule refuses rule where ctx carries owner rules that do not name it.
func checkOwnerRule(ctx context.Context, rule OwnerRule) error {
	named, ok := ctx.Value(ownerRulesKey{}).(*ownerRules)
	if !ok || named.names(rule) || rule != "" {
		return nil
	}
	return &ownerRuleNotNamed{rule: rule, route: named.route}
}
