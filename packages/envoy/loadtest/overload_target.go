package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const localTargetKind = "local"

var localAllowedDatabases = map[string]bool{
	"dispatch":      true,
	"dispatch_seed": true,
	"postgres":      true,
	"template0":     true,
	"template1":     true,
}

type localTargetProbe interface {
	copyTargetProbe
	dataDirectory(ctx context.Context) (string, error)
}

func (p pgCopyProbe) dataDirectory(ctx context.Context) (string, error) {
	var dir string
	if err := p.pool.QueryRow(ctx, `show data_directory`).Scan(&dir); err != nil {
		return "", fmt.Errorf("read data_directory: %w", err)
	}
	return dir, nil
}

// localCopyTarget is the Postgres that stack.sh started on this machine. A loopback address alone
// names no such server: the Cloud SQL proxy and a port-forward listen there too, and the copy
// rewrites the rows of whatever answers. So the server has to name the stack's own data directory,
// and that directory, read from this machine's disk, has to name the port that was dialled.
type localCopyTarget struct {
	DSN     string
	DataDir string
}

func (t localCopyTarget) targetKind() string          { return localTargetKind }
func (t localCopyTarget) targetDSN() string           { return t.DSN }
func (t localCopyTarget) existingStore() *store.Store { return nil }

func (t localCopyTarget) guard(ctx context.Context, probe copyTargetProbe) (copyTargetInfo, error) {
	refuse := func(format string, args ...any) (copyTargetInfo, error) {
		return copyTargetInfo{}, fmt.Errorf("refusing local target: "+format, args...)
	}
	local, ok := probe.(localTargetProbe)
	if !ok {
		return refuse("the probe cannot read the server's data directory")
	}
	cfg, err := pgx.ParseConfig(t.DSN)
	if err != nil {
		return refuse("the DSN does not parse")
	}
	if err := oneDSNHost(cfg); err != nil {
		return refuse("%w", err)
	}
	host, err := netip.ParseAddr(cfg.Host)
	if err != nil || host != netip.MustParseAddr("127.0.0.1") && host != netip.MustParseAddr("::1") {
		return refuse("the DSN host %q is neither 127.0.0.1 nor ::1", cfg.Host)
	}
	raw, err := local.serverAddr(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if server, err := netip.ParseAddr(raw); err != nil || server != host {
		return refuse("inet_server_addr() is %q, not the DSN host %s: something on this machine passes the connection on to another server", raw, host)
	}
	dir, err := local.dataDirectory(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if err := sameDirectory(dir, t.DataDir); err != nil {
		return refuse("data_directory is %q, and the stack's is %q: %w", dir, t.DataDir, err)
	}
	port, err := postmasterPort(t.DataDir)
	if err != nil {
		return refuse("%w", err)
	}
	if port != cfg.Port {
		return refuse("the postmaster.pid of %s names port %d, and the DSN port %d", t.DataDir, port, cfg.Port)
	}
	databases, err := local.listDatabases(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if err := checkAllowedDatabases(localTargetKind, databases, localAllowedDatabases); err != nil {
		return copyTargetInfo{}, err
	}
	current, err := local.currentDatabase(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if current != "dispatch" && current != "dispatch_seed" {
		return refuse("current_database() is %q, neither dispatch nor dispatch_seed", current)
	}
	version, err := local.serverVersion(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	return copyTargetInfo{Instance: t.DataDir, Tier: localTargetKind, PostgresVersion: version, DatabaseName: current}, nil
}

func sameDirectory(a, b string) error {
	left, err := os.Stat(a)
	if err != nil {
		return err
	}
	right, err := os.Stat(b)
	if err != nil {
		return err
	}
	if !left.IsDir() || !os.SameFile(left, right) {
		return errors.New("they are not one directory of this machine")
	}
	return nil
}

func postmasterPort(dataDir string) (uint16, error) {
	path := filepath.Join(dataDir, "postmaster.pid")
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("no server runs on the stack's data directory: %w", err)
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) < 4 {
		return 0, fmt.Errorf("%s holds %d lines, and its fourth names the port", path, len(lines))
	}
	port, err := strconv.ParseUint(strings.TrimSpace(lines[3]), 10, 16)
	if err != nil {
		return 0, fmt.Errorf("the fourth line of %s, %q, is no port", path, lines[3])
	}
	return uint16(port), nil
}

func localTargetOf(stackPath, database string) (localCopyTarget, error) {
	stack, err := loadStack(stackPath)
	if err != nil {
		return localCopyTarget{}, err
	}
	return localCopyTarget{
		DSN:     fmt.Sprintf("postgres://postgres@127.0.0.1:%d/%s?sslmode=disable", stack.Ports.Postgres, database),
		DataDir: filepath.Join(filepath.Dir(stackPath), "pg", "data"),
	}, nil
}

func runOverloadCopy(args []string) error {
	fs := newCommandFlagSet("overload-copy", "-stack <stack.json> -multiple <n> -recovery-point <time> -out <dir> [-- copy's own flags]",
		"Copies the rig's made-up rows on the Postgres that stack.sh started, as loadgen copy does on a cluster, and writes copy.json.\n"+
			"It refuses every other server: see the local target's three conditions.\nNo Dispatch server may run on the database. Flags after -- go to loadgen copy.")
	stackPath := fs.String("stack", filepath.Join(loadtestRoot(), "stack.json"), "the stack's stack.json, whose directory holds pg/data")
	database := fs.String("database", "dispatch", "dispatch or dispatch_seed")
	multiple := fs.Int("multiple", 0, "how many times each row stands in the copy, the source's own included (required, at least 1)")
	taken := fs.String("recovery-point", "", "RFC 3339 UTC time at which the seed was made: created_at of seed.meta.json (required)")
	out := fs.String("out", "", "directory of copy.json (required)")
	check := fs.Bool("check-target", false, "ask only whether the target is the stack's own Postgres")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	target, err := localTargetOf(*stackPath, *database)
	if err != nil {
		return err
	}
	if *check {
		_, err := copyDatabase(context.Background(), target, copyOptions{CheckTargetOnly: true})
		return err
	}
	if *multiple < 1 || *taken == "" || *out == "" {
		return errors.New("-multiple, -recovery-point and -out are required")
	}
	dsn, err := os.CreateTemp("", "overload-dsn-")
	if err != nil {
		return err
	}
	defer os.Remove(dsn.Name())
	if _, err = dsn.WriteString(target.DSN); err != nil {
		return err
	}
	if err := dsn.Close(); err != nil {
		return err
	}
	// The cluster target here gives the copy's own checks of its options a target to accept; the one
	// that the copy runs on is the local one below.
	_, opts, err := parseCopyCLI(append([]string{"-dsn-file", dsn.Name(), "-target", "incluster", "-namespace", localTargetKind, "-private-projects", "none",
		"-multiple", strconv.Itoa(*multiple), "-recovery-point", *taken, "-out", *out}, fs.Args()...))
	if err != nil {
		return err
	}
	_, err = copyDatabase(context.Background(), target, opts)
	return err
}

func runOverloadCredentials(args []string) error {
	fs := newCommandFlagSet("overload-credentials", "-stack <stack.json> -copy <copy.json> -out <dir>",
		"Makes the replay's throwaway credentials on the Postgres that stack.sh started, as loadgen mix-credentials does on a cluster.")
	stackPath := fs.String("stack", filepath.Join(loadtestRoot(), "stack.json"), "the stack's stack.json, whose directory holds pg/data")
	database := fs.String("database", "dispatch", "dispatch or dispatch_seed")
	copyPath := fs.String("copy", "", "copy.json of the database (required)")
	out := fs.String("out", "", "private directory of the credentials (required)")
	lifetime := fs.Duration("lifetime", 24*time.Hour, "lifetime of the broker tokens")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *copyPath == "" || *out == "" || *lifetime <= 0 || fs.NArg() > 0 {
		return errors.New("-copy and -out are required, -lifetime must be positive, and the command takes flags only")
	}
	target, err := localTargetOf(*stackPath, *database)
	if err != nil {
		return err
	}
	rec, _, err := readCopyRecordPath(*copyPath)
	if err != nil {
		return err
	}
	return mintMixCredentials(context.Background(), target, rec, *out, *lifetime)
}
