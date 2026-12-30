package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// scrubRulesCopy is a database with the public project OPEN and with PRVA and PRVB, which only
// -private-projects calls private. PRVB's comment holds the word brindlemoor.
type scrubRulesCopy struct {
	*testing.T
	database *store.Store
}

func openScrubRulesCopy(t *testing.T) scrubRulesCopy {
	t.Helper()
	return scrubRulesCopy{t, storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-scrub-rules-source", Fill: func(ctx context.Context, database *store.Store) error {
		for _, key := range []string{"OPEN", "PRVA", "PRVB"} {
			writeSmallCopySource(t, database, key, 1)
		}
		if t.Failed() {
			return errors.New("the server wrote no source")
		}
		if _, err := database.Pool.Exec(ctx, `update comments set body = 'The brindlemoor stands.' where issue_key = 'PRVB-1'`); err != nil {
			return err
		}
		_, err := database.Pool.Exec(ctx, `insert into people (email, refresh_token, confirmed_at) values ('alice', 'sealed', now())
			on conflict (email) do update set refresh_token = excluded.refresh_token, confirmed_at = excluded.confirmed_at`)
		return err
	}})}
}

func (c scrubRulesCopy) exec(sql string, args ...any) {
	c.Helper()
	if _, err := c.database.Pool.Exec(c.Context(), sql, args...); err != nil {
		c.Fatalf("%s: %v", sql, err)
	}
}

func (c scrubRulesCopy) run(opts copyOptions) error {
	c.Helper()
	_, err := copyDatabase(c.Context(), newStoreTestCopyTarget(c.T, c.database), opts)
	return err
}

// stopAt runs the copy until it first writes table.
func (c scrubRulesCopy) stopAt(table string, opts copyOptions) {
	c.Helper()
	c.exec(`alter table ` + table + ` add constraint loadtest_stop check (false) not valid`)
	if err := c.run(opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		c.Fatalf("the copy to stop at its first write of %s ended with %v", table, err)
	}
	c.exec(`alter table ` + table + ` drop constraint loadtest_stop`)
}

func (c scrubRulesCopy) steps() string {
	c.Helper()
	var steps string
	if err := c.database.Pool.QueryRow(c.Context(), `select coalesce(string_agg(distinct step, ',' order by step), '')
		from public.loadtest_copy_progress where step like 'scrub%'`).Scan(&steps); err != nil {
		c.Fatal(err)
	}
	return steps
}

func (c scrubRulesCopy) dump() string {
	c.Helper()
	return dumpDataAsCopy(c.T, c.Context(), c.database)
}

func scrubRulesOptions() copyOptions {
	return copyOptions{CopyID: "scrub-rules", Multiple: 2, PrivateProjects: []string{"PRVA"}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
}
