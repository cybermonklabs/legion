package txsample

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

const sampleSQL = txrecord.CensusComment + `
	select exists (
	           select from pg_catalog.pg_locks x
	           where x.pid = $1 and x.granted and x.locktype = 'transactionid' and x.mode = 'ExclusiveLock'),
	       coalesce(l.locktype, ''), coalesce(l.mode, ''),
	       coalesce(c.relname::text, ''), coalesce(c.relkind::text, ''),
	       concat_ws('/', l.database, l.relation, l.page, l.tuple, l.classid, l.objid, l.objsubid),
	       l.relation is not null and c.oid is null
	from (select 1) as present
	left join pg_catalog.pg_locks l on l.pid = $1 and l.granted and l.locktype in ('relation', 'tuple', 'advisory')` + advisorystore.WithoutRequestKeyHolder + `
	left join pg_catalog.pg_class c on c.oid = l.relation
	order by 2, 3, 4, 5, 6`

const closeBound = 30 * time.Second

const ApplicationName = "dispatch class census"

type Sampler struct {
	mu    sync.Mutex
	conns map[database]*sampleConn
}

type database struct {
	host string
	port uint16
	name string
}

func databaseOf(config *pgx.ConnConfig) database {
	return database{host: config.Host, port: config.Port, name: config.Database}
}

type sampleConn struct {
	mu     sync.Mutex
	conn   *pgx.Conn
	closed bool
}

func New() *Sampler { return &Sampler{conns: make(map[database]*sampleConn)} }

func (s *Sampler) Sample(ctx context.Context, observed *pgx.Conn) (bool, []txrecord.Lock, error) {
	config := observed.Config()
	pid := int32(observed.PgConn().PID())
	for {
		c := s.connTo(databaseOf(config))
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			continue
		}
		held := c.conn != nil && !c.conn.IsClosed()
		xid, locks, err := c.sample(ctx, config, pid)
		if err != nil && held && ctx.Err() == nil && c.endedByServer(ctx, err) {
			xid, locks, err = c.sample(ctx, config, pid)
		}
		c.mu.Unlock()
		return xid, locks, err
	}
}

func (s *Sampler) connTo(key database) *sampleConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.conns[key]
	if c == nil {
		c = new(sampleConn)
		s.conns[key] = c
	}
	return c
}

func (c *sampleConn) endedByServer(ctx context.Context, err error) bool {
	var pgErr *pgconn.PgError
	if !c.conn.IsClosed() && !(errors.As(err, &pgErr) && pgErr.Severity == "FATAL") {
		return false
	}
	_ = c.conn.Close(ctx)
	return true
}

func (c *sampleConn) sample(ctx context.Context, config *pgx.ConnConfig, pid int32) (bool, []txrecord.Lock, error) {
	if c.conn == nil || c.conn.IsClosed() {
		config.DialFunc = dialServer
		config.Tracer = nil
		config.OnNotice = nil
		config.OnNotification = nil
		if config.RuntimeParams == nil {
			config.RuntimeParams = make(map[string]string)
		}
		config.RuntimeParams["application_name"] = ApplicationName
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			return false, nil, fmt.Errorf("connect the census's own connection: %w", err)
		}
		c.conn = conn
	}
	rows, err := c.conn.Query(ctx, sampleSQL, pid)
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()
	var xid bool
	var locks []txrecord.Lock
	for rows.Next() {
		var lock txrecord.Lock
		if err := rows.Scan(&xid, &lock.Type, &lock.Mode, &lock.Relation, &lock.RelKind, &lock.Identity, &lock.Unresolved); err != nil {
			return false, nil, err
		}
		if lock.Type != "" {
			locks = append(locks, lock)
		}
	}
	return xid, locks, rows.Err()
}

func (s *Sampler) Release(config *pgx.ConnConfig) error {
	key := databaseOf(config)
	s.mu.Lock()
	c := s.conns[key]
	delete(s.conns, key)
	s.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.close()
}

func (s *Sampler) Close() error {
	s.mu.Lock()
	conns := s.conns
	s.conns = make(map[database]*sampleConn)
	s.mu.Unlock()
	var errs []error
	for _, c := range conns {
		errs = append(errs, c.close())
	}
	return errors.Join(errs...)
}

func (c *sampleConn) close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.conn == nil || c.conn.IsClosed() {
		return nil
	}
	return closeAndWait(c.conn)
}

var dialServer = (&net.Dialer{}).DialContext

func closeAndWait(conn *pgx.Conn) error {
	hijacked, err := conn.PgConn().Hijack()
	if err != nil {
		return conn.Close(context.Background())
	}
	return terminate(hijacked.Conn, closeBound)
}

func terminate(conn net.Conn, bound time.Duration) error {
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(bound)); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{'X', 0, 0, 0, 4}); err != nil {
		if serverReset(err) {
			return nil
		}
		return fmt.Errorf("send Terminate on the census's own connection: %w", err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil && !serverReset(err) {
		return fmt.Errorf("wait for the server to end the census's own connection: %w", err)
	}
	return nil
}

func serverReset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}
