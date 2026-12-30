package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// dumpCountsSQL also runs under psql, on a restored dump that nobody copies, so what a dump must hold
// is said in the file alone and the copy only obeys its last line.
//
//go:embed dump-counts.sql
var dumpCountsSQL string

var psqlCommandLine = regexp.MustCompile(`(?m)^\\.*$`)

type dumpCounts struct {
	Holds           bool          `json:"holds"`
	Refusals        []dumpRefusal `json:"refusals,omitempty"`
	PrivateProjects int64         `json:"private_projects"`
	PrivateLogins   struct {
		ColumnsRead int              `json:"columns_read"`
		Absent      []string         `json:"absent"`
		NotPublic   int64            `json:"not_public"`
		Places      map[string]int64 `json:"places"`
	} `json:"private_logins"`
	UnreadableVersions struct {
		Read       int64    `json:"read"`
		Unreadable int64    `json:"unreadable"`
		IDs        []string `json:"ids,omitempty"`
	} `json:"unreadable_versions"`
	AuthorOnly struct {
		Nodes              map[string]int64 `json:"nodes"`
		IssuesAndDocuments int64            `json:"issues_and_documents"`
		Asks               int64            `json:"asks"`
		Comments           int64            `json:"comments"`
	} `json:"author_only"`
	VersionPass struct {
		State  string `json:"state"`
		Packed *int64 `json:"packed"`
	} `json:"version_pass"`
}

type dumpRefusal struct {
	Count  string `json:"count"`
	Reason string `json:"reason"`
	Repair string `json:"repair"`
}

// countDump runs on a connection of its own, since the settings that tell the file what this copy
// scrubs would stay on a connection of the pool.
func countDump(ctx context.Context, pool *store.Pool, named []string, logger *log.Logger) (*dumpCounts, error) {
	cfg := pool.Config().ConnConfig.Copy()
	cfg.RuntimeParams["dump_counts.named_projects"] = strings.Join(named, ",")
	cfg.RuntimeParams["dump_counts.version_ids"] = "on"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to count the restored dump: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	results, err := conn.PgConn().Exec(ctx, psqlCommandLine.ReplaceAllString(dumpCountsSQL, "")).ReadAll()
	if err != nil {
		if refused := store.ReadSQLState(err).PgError(); refused != nil {
			err = fmt.Errorf("SQLSTATE %s", refused.Code)
		}
		return nil, fmt.Errorf("count the restored dump (dump-counts.sql): %w", err)
	}
	var lines []string
	for _, result := range results {
		for _, row := range result.Rows {
			lines = append(lines, string(row[len(row)-1]))
		}
	}
	if len(lines) == 0 {
		return nil, errors.New("count the restored dump (dump-counts.sql): it printed no last line")
	}
	last := len(lines) - 1
	for _, line := range lines[:last] {
		logger.Printf("restored dump: %s", line)
	}
	var counts dumpCounts
	if err := json.Unmarshal([]byte(lines[last]), &counts); err != nil {
		return nil, fmt.Errorf("read the last line of dump-counts.sql: %w", err)
	}
	return &counts, nil
}

func (c *dumpCounts) refusal() error {
	if c.Holds {
		return nil
	}
	lines := []string{"the restored dump does not hold, so nothing was copied (dump-counts.sql):"}
	for _, r := range c.Refusals {
		lines = append(lines, r.Reason+": "+r.Repair)
	}
	if ids := c.UnreadableVersions.IDs; len(ids) > 0 {
		lines = append(lines, "versions that cannot be read, 20 at most: "+strings.Join(ids, ", "))
	}
	return errors.New(strings.Join(lines, "\n"))
}

// requireDumpCounts refuses a copy whose dump does not hold. A copy that goes on is judged by the counts
// that its first start recorded: the file judges a dump, and a scrub that has begun has already replaced
// logins in private rows. A copy whose scrub began before copies recorded any goes on without them, since
// requireScrubIdentity lets it go on with the rules that its scrub began with and no others.
func (p copyProgress) requireDumpCounts(ctx context.Context, opts copyOptions, rec *copyRecord, logger *log.Logger) (*dumpCounts, error) {
	if !opts.CountDump {
		return nil, nil
	}
	if rec != nil {
		if rec.DumpCounts != nil {
			return rec.DumpCounts, nil
		}
		begun, err := p.done(ctx, copyStepScrubRules, "", 0)
		if err != nil {
			return nil, err
		}
		if begun {
			logger.Printf("copy %s began its scrub without the counts of its dump (dump-counts.sql) and goes on without them", rec.CopyID)
			return nil, nil
		}
	}
	counts, err := countDump(ctx, p.pool, opts.PrivateProjects, logger)
	if err != nil {
		return nil, err
	}
	if err := counts.refusal(); err != nil {
		return nil, err
	}
	if rec != nil {
		rec.DumpCounts = counts
	}
	return counts, nil
}
