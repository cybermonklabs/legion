package outbox

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type postSchema struct {
	witness  model.AttemptWitness
	keyForms bool
}

func readWitness(ctx context.Context, database *store.Store, q store.Queryer) (model.AttemptWitness, error) {
	stored, err := database.HasColumn(ctx, q, "message_deliveries", "comment_target")
	return model.AttemptWitness(stored), err
}

func readPostSchema(ctx context.Context, database *store.Store, q store.Queryer) (postSchema, error) {
	witness, err := readWitness(ctx, database, q)
	if err != nil {
		return postSchema{}, err
	}
	keyForms, err := database.HasColumn(ctx, q, "comments", "send_key_form")
	if err != nil {
		return postSchema{}, err
	}
	return postSchema{witness: witness, keyForms: keyForms}, nil
}

func (s postSchema) keyFormSQL(comment string) string {
	if !s.keyForms {
		return `''`
	}
	return `coalesce(` + comment + `.send_key_form, '')`
}

func (s postSchema) sendFactsSQL(attempt string) string {
	return model.CommentSendFactsSQL(s.witness, s.keyForms, attempt)
}

func writeAttempts(ctx context.Context, database *store.Store, write func(pgx.Tx, model.AttemptWitness) error) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
			return err
		}
		w, err := readWitness(ctx, database, tx)
		if err != nil {
			return err
		}
		return write(tx, w)
	})
}
