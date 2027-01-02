package copyrule

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func Holder(
	ctx context.Context, db Querier, eventID int64, key string, holds func(ctx context.Context, role string) bool,
) (*model.MentionCopyHolder, error) {
	return holder(ctx, db, eventID, key, holds, false)
}

// DeliberateHolder finds the debt that holds a delivery with confirmed deliberate addressing.
func DeliberateHolder(
	ctx context.Context, db Querier, eventID int64, key string, holds func(ctx context.Context, role string) bool,
) (*model.MentionCopyHolder, error) {
	return holder(ctx, db, eventID, key, holds, true)
}

func holder(
	ctx context.Context, db Querier, eventID int64, key string, holds func(ctx context.Context, role string) bool, deliberate bool,
) (*model.MentionCopyHolder, error) {
	prefix, _ := model.OwedDestinationParts(key)
	rows, err := db.Query(ctx, model.MentionCopyRuleSQL, eventID, key, prefix, deliberate)
	if err != nil {
		return nil, fmt.Errorf("read the earlier event that holds event %d's copy for %s: %w", eventID, key, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owed, error) {
		var o owed
		err := row.Scan(&o.roleTopic, &o.by.EventID, &o.by.PublishError)
		return o, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the earlier event that holds event %d's copy for %s: %w", eventID, key, err)
	}
	for _, o := range read {
		if o.roleTopic == "" {
			return &o.by, nil
		}
		_, subject := model.OwedDestinationParts(o.roleTopic)
		if role, ok := subjectnames.RoleClaim(subject); ok && holds != nil && holds(ctx, role) {
			return &o.by, nil
		}
	}
	return nil, nil
}

type owed struct {
	roleTopic string
	by        model.MentionCopyHolder
}
