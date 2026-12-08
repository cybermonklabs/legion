package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ForceStartSeedOutcome reports what this boot's insertion actually changed.
type ForceStartSeedOutcome string

const (
	ForceStartSeedUnset   ForceStartSeedOutcome = "unset"
	ForceStartSeedWritten ForceStartSeedOutcome = "written"
	ForceStartSeedPresent ForceStartSeedOutcome = "already_present"
)

// SeedForceStartOwner records the deployment configuration's explicit grant before serving.
// An unset owner writes nothing. Concurrent boots and later boots preserve the first grant.
// Changing or unsetting the configuration does not revoke an already recorded grant.
func (s *Store) SeedForceStartOwner(ctx context.Context, person string) (ForceStartSeedOutcome, error) {
	person = model.CanonicalLogin(person)
	if person == "" {
		return ForceStartSeedUnset, nil
	}
	tag, err := s.Pool.Exec(ctx, `
		insert into explicit_scope_grants (person, scope, granted_by)
		values ($1, $2, 'deployment-configuration')
		on conflict (person, scope) where person is not null do nothing
	`, person, model.ScopeForceStart)
	if err != nil {
		return "", fmt.Errorf("seed the deployment owner's force-start grant: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return ForceStartSeedWritten, nil
	}
	return ForceStartSeedPresent, nil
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

// ForceStartGrants lists a bounded page of actual stored rows and their total from
// one snapshot. No credential material is selected.
func (s *Store) ForceStartGrants(ctx context.Context, limit, offset int) ([]model.ForceStartGrant, int, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, fmt.Errorf("open the explicit-grant read: %w", err)
	}
	defer tx.Rollback(ctx)
	var total int
	if err := tx.QueryRow(ctx, `select count(*) from explicit_scope_grants where scope = $1`, model.ScopeForceStart).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count explicit force-start grants: %w", err)
	}
	rows, err := tx.Query(ctx, `
		select g.person, g.token_id::text, t.owner, g.granted_by, g.granted_at
		from explicit_scope_grants g
		left join agent_tokens t on t.id = g.token_id
		where g.scope = $3
		order by g.person nulls last, t.owner, g.token_id
		limit $1 offset $2
	`, limit, offset, model.ScopeForceStart)
	if err != nil {
		return nil, 0, fmt.Errorf("read explicit force-start grants: %w", err)
	}
	defer rows.Close()
	grants := []model.ForceStartGrant{}
	for rows.Next() {
		var grant model.ForceStartGrant
		var person, tokenID, owner *string
		if err := rows.Scan(&person, &tokenID, &owner, &grant.GrantedBy, &grant.GrantedAt); err != nil {
			return nil, 0, fmt.Errorf("read an explicit force-start grant: %w", err)
		}
		if person != nil {
			grant.Holder.Person = *person
		} else {
			grant.Holder.Token = &model.ForceStartGrantToken{Owner: *owner, ID: *tokenID}
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read explicit force-start grants: %w", err)
	}
	return grants, total, nil
}
