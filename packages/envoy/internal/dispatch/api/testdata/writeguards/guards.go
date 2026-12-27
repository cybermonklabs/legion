package writeguards

import (
	"context"
	"net/http"
	"time"

	aisdk "github.com/grafana/ai-sdk"
	"github.com/grafana/ai-sdk/provider"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type reader interface{ Fetch() }

type externalReader struct{}

func (externalReader) Fetch() { _, _ = http.Get("https://example.invalid") }

func ExternalInTransaction(ctx context.Context, db *store.Pool, files files.Store, r reader) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	fetch := http.Get
	_, _ = fetch("https://example.invalid")
	_ = files.Put(ctx, "hash", "text/plain", nil)
	r.Fetch()
	return tx.Commit(ctx)
}

func StreamTextInTransaction(ctx context.Context, db *store.Pool, model provider.LanguageModel, opts ...aisdk.StreamOption) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_ = aisdk.StreamText(ctx, model, opts...)
	return tx.Commit(ctx)
}

func BatchExternalInTransaction(ctx context.Context, db *store.Pool) error {
	batch := &pgx.Batch{}
	queued := batch.Queue("select 1")
	queued.QueryRow(func(pgx.Row) error {
		response, err := http.DefaultClient.Get("https://example.invalid")
		if response != nil {
			_ = response.Body.Close()
		}
		return err
	})
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func LocalNATSConfiguration(ctx context.Context, db *store.Pool, client *bus.Client) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_ = client.RequestWait()
	_ = natsgo.PublishAsyncTimeout(time.Second)
	return tx.Commit(ctx)
}

func NATSInTransaction(ctx context.Context, db *store.Pool, conn *natsgo.Conn) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, _ = conn.RequestWithContext(ctx, "fixture", nil)
	_ = conn.Publish("fixture", nil)
	return tx.Commit(ctx)
}

type unrelatedNATSNames struct{}

func (unrelatedNATSNames) RequestWait() { _, _ = http.Get("https://example.invalid") }

func (unrelatedNATSNames) PublishAsyncTimeout() { _, _ = http.Get("https://example.invalid") }

func SameNamedNATSMethods(ctx context.Context, db *store.Pool, client unrelatedNATSNames) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	client.RequestWait()
	client.PublishAsyncTimeout()
	return tx.Commit(ctx)
}

func AfterTransaction(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	_, _ = http.Get("https://example.invalid")
	return nil
}
