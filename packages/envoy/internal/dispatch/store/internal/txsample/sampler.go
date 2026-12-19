// Package txsample reads, for the class census, what a backend holds between its statements. Only
// test harnesses import it: the server never samples.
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

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

// sampleSQL reads the backend whose pid is $1: whether it holds a transaction ID, which it does
// once it holds the granted ExclusiveLock on a transactionid that a backend takes on its own
// transaction ID (a lock it holds on another transaction's ID, taken to wait for that transaction,
// is a ShareLock), and its granted relation, tuple and advisory locks. The relation names are this
// connection's database's, which is the observed backend's. A relation the observed transaction
// created and has not committed is in no pg_class this connection reads: its lock comes back
// unresolved, with no name or kind, and its OID in the identity.
const sampleSQL = txrecord.CensusComment + `
	select exists (
	           select from pg_catalog.pg_locks x
	           where x.pid = $1 and x.granted and x.locktype = 'transactionid' and x.mode = 'ExclusiveLock'),
	       coalesce(l.locktype, ''), coalesce(l.mode, ''),
	       coalesce(c.relname::text, ''), coalesce(c.relkind::text, ''),
	       concat_ws('/', l.database, l.relation, l.page, l.tuple, l.classid, l.objid, l.objsubid),
	       l.relation is not null and c.oid is null
	from (select 1) as present
	left join pg_catalog.pg_locks l on l.pid = $1 and l.granted and l.locktype in ('relation', 'tuple', 'advisory')
	left join pg_catalog.pg_class c on c.oid = l.relation
	order by 2, 3, 4, 5, 6`

// closeBound bounds Release's wait for the server to end a connection's backend.
const closeBound = 30 * time.Second

// ApplicationName is the application_name of each connection of the census's own, so a reader of
// pg_stat_activity tells it from the store's connections, whose settings it otherwise takes.
const ApplicationName = "dispatch class census"

// Sampler reads an observed backend from connections of its own, one to each database it has
// observed: pg_locks is the server's, but a relation's name is in its own database's pg_class. A
// sample sends nothing on the connection it observes, so the census cannot change what a test's
// transaction does there.
type Sampler struct {
	mu    sync.Mutex
	conns map[database]*sampleConn
}

// database names one database of one server.
type database struct {
	host string
	port uint16
	name string
}

func databaseOf(config *pgx.ConnConfig) database {
	return database{host: config.Host, port: config.Port, name: config.Database}
}

// sampleConn is the one connection to a database, which its samples take one at a time.
type sampleConn struct {
	mu     sync.Mutex
	conn   *pgx.Conn
	closed bool
}

// New returns a sampler that holds no connection yet.
func New() *Sampler { return &Sampler{conns: make(map[database]*sampleConn)} }

// Sample reads what the backend behind observed holds, through the sampler's connection to
// observed's database, which it opens with observed's configuration when it holds none.
func (s *Sampler) Sample(ctx context.Context, observed *pgx.Conn) (bool, []txrecord.Lock, error) {
	config := observed.Config()
	pid := int32(observed.PgConn().PID())
	for {
		c := s.connTo(databaseOf(config))
		c.mu.Lock()
		if c.closed {
			// Release closed it after this sample took it from the map: the next one is new.
			c.mu.Unlock()
			continue
		}
		held := c.conn != nil && !c.conn.IsClosed()
		xid, locks, err := c.sample(ctx, config, pid)
		if err != nil && held && ctx.Err() == nil && c.endedByServer(ctx, err) {
			// A test can end every other backend of its database (pg_terminate_backend), the
			// census's own among them. That connection is no part of what the census observes, so
			// a new one samples again.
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

// endedByServer reports whether err shows that the server ended the census's connection, and
// closes that connection if so. A FATAL answer, such as a terminated backend's (57P01), ends the
// session before pgx has read the end of the stream, and pgx closes a connection whose socket the
// server closed.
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
		// The observed connection's settings, without its hooks and under a name of its own: the
		// census's statements are no store's, so no store tracer counts them, no notice handler
		// reads them, and a count of sessions by the store's application_name leaves this one out.
		// It dials the server itself, not through the observed connection's dialer, which a test
		// can wrap to cut its own connections (commitfaulttest): a cut there must not end the census's.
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

// Release closes the sampler's connection to the database config names, if it holds one, and
// returns once the server has ended that connection's backend. A later sample there opens a new one.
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

// Close releases every connection the sampler holds.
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

// dialServer dials as pgconn's default dialer does.
var dialServer = (&net.Dialer{}).DialContext

// closeAndWait ends conn and returns once the server has closed its end. pgx's Close sends
// Terminate and closes the socket at once, and the backend ends a moment later, while a copy of
// the database, a drop of it, or a check of its sessions can already be reading it.
func closeAndWait(conn *pgx.Conn) error {
	hijacked, err := conn.PgConn().Hijack()
	if err != nil {
		return conn.Close(context.Background())
	}
	return terminate(hijacked.Conn, closeBound)
}

// terminate sends Terminate on conn, returns once the server has closed its end or within bound,
// and closes conn. A backend that reads Terminate leaves pg_stat_activity and the proc array before
// it closes its socket (proc_exit runs the shared-memory exits before the process exits), so the
// end of the stream is the moment no session of the census's is connected there any longer. A
// reset, on the write or on the read after it, is the same moment come earlier: the server's end
// was closed before it read Terminate, as a drop of the database with force or a terminated backend
// leaves it, and a backend closes its socket only as it exits.
func terminate(conn net.Conn, bound time.Duration) error {
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(bound)); err != nil {
		return err
	}
	// The Terminate message: its type byte, and its length, which counts only itself.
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

// serverReset reports whether err is the peer's reset of the connection: ECONNRESET, or EPIPE on a
// write after one.
func serverReset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}
