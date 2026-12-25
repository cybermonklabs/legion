package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

const (
	interestScopeKey          = "dispatch_reach_scope"
	interestScopeOnlyKey      = "dispatch_reach_scope_only"
	appliedInterestRemovalKey = "dispatch_applied_interest_removals"
	dispatchDocumentPrefix    = "notifications.dispatch.document."
)

// ErrInterestScopeChanged means the interest row does not permit the requested scope transition.
var ErrInterestScopeChanged = errors.New("the interest record's recipient scope changed")

var dispatchProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// InterestScopeKind names the registry change which reserved a scope generation.
type InterestScopeKind string

const (
	InterestScopeRegistration  InterestScopeKind = "registration"
	InterestScopeStop          InterestScopeKind = "stop"
	InterestScopeRole          InterestScopeKind = "role"
	InterestScopeLegion        InterestScopeKind = "legion"
	InterestScopeRefused       InterestScopeKind = "refused"
	InterestScopeLegacyRole    InterestScopeKind = "legacy_role"
	InterestScopeLegacyRemoval InterestScopeKind = "legacy_removal"
)

// InterestScopePhase distinguishes a reservation from a writer allowed to change scope facts.
type InterestScopePhase string

const (
	InterestScopeReserved InterestScopePhase = "reserved"
	InterestScopeArmed    InterestScopePhase = "armed"
)

// PendingInterestScope identifies an unsettled scope change, or has an empty generation.
type PendingInterestScope struct {
	Generation string             `json:"generation"`
	Kind       InterestScopeKind  `json:"kind,omitempty"`
	RoleKey    string             `json:"role_key,omitempty"`
	Phase      InterestScopePhase `json:"phase,omitempty"`
}

type interestScope struct {
	PendingInterestScope
	Ready              bool   `json:"ready"`
	PreviousGeneration string `json:"previous_generation,omitempty"`
}

func readInterestScope(item Interest) (interestScope, error) {
	raw, found := item.unknown[interestScopeKey]
	if !found {
		return interestScope{}, nil
	}
	var decoded *interestScope
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded == nil {
		return interestScope{}, ErrMalformedInterest
	}
	scope := *decoded
	if scope.Ready || scope.Generation == "" {
		if (scope.Ready && scope.Generation == "") || scope.Phase != "" || scope.Kind != "" || scope.RoleKey != "" || scope.PreviousGeneration != "" {
			return interestScope{}, ErrMalformedInterest
		}
		return scope, nil
	}
	if scope.PreviousGeneration == scope.Generation {
		return interestScope{}, ErrMalformedInterest
	}
	if scope.Phase == "" && scope.Kind == "" && scope.RoleKey == "" {
		scope.Phase = InterestScopeArmed
		return scope, nil
	}
	if scope.Phase != InterestScopeReserved && scope.Phase != InterestScopeArmed {
		return interestScope{}, ErrMalformedInterest
	}
	switch scope.Kind {
	case InterestScopeRegistration, InterestScopeStop, InterestScopeLegion, InterestScopeRefused, InterestScopeLegacyRole, InterestScopeLegacyRemoval:
		if scope.RoleKey == "" {
			return scope, nil
		}
	case InterestScopeRole:
		if scope.RoleKey != "" && RoleClaimKeyOf(scope.RoleKey) == scope.RoleKey {
			return scope, nil
		}
	}
	return interestScope{}, ErrMalformedInterest
}

// ScopeOnly reports a row that holds a scope fence but has no session interest or consumer history.
func (item Interest) ScopeOnly() bool {
	return item.Stopped && item.MachineID == "" && len(item.Topics) == 0 && string(item.unknown[interestScopeOnlyKey]) == "true"
}

func (item Interest) scopeUnresolved() bool {
	scope, err := readInterestScope(item)
	return err != nil || (scope.Generation != "" && !scope.Ready)
}

func (item Interest) permitsScopeMaterialization(generation string) bool {
	if !item.ScopeOnly() {
		return true
	}
	scope, err := readInterestScope(item)
	return err == nil && (scope.Generation == "" || scope.Ready ||
		(scope.Generation == generation && scope.Kind == InterestScopeRegistration && scope.Phase == InterestScopeArmed))
}

// ReachScope reports the row's scope generation and whether its registration facts are settled.
func (item Interest) ReachScope() (generation string, ready bool) {
	scope, err := readInterestScope(item)
	return scope.Generation, err == nil && scope.Generation != "" && scope.Ready
}

// PendingInterestScope reports the reservation or armed change held in this interest row.
func (item Interest) PendingInterestScope() (PendingInterestScope, error) {
	scope, err := readInterestScope(item)
	if err != nil || scope.Ready {
		return PendingInterestScope{}, err
	}
	return scope.PendingInterestScope, nil
}

// PendingInterestScope reads the session's current pending scope from the leader.
func (r *Registry) PendingInterestScope(ctx context.Context, sessionID string) (PendingInterestScope, error) {
	item, _, err := r.FromLeader(ctx, sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return PendingInterestScope{}, nil
	}
	if err != nil {
		return PendingInterestScope{}, err
	}
	return item.PendingInterestScope()
}

// BeginInterestScope reserves an interest fence for a full registration.
// The writer arms it before changing scope facts. A full registration can reserve over an
// undecodable row at the revision the leader read, as it can replace such a row when registering.
func (r *Registry) BeginInterestScope(ctx context.Context, sessionID string, sent bus.Sent) (string, error) {
	return r.beginInterestScope(ctx, sessionID, InterestScopeRegistration, "", sent)
}

// BeginStopInterestScope reserves an interest fence for a clean stop.
func (r *Registry) BeginStopInterestScope(ctx context.Context, sessionID string, sent bus.Sent) (string, error) {
	return r.beginInterestScope(ctx, sessionID, InterestScopeStop, "", sent)
}

// BeginRoleInterestScope reserves an interest fence for a mutation of the named role claim.
func (r *Registry) BeginRoleInterestScope(ctx context.Context, sessionID, roleKey string, sent bus.Sent) (string, error) {
	claim, err := contracts.RoleClaimOf(roleKey)
	if err != nil {
		return "", err
	}
	if claim.Role == "" {
		return "", ErrInterestScopeChanged
	}
	return r.beginInterestScope(ctx, sessionID, InterestScopeRole, claim.Key, sent)
}

// BeginLegionInterestScope reserves a fence for the canonical Legion affiliation write.
func (r *Registry) BeginLegionInterestScope(ctx context.Context, sessionID string, sent bus.Sent) (string, error) {
	return r.beginInterestScope(ctx, sessionID, InterestScopeLegion, "", sent)
}

// BeginRefusedInterestScope reserves a fence for role or credential narrowing after a registration refusal.
func (r *Registry) BeginRefusedInterestScope(ctx context.Context, sessionID string, sent bus.Sent) (string, error) {
	return r.beginInterestScope(ctx, sessionID, InterestScopeRefused, "", sent)
}

// BeginLegacyRoleInterestScope reserves a fence for an unproved role writer only where no proved or
// pending generation stands.
func (r *Registry) BeginLegacyRoleInterestScope(ctx context.Context, sessionID string, sent bus.Sent) (string, error) {
	return r.beginInterestScope(ctx, sessionID, InterestScopeLegacyRole, "", sent)
}

func (r *Registry) beginInterestScope(ctx context.Context, sessionID string, kind InterestScopeKind, roleKey string, sent bus.Sent) (string, error) {
	scope := interestScope{PendingInterestScope: PendingInterestScope{
		Generation: id.New(), Kind: kind, RoleKey: roleKey, Phase: InterestScopeReserved,
	}}
	for range interestWriteAttempts {
		row, revision, err := r.readRow(ctx, sessionID, readLeader)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound) || (kind == InterestScopeRegistration && errors.Is(err, ErrMalformedInterest)):
			row.Interest = Interest{
				SessionID: sessionID,
				Topics:    []string{},
				UpdatedAt: r.now().UnixMilli(),
				Stopped:   true,
				unknown:   map[string]json.RawMessage{interestScopeOnlyKey: json.RawMessage("true")},
			}
		case err != nil:
			return "", err
		}
		previous, err := readInterestScope(row.Interest)
		if err != nil {
			return "", err
		}
		if previous.Generation != "" && (!previous.Ready || kind == InterestScopeLegacyRole) {
			return "", ErrInterestScopeChanged
		}
		scope.PreviousGeneration = previous.Generation
		item, err := withInterestField(row.Interest, interestScopeKey, scope)
		if err != nil {
			return "", err
		}
		written, err := r.writeInterestValueAt(ctx, row, item, revision, sent)
		if err != nil {
			if !r.interestScopeStands(ctx, sessionID, scope) {
				return "", err
			}
			return scope.Generation, nil
		}
		if written {
			return scope.Generation, nil
		}
	}
	return "", ErrInterestScopeChanged
}

// ArmInterestScope grants the exact reservation permission to change the bound registry facts.
func (r *Registry) ArmInterestScope(ctx context.Context, sessionID, generation string, sent bus.Sent) error {
	return r.changeInterestScope(ctx, sessionID, generation, armInterestScope, sent)
}

// SettleInterestScope makes the exact armed generation ready after its bound scope facts are stored.
// Applied removals from the previous generation can no longer be acknowledged after this write.
func (r *Registry) SettleInterestScope(ctx context.Context, sessionID, generation string, sent bus.Sent) error {
	return r.changeInterestScope(ctx, sessionID, generation, settleInterestScope, sent)
}

// CancelInterestScope restores the preceding fence after the caller proves its write had no effect.
// It can also clear a concluded legacy role mutation, which can never reserve over a proved scope.
func (r *Registry) CancelInterestScope(ctx context.Context, sessionID, generation string, sent bus.Sent) error {
	return r.changeInterestScope(ctx, sessionID, generation, cancelInterestScope, sent)
}

// ReclaimUnarmedInterestScope restores the preceding fence if the exact reservation is still unarmed.
func (r *Registry) ReclaimUnarmedInterestScope(ctx context.Context, sessionID, generation string, sent bus.Sent) error {
	return r.changeInterestScope(ctx, sessionID, generation, reclaimInterestScope, sent)
}

type interestScopeAction int

const (
	armInterestScope interestScopeAction = iota
	settleInterestScope
	cancelInterestScope
	reclaimInterestScope
)

func (scope interestScope) changed(action interestScopeAction) (interestScope, bool) {
	if scope.Ready {
		return scope, action == settleInterestScope
	}
	switch action {
	case armInterestScope:
		scope.Phase = InterestScopeArmed
		return scope, true
	case settleInterestScope:
		return interestScope{PendingInterestScope: PendingInterestScope{Generation: scope.Generation}, Ready: true}, scope.Phase == InterestScopeArmed
	case reclaimInterestScope, cancelInterestScope:
		return interestScope{
			PendingInterestScope: PendingInterestScope{Generation: scope.PreviousGeneration},
			Ready:                scope.PreviousGeneration != "",
		}, action == cancelInterestScope || scope.Phase == InterestScopeReserved
	}
	return interestScope{}, false
}

func (r *Registry) changeInterestScope(ctx context.Context, sessionID, generation string, action interestScopeAction, sent bus.Sent) error {
	if generation == "" {
		return ErrInterestScopeChanged
	}
	for range interestWriteAttempts {
		row, revision, err := r.readRow(ctx, sessionID, readLeader)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, ErrMalformedInterest):
			return ErrInterestScopeChanged
		case err != nil:
			return err
		}
		scope, err := readInterestScope(row.Interest)
		if err != nil {
			return err
		}
		if scope.Generation != generation {
			return ErrInterestScopeChanged
		}
		next, allowed := scope.changed(action)
		if !allowed {
			return ErrInterestScopeChanged
		}
		if next == scope {
			return nil
		}
		item, err := withInterestField(row.Interest, interestScopeKey, next)
		if err != nil {
			return err
		}
		if action == settleInterestScope {
			delete(item.unknown, appliedInterestRemovalKey)
		}
		written, err := r.writeInterestValueAt(ctx, row, item, revision, sent)
		if written || (err != nil && r.interestScopeStands(ctx, sessionID, next)) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return ErrInterestScopeChanged
}

func (r *Registry) interestScopeStands(ctx context.Context, sessionID string, want interestScope) bool {
	if ctx.Err() != nil {
		return false
	}
	item, _, err := r.FromLeader(ctx, sessionID)
	if err != nil {
		return false
	}
	scope, err := readInterestScope(item)
	return err == nil && scope == want
}

// DispatchInterestRemoval binds a pending Dispatch removal event to the exact topics it judged.
type DispatchInterestRemoval struct {
	OperationID      int64
	SessionID        string
	Topics           []string
	ScopeRevision    string
	InterestRevision uint64
}

// Valid accepts only a pending event for exact Dispatch issue or document subscriptions.
func (removal DispatchInterestRemoval) Valid() bool {
	_, sessionNamed := bus.SessionConsumerName(removal.SessionID)
	return sessionNamed && removal.OperationID > 0 && removal.ScopeRevision != "" &&
		removal.InterestRevision != 0 && len(removal.Topics) > 0 &&
		!slices.ContainsFunc(removal.Topics, func(topic string) bool { return !exactDispatchInterest(topic) })
}

func exactDispatchInterest(topic string) bool {
	if bus.CheckFilterSubject(topic) != nil {
		return false
	}
	base := strings.TrimSuffix(topic, ".>")
	if rest, ok := strings.CutPrefix(base, contracts.DispatchIssueTopicPrefix); ok {
		project, key, canonical := strings.Cut(rest, ".")
		if !canonical {
			_, valid := contracts.IssueProject(rest)
			return valid
		}
		_, valid := contracts.IssueProject(key)
		return valid && dispatchProjectKey.MatchString(project)
	}
	if rest, ok := strings.CutPrefix(base, dispatchDocumentPrefix); ok {
		project, slug, named := strings.Cut(rest, ".")
		return named && dispatchProjectKey.MatchString(project) && slug != "" &&
			strings.Trim(slug, "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
	}
	return false
}

type appliedInterestRemoval struct {
	ScopeGeneration  string   `json:"scope_generation"`
	ScopeRevision    string   `json:"scope_revision"`
	InterestRevision uint64   `json:"interest_revision"`
	Topics           []string `json:"topics"`
}

func (removal DispatchInterestRemoval) appliedMarker(generation string) appliedInterestRemoval {
	return appliedInterestRemoval{
		ScopeGeneration:  generation,
		ScopeRevision:    removal.ScopeRevision,
		InterestRevision: removal.InterestRevision,
		Topics:           slices.Compact(slices.Sorted(slices.Values(removal.Topics))),
	}
}

func (marker appliedInterestRemoval) matches(removal DispatchInterestRemoval, generation string) bool {
	return marker.ScopeGeneration == generation && marker.ScopeRevision == removal.ScopeRevision &&
		marker.InterestRevision == removal.InterestRevision && slices.Equal(marker.Topics, removal.appliedMarker(generation).Topics)
}

func readAppliedInterestRemovals(item Interest) (map[int64]appliedInterestRemoval, error) {
	markers := make(map[int64]appliedInterestRemoval)
	if raw := item.unknown[appliedInterestRemovalKey]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &markers); err != nil || markers == nil {
			return nil, ErrMalformedInterest
		}
	}
	return markers, nil
}

// ApplyDispatchInterestRemoval writes the topics and their applied marker at the authorized revision.
// An exact replay can prove application at a later interest revision while the same scope stands.
func (r *Registry) ApplyDispatchInterestRemoval(ctx context.Context, removal DispatchInterestRemoval, generation string, sent bus.Sent) (bool, error) {
	if !removal.Valid() || generation == "" {
		return false, nil
	}
	row, revision, err := r.readRow(ctx, removal.SessionID, readLeader)
	if missingGuardedInterest(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if current, ready := row.ReachScope(); !ready || current != generation {
		return false, nil
	}
	markers, err := readAppliedInterestRemovals(row.Interest)
	if err != nil {
		return false, err
	}
	if marker, exists := markers[removal.OperationID]; exists {
		return marker.matches(removal, generation), nil
	}
	if revision != removal.InterestRevision || !hasRemovalTopics(row.Topics, removal.Topics) {
		return false, nil
	}
	item := Remove(row.Interest, removal.Topics)
	if !item.Stopped {
		item.UpdatedAt = r.now().UnixMilli()
	}
	markers[removal.OperationID] = removal.appliedMarker(generation)
	item, err = withInterestField(item, appliedInterestRemovalKey, markers)
	if err != nil {
		return false, err
	}
	written, err := r.writeInterestValueAt(ctx, row, item, revision, sent)
	if err != nil || written {
		return written, err
	}
	_, _, applied, err := r.AppliedDispatchInterestRemoval(ctx, removal, generation)
	return applied, err
}

// AppliedDispatchInterestRemoval returns a leader-read row carrying the exact operation's marker.
func (r *Registry) AppliedDispatchInterestRemoval(ctx context.Context, removal DispatchInterestRemoval, generation string) (Interest, uint64, bool, error) {
	item, revision, err := r.RefreshAtLeader(ctx, removal.SessionID)
	if missingGuardedInterest(err) {
		return Interest{}, 0, false, nil
	}
	if err != nil {
		return Interest{}, 0, false, err
	}
	if current, ready := item.ReachScope(); !ready || current != generation {
		return Interest{}, 0, false, nil
	}
	markers, err := readAppliedInterestRemovals(item)
	if err != nil {
		return Interest{}, 0, false, err
	}
	if !markers[removal.OperationID].matches(removal, generation) {
		return Interest{}, 0, false, nil
	}
	return item, revision, true, nil
}

func missingGuardedInterest(err error) bool {
	return errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, ErrMalformedInterest)
}

func hasRemovalTopics(held, requested []string) bool {
	missing := make(map[string]struct{}, len(requested))
	for _, topic := range requested {
		missing[oneInterest(topic)] = struct{}{}
	}
	for _, topic := range held {
		delete(missing, oneInterest(topic))
	}
	return len(missing) == 0
}

func withInterestField(item Interest, key string, value any) (Interest, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return Interest{}, err
	}
	unknown := make(map[string]json.RawMessage, len(item.unknown)+1)
	maps.Copy(unknown, item.unknown)
	unknown[key] = encoded
	item.unknown = unknown
	return item, nil
}

func (r *Registry) writeInterestValueAt(ctx context.Context, previous storedRow, item Interest, revision uint64, sent bus.Sent) (bool, error) {
	encoded, err := encodeInterest(item)
	if err != nil {
		return false, err
	}
	written, epoch, err := r.putInterestAt(ctx, item.SessionID, item, encoded, revision, previous.layout, sent)
	if err != nil || !written.Stored {
		return false, err
	}
	r.recordInterest(storedRow{Interest: item, layout: written.Layout}, written.Revision, epoch, nil)
	return true, nil
}
