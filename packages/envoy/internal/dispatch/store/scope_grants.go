package store

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SeedForceStartOwner records the deployment configuration's explicit grant before serving.
// An unset owner writes nothing. Concurrent boots and later boots preserve the first grant.
// Changing or unsetting the configuration does not revoke an already recorded grant.
func (s *Store) SeedForceStartOwner(ctx context.Context, person string) error {
	person = model.CanonicalLogin(person)
	if person == "" {
		return nil
	}
	_, err := s.Pool.Exec(ctx, `
		insert into explicit_scope_grants (person, scope, granted_by)
		values ($1, $2, 'deployment-configuration')
		on conflict (person, scope) where person is not null do nothing
	`, person, model.ScopeForceStart)
	if err != nil {
		return fmt.Errorf("seed the deployment owner's force-start grant: %w", err)
	}
	return nil
}

// PersonHoldsForceStart reads the current grant, not a cookie's or broker token's scope snapshot.
func (s *Store) PersonHoldsForceStart(ctx context.Context, person string) (bool, error) {
	var granted bool
	err := s.Pool.QueryRow(ctx, `
		select exists (select 1 from explicit_scope_grants where person = $1 and scope = $2)
	`, model.CanonicalLogin(person), model.ScopeForceStart).Scan(&granted)
	if err != nil {
		return false, fmt.Errorf("read the person's force-start grant: %w", err)
	}
	return granted, nil
}
