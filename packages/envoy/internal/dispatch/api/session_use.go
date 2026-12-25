package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func heldToOneProject(caller ciphertoken.Caller) bool {
	return (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1
}

func (s *server) recordProvenSession(ctx context.Context, caller ciphertoken.Caller) error {
	use := store.SessionUse{Session: caller.Session, Person: caller.Person, Projects: caller.Projects, Broker: true}
	if heldToOneProject(caller) {
		use.Project = caller.Projects[0]
	}
	return s.recordSessionUse(store.WithSystemWork(store.WithoutBeforeCommit(asof.WithoutCut(ctx))), use)
}

func (s *server) recordNamedSession(ctx context.Context, caller model.Actor, session string) error {
	if _, past := asof.CutFrom(ctx); past || credentialProvesSession(caller) {
		return nil
	}
	use := store.SessionUse{Session: session}
	if caller.Owner != nil {
		use.Person = model.CanonicalLogin(*caller.Owner)
	}
	if caller.Credential != nil {
		use.Projects = caller.Credential.Projects
	}
	return s.recordSessionUse(store.WithoutBeforeCommit(ctx), use)
}

func (s *server) recordSessionUse(ctx context.Context, use store.SessionUse) error {
	if s.deps.Store == nil || use.Session == "" || s.sessionRecords.recorded(use) {
		return nil
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var settled bool
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
		var err error
		settled, err = store.RecordSessionUse(ctx, tx, use)
		return err
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if !settled {
		return nil
	}
	s.sessionRecords.mu.Lock()
	defer s.sessionRecords.mu.Unlock()
	s.sessionRecords.remember(use.Session).use = use
	return nil
}

func (records *sessionRecords) recorded(use store.SessionUse) bool {
	records.mu.Lock()
	defer records.mu.Unlock()
	element, held := records.items[use.Session]
	if !held {
		return false
	}
	records.order.MoveToFront(element)
	last := element.Value.(*sessionRecord).use
	return last.Session == use.Session && last.Person == use.Person && last.Project == use.Project &&
		last.Broker == use.Broker && slices.Equal(last.Projects, use.Projects)
}
