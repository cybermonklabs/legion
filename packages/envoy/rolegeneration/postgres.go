package rolegeneration

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	rdsauth "github.com/aws/aws-sdk-go-v2/feature/rds/auth"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/pgdsn"
)

// AddressSetting names the address in an error about it, in place of the address itself, which can hold a credential.
const AddressSetting = "the generation authority's address"

// WriterRole is the role that the authority's tables grant to: it reads both tables, inserts versions and moves the
// pointer, and nothing more. The setup makes it, NOLOGIN, before the tables are made, and grants it to the role
// service's database user; the user that makes the tables owns them.
const WriterRole = "role_generation_writer"

// postgresSchema makes the authority's tables in the database's current schema where they are missing, and changes
// nothing where they exist. Versions are append-only: the server gives each its token and its creation time, and a
// trigger refuses every update, delete and truncate of them, the owner's included. The one row of
// role_generation_current names the current version.
const postgresSchema = `DO $do$
BEGIN
	IF to_regclass('role_generation_current') IS NULL THEN
		CREATE TABLE role_generation_versions (
			token uuid PRIMARY KEY,
			body bytea NOT NULL,
			created timestamptz NOT NULL DEFAULT clock_timestamp()
		);
		CREATE TABLE role_generation_current (
			one boolean PRIMARY KEY DEFAULT true CHECK (one),
			token uuid NOT NULL UNIQUE REFERENCES role_generation_versions (token)
		);
		CREATE FUNCTION role_generation_versions_append_only() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			RAISE EXCEPTION 'role_generation_versions is append-only';
		END
		$fn$;
		CREATE TRIGGER role_generation_versions_append_only
			BEFORE UPDATE OR DELETE OR TRUNCATE ON role_generation_versions
			FOR EACH STATEMENT EXECUTE FUNCTION role_generation_versions_append_only();
		GRANT SELECT, INSERT ON role_generation_versions TO ` + WriterRole + `;
		GRANT SELECT, UPDATE (token) ON role_generation_current TO ` + WriterRole + `;
	END IF;
END
$do$`

const (
	postgresCurrent = `SELECT v.token::text, v.body, v.created
FROM role_generation_current c JOIN role_generation_versions v ON v.token = c.token`
	postgresAt     = `SELECT token::text, body, created FROM role_generation_versions WHERE token = $1::uuid`
	postgresCreate = `WITH placed AS (
	INSERT INTO role_generation_current (token) VALUES (gen_random_uuid()) ON CONFLICT DO NOTHING RETURNING token
), version AS (
	INSERT INTO role_generation_versions (token, body) SELECT token, $1 FROM placed RETURNING token, created
)
SELECT token::text, created FROM version`
	postgresReplace = `WITH moved AS (
	UPDATE role_generation_current SET token = gen_random_uuid() WHERE token = $1::uuid RETURNING token
), version AS (
	INSERT INTO role_generation_versions (token, body) SELECT token, $2 FROM moved RETURNING token, created
)
SELECT token::text, created FROM version`
	postgresSchemaLock = `SELECT pg_advisory_xact_lock(hashtextextended('rolegeneration schema', 0))`
)

const (
	undefinedTable       = "42P01"
	uniqueViolation      = "23505"
	serializationFailure = "40001"
)

// Postgres is the Backend of one database's role_generation tables. A version's token is a UUID that the server draws
// with gen_random_uuid(), and its creation time is the server's clock_timestamp() when it was written. Each read and
// each write is one statement in a READ COMMITTED transaction of its own, whatever the database's default.
type Postgres struct {
	pool    *pgxpool.Pool
	dsn     string
	address string
}

func openPostgres(ctx context.Context, dsn string) (*Postgres, func() error, error) {
	if err := pgdsn.Refusal(AddressSetting, dsn); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrInvalidURI, err)
	}
	if pgdsn.URLHasPassword(dsn) {
		return nil, nil, fmt.Errorf("%w: it holds a password; name a password file with passfile=<path> instead", ErrInvalidURI)
	}
	iam, err := pgdsn.RDSIAM(AddressSetting, dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrInvalidURI, err)
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, nil, pgdsn.ConnectError(AddressSetting, dsn, err)
	}
	if iam {
		aws, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("rolegeneration: load the AWS configuration for an RDS IAM sign-in: %w", err)
		}
		if aws.Region == "" {
			return nil, nil, errors.New("rolegeneration: signing in to the database by RDS IAM token needs an AWS region (AWS_REGION, AWS_DEFAULT_REGION or the shared AWS config), and none is set")
		}
		config.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
			token, err := rdsauth.BuildAuthToken(ctx, net.JoinHostPort(cc.Host, strconv.Itoa(int(cc.Port))), aws.Region, cc.User, aws.Credentials)
			if err != nil {
				return fmt.Errorf("mint the sign-in token for database user %s at %s: %w", cc.User, cc.Host, err)
			}
			cc.Password = token
			return nil
		}
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, nil, pgdsn.ConnectError(AddressSetting, dsn, err)
	}
	p := NewPostgres(pool)
	p.dsn = dsn
	return p, func() error { pool.Close(); return nil }, nil
}

// NewPostgres is the Backend of the role_generation tables in the database that pool reaches.
func NewPostgres(pool *pgxpool.Pool) *Postgres {
	c := pool.Config().ConnConfig
	address := "postgres://" + c.User + "@" + net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port))) + "/" + c.Database
	return &Postgres{pool: pool, dsn: address, address: address}
}

func (p *Postgres) Address() string { return p.address }

// MakeStore makes the authority's tables where they are missing, owned by the user it signs in as, and grants
// WriterRole what the role service needs. It changes nothing where they exist.
func (p *Postgres) MakeStore(ctx context.Context) error {
	err := p.inTransaction(ctx, pgx.ReadWrite, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, postgresSchemaLock); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, postgresSchema)
		return err
	})
	if err != nil {
		return fmt.Errorf("make the authority's tables: %w", pgdsn.ConnectError(AddressSetting, p.dsn, err))
	}
	return nil
}

func (p *Postgres) Current(ctx context.Context) (Version, error) {
	v, err := p.read(ctx, postgresCurrent)
	if errors.Is(err, pgx.ErrNoRows) {
		return Version{}, fmt.Errorf("%w: no version is current", ErrNoObject)
	}
	return v, err
}

func (p *Postgres) At(ctx context.Context, token string) (Version, error) {
	if err := postgresToken(token); err != nil {
		return Version{}, err
	}
	v, err := p.read(ctx, postgresAt, token)
	if errors.Is(err, pgx.ErrNoRows) {
		return Version{}, fmt.Errorf("%w: no version has token %s", ErrNoObject, token)
	}
	return v, err
}

func (p *Postgres) read(ctx context.Context, query string, args ...any) (Version, error) {
	var v Version
	err := p.inTransaction(ctx, pgx.ReadOnly, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, query, args...).Scan(&v.Token, &v.Raw, &v.Created)
	})
	switch {
	case isCode(err, undefinedTable):
		return Version{}, fmt.Errorf("%w: the database holds no role_generation tables", ErrNoObject)
	case errors.Is(err, pgx.ErrNoRows):
		return Version{}, err
	case err != nil:
		return Version{}, pgdsn.ConnectError(AddressSetting, p.dsn, err)
	}
	return v, nil
}

func (p *Postgres) Create(ctx context.Context, raw []byte) (Version, error) {
	return p.write(ctx, raw, postgresCreate, raw)
}

func (p *Postgres) Replace(ctx context.Context, token string, raw []byte) (Version, error) {
	if err := postgresToken(token); err != nil {
		return Version{}, err
	}
	return p.write(ctx, raw, postgresReplace, token, raw)
}

func (p *Postgres) write(ctx context.Context, raw []byte, statement string, args ...any) (Version, error) {
	v := Version{Raw: raw}
	err := p.inTransaction(ctx, pgx.ReadWrite, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, statement, args...).Scan(&v.Token, &v.Created)
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Version{}, fmt.Errorf("%w: another version is current", ErrPrecondition)
	case isCode(err, uniqueViolation), isCode(err, serializationFailure):
		return Version{}, fmt.Errorf("%w: %w", ErrPrecondition, pgdsn.ConnectError(AddressSetting, p.dsn, err))
	case err != nil:
		return Version{}, pgdsn.ConnectError(AddressSetting, p.dsn, err)
	}
	return v, nil
}

func (p *Postgres) inTransaction(ctx context.Context, mode pgx.TxAccessMode, f func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, p.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: mode}, f)
}

func isCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

func postgresToken(token string) error {
	if id, err := uuid.Parse(token); err != nil || id.String() != token {
		return fmt.Errorf("%q is no token of a Postgres authority", token)
	}
	return nil
}
