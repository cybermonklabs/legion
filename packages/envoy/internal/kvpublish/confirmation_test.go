package kvpublish_test

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
)

type write func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error)

var atRevision = map[string]write{
	"update": func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error) {
		return kvpublish.Update(ctx, conn, subject, []byte("x"), 7)
	},
	"update_with_headers": func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error) {
		return kvpublish.UpdateHeaders(ctx, conn, "KV_MARKS", subject, []byte("x"), nil, 7)
	},
	"delete": func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error) {
		return 0, kvpublish.Delete(ctx, conn, subject, 7)
	},
}

var atNoRevision = map[string]write{
	"put": func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error) {
		return kvpublish.Put(ctx, conn, subject, []byte("x"))
	},
	"remove": func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error) {
		return 0, kvpublish.Remove(ctx, conn, subject)
	},
	"once": func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error) {
		return kvpublish.Once(ctx, conn, "KV_MARKS", subject, "word.1", []byte("x"))
	},
}

func confirmed(stream string, sequence uint64) string {
	return fmt.Sprintf(`{"stream":%q,"seq":%d}`, stream, sequence)
}

func connected(t *testing.T) *nats.Conn {
	t.Helper()
	_, url := testnats.Start(t)
	return testnats.Connect(t, url)
}

func answered(t *testing.T, conn *nats.Conn, do write, answer string) (uint64, error) {
	t.Helper()
	subject := fmt.Sprintf("$KV.MARKS.%x", answer)
	testnats.RespondOn(t, conn, subject, answer)
	return do(testnats.Context(t), conn, subject)
}

func requireStored(t *testing.T, conn *nats.Conn, do write, answer string) {
	t.Helper()
	_, err := answered(t, conn, do, answer)
	require.NoError(t, err, answer)
}

func requireUnknown(t *testing.T, conn *nats.Conn, do write, answer string) {
	t.Helper()
	revision, err := answered(t, conn, do, answer)
	require.True(t, kvpublish.IsOutage(err), "%s ended with %v", answer, err)
	require.NotErrorIs(t, err, jetstream.ErrKeyRevisionMismatch, answer)
	require.Zero(t, revision, answer)
}

func TestAWriteAtARevisionTakesOnlyANumberAboveIt(t *testing.T) {
	t.Parallel()
	for name, do := range atRevision {
		t.Run(name, func(t *testing.T) {
			conn := connected(t)
			requireUnknown(t, conn, do, confirmed("KV_MARKS", 6))
			requireUnknown(t, conn, do, confirmed("KV_MARKS", 7))
			requireStored(t, conn, do, confirmed("KV_MARKS", 8))
		})
	}
}

func TestAWriteToABucketTakesOnlyItsStream(t *testing.T) {
	t.Parallel()
	for _, writes := range []map[string]write{atRevision, atNoRevision} {
		for name, do := range writes {
			t.Run(name, func(t *testing.T) {
				conn := connected(t)
				requireUnknown(t, conn, do, confirmed("ENVOY_NOTIFICATIONS", 8))
				requireUnknown(t, conn, do, confirmed("KV_MARKS_OF_OTHERS", 8))
				requireStored(t, conn, do, confirmed("KV_MARKS", 8))
			})
		}
	}
}

func TestARefusalOfAnotherStreamLeavesTheWriteUnknown(t *testing.T) {
	t.Parallel()
	refusal := func(stream string) string {
		return `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 8"}` + stream + `}`
	}
	for _, writes := range []map[string]write{atRevision, atNoRevision} {
		for name, do := range writes {
			t.Run(name, func(t *testing.T) {
				conn := connected(t)
				requireUnknown(t, conn, do, refusal(`,"stream":"KV_MARKS_OF_OTHERS","seq":0`))
				for _, own := range []string{refusal(`,"stream":"KV_MARKS","seq":0`), refusal("")} {
					_, err := answered(t, conn, do, own)
					require.ErrorIs(t, err, jetstream.ErrKeyRevisionMismatch, own)
					require.False(t, kvpublish.IsOutage(err), own)
				}
			})
		}
	}
}

func TestAWriteThatNamesNoStreamIsNotSent(t *testing.T) {
	t.Parallel()
	writes := maps.Clone(atRevision)
	maps.Copy(writes, atNoRevision)
	writes["update_with_headers"] = func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error) {
		return kvpublish.UpdateHeaders(ctx, conn, "", subject, []byte("x"), nil, 7)
	}
	writes["once"] = func(ctx context.Context, conn *nats.Conn, subject string) (uint64, error) {
		return kvpublish.Once(ctx, conn, "", subject, "word.1", []byte("x"))
	}
	for name, do := range writes {
		t.Run(name, func(t *testing.T) {
			conn := connected(t)
			sent, err := conn.SubscribeSync("mailbox.ses_a")
			require.NoError(t, err)
			_, err = do(testnats.Context(t), conn, "mailbox.ses_a")
			require.ErrorContains(t, err, "names no stream")
			require.False(t, kvpublish.IsOutage(err))
			require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
			waiting, _, err := sent.Pending()
			require.NoError(t, err)
			require.Zero(t, waiting)
		})
	}
}

func TestAnAnswerThatConfirmsNothingLeavesTheWriteUnknown(t *testing.T) {
	t.Parallel()
	for _, writes := range []map[string]write{atRevision, atNoRevision} {
		for name, do := range writes {
			t.Run(name, func(t *testing.T) {
				conn := connected(t)
				for _, answer := range []string{`stored`, `{}`, `{"stream":"KV_MARKS"}`, `{"seq":8}`} {
					requireUnknown(t, conn, do, answer)
				}
			})
		}
	}
}

func TestARefusalOfAnotherStreamLeavesTheWriteUnknown(t *testing.T) {
	const refusal = `{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 6"},"stream":%q,"seq":0}`
	for name, do := range atRevision {
		t.Run(name, func(t *testing.T) {
			conn := connected(t)
			requireUnknown(t, conn, do, fmt.Sprintf(refusal, "KV_MARKS_OF_OTHERS"))
			_, err := answered(t, conn, do, fmt.Sprintf(refusal, "KV_MARKS"))
			require.ErrorIs(t, err, jetstream.ErrKeyRevisionMismatch)
			require.False(t, kvpublish.IsOutage(err), "%v", err)
		})
	}
}
