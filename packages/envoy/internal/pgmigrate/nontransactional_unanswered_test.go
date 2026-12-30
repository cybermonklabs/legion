package pgmigrate

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unansweredConn struct {
	net.Conn
	lost atomic.Bool
}

func (c *unansweredConn) Read(p []byte) (int, error) {
	if c.lost.Load() {
		return 0, io.ErrUnexpectedEOF
	}
	return c.Conn.Read(p)
}

type afterStatement struct {
	words string
	then  func()
	seen  atomic.Bool
}

func (a *afterStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, a.words) {
		a.seen.Store(true)
	}
	return ctx
}

func (a *afterStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	if a.seen.Load() && a.then != nil {
		a.then()
	}
}

func TestABuildThatWasSentAndNotAnsweredMayHaveLeftAValidIndex(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		atSend     func(*unansweredConn)
		endsBefore bool
		mayBeValid bool
	}{
		{name: "the connection breaks before the answer", atSend: func(conn *unansweredConn) { conn.lost.Store(true) }, mayBeValid: true},
		{name: "the connection breaks before the statement", atSend: func(conn *unansweredConn) { conn.Close() }},
		{name: "the context ends before the statement", endsBefore: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			background := testwait.Context(t)
			config, err := pgx.ParseConfig(testpg.URL(t))
			if err != nil {
				t.Fatal(err)
			}
			ctx, end := context.WithCancel(background)
			defer end()
			var used *unansweredConn
			dial := config.DialFunc
			config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := dial(ctx, network, address)
				if err != nil || used != nil {
					return conn, err
				}
				used = &unansweredConn{Conn: conn}
				return used, nil
			}
			tracer := &afterStatement{words: "left join pg_index i on i.indexrelid = c.oid"}
			if row.endsBefore {
				tracer.then = end
			}
			config.Tracer = tracer
			conn, err := pgx.ConnectConfig(background, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close(context.Background()) })
			if _, err := conn.Exec(background, "create table things (kind text)"); err != nil {
				t.Fatal(err)
			}
			sent := false
			build := IndexBuild{Name: "things_kind build", Schema: "public", Table: "things", Index: "things_kind", Definition: "(kind)"}
			err = Locking{}.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, func() {
				sent = true
				if row.atSend != nil {
					row.atSend(used)
				}
			})
			var mayBeValid *IndexMayBeValidError
			if err == nil || errors.As(err, &mayBeValid) != row.mayBeValid || sent == row.endsBefore {
				t.Errorf("the build returned %v (sent %t), want an error that says the index may be valid = %t", err, sent, row.mayBeValid)
			}
		})
	}
}
