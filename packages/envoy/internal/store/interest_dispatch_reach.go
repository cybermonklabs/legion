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
	appliedInterestRemovalKey = "dispatch_applied_interest_removals"
	dispatchDocumentPrefix    = "notifications.dispatch.document."
)

// ErrInterestScopeChanged means the interest row no longer holds the generation being settled.
var ErrInterestScopeChanged = errors.New("the interest record's recipient scope changed")

var dispatchProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

type interestScope struct {
	Generation         string `json:"generation"`
	Ready              bool   `json:"ready"`
	PreviousGeneration string `json:"previous_generation,omitempty"`
}

func readInterestScope(item Interest) interestScope {
	var scope interestScope
	if raw := item.unknown[interestScopeKey]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &scope); err != nil {
			return interestScope{}
		}
	}
	return scope
}

// ReachScope reports the row's scope generation and whether its registration facts are settled.
func (item Interest) ReachScope() (generation string, ready bool) {
	scope := readInterestScope(item)
	return scope.Generation, scope.Generation != "" && scope.Ready
}

// BeginInterestScope advances the interest fence before the writer changes the session's scope.
// A pending generation is held until that writer settles it or proves its change had no effect.
// A missing or unreadable row has no usable fence and must be created by registration first.
func (r *Registry) BeginInterestScope(ctx context.Context, sessionID string, sent bus.Sent) (string, error) {
	scope := interestScope{Generation: id.New()}
	for range interestWriteAttempts {
		row, revision, err := r.readRow(ctx, sessionID, readLeader)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, ErrMalformedInterest):
			return "", nil
		case err != nil:
			return "", err
		}
		previous := readInterestScope(row.Interest)
		if previous.Generation != "" && !previous.Ready {
			return "", ErrInterestScopeChanged
		}
		scope.PreviousGeneration = previous.Generation
		item, err := withInterestField(row.Interest, interestScopeKey, scope)
		if err != nil {
			return "", err
		}
		written, err := r.writeInterestValueAt(ctx, row, item, revision, sent)
		if err != nil {
			if ctx.Err() == nil {
				current, _, readErr := r.RefreshAtLeader(ctx, sessionID)
				if readErr == nil && readInterestScope(current) == scope {
					return scope.Generation, nil
				}
			}
			return "", err
		}
		if written {
			return scope.Generation, nil
		}
	}
	return "", ErrInterestScopeChanged
}

// SettleInterestScope makes the same generation ready after its bound scope facts are stored.
// Applied removals from the previous generation can no longer be acknowledged after this write.
func (r *Registry) SettleInterestScope(ctx context.Context, sessionID, generation string, sent bus.Sent) error {
	return r.finishInterestScope(ctx, sessionID, generation, true, sent)
}

// CancelInterestScope restores the preceding fence after the caller proves its write had no effect.
func (r *Registry) CancelInterestScope(ctx context.Context, sessionID, generation string, sent bus.Sent) error {
	return r.finishInterestScope(ctx, sessionID, generation, false, sent)
}

func (r *Registry) finishInterestScope(ctx context.Context, sessionID, generation string, settle bool, sent bus.Sent) error {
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
		scope := readInterestScope(row.Interest)
		if scope.Generation != generation {
			return ErrInterestScopeChanged
		}
		if scope.Ready {
			if !settle {
				return ErrInterestScopeChanged
			}
			return nil
		}
		if settle {
			scope = interestScope{Generation: generation, Ready: true}
		} else {
			scope = interestScope{Generation: scope.PreviousGeneration, Ready: scope.PreviousGeneration != ""}
		}
		item, err := withInterestField(row.Interest, interestScopeKey, scope)
		if err != nil {
			return err
		}
		if settle {
			delete(item.unknown, appliedInterestRemovalKey)
		}
		written, err := r.writeInterestValueAt(ctx, row, item, revision, sent)
		if err != nil || written {
			return err
		}
	}
	return ErrInterestScopeChanged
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
