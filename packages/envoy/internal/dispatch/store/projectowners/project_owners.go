package projectowners

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type OwnerGiver func(ctx context.Context, tx pgx.Tx, key, owner string) (committed func(), err error)

func EnsureProjectOwners(ctx context.Context, pool *store.Pool, fallback string, give OwnerGiver) error {
	if fallback != "" {
		var full bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from people where email = $1 and member_kind = 'full')`, fallback).Scan(&full); err != nil {
			return fmt.Errorf("read whether DISPATCH_PROJECT_OWNER_FALLBACK names a full member: %w", err)
		}
		if full {
			ownerless, err := ownerlessProjects(ctx, pool)
			if err != nil {
				return err
			}
			ctx := store.WithBackgroundPass(ctx)
			for _, key := range ownerless {
				var committed func()
				if err := pool.InBackground(ctx, store.BackgroundStep{
					Name: "project-owners", Subject: key, Hold: -1, OutsidePlaces: true,
					Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
						return store.LockOwner(ctx, tx, store.ProjectOwner(key))
					},
					Work: func(ctx context.Context, tx pgx.Tx) (err error) {
						committed, err = give(ctx, tx, key, fallback)
						return err
					},
				}); err != nil {
					return fmt.Errorf("give project %s to the person DISPATCH_PROJECT_OWNER_FALLBACK names: %w", key, err)
				}
				if committed != nil {
					committed()
				}
			}
		}
	}
	stranded, err := ownerlessProjects(ctx, pool)
	if err != nil {
		return err
	}
	if len(stranded) == 0 {
		return nil
	}
	because := "DISPATCH_PROJECT_OWNER_FALLBACK is not set"
	if fallback != "" {
		because = "DISPATCH_PROJECT_OWNER_FALLBACK names no full member who has signed in"
	}
	return fmt.Errorf("%d project(s) have no owner, because each one's default assignee never signed in, and %s: %s. "+
		"Set DISPATCH_PROJECT_OWNER_FALLBACK to the email of a full member who has signed in, and that person becomes "+
		"their owner at the next run of `envoy-dispatch migrate`; or give each one an owner with `envoy-dispatch project-owner <KEY> <email>`",
		len(stranded), because, strings.Join(stranded, ", "))
}

func ownerlessProjects(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `select key from projects where owner is null order by key`)
	if err != nil {
		return nil, fmt.Errorf("read the projects with no owner: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects with no owner: %w", err)
	}
	return keys, nil
}
