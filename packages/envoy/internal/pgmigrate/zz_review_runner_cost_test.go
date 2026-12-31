package pgmigrate

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/testpg"
)

func TestCompareMigrationRunnerWork(t *testing.T) {
	t.Run("trigger-matching", func(t *testing.T) {
		texts := append(migrationTexts(t, driverMigrations, ""), migrationTexts(t, driverCipherMigrations, "cipher/")...)
		texts = append(texts, keyedEdgeTexts...)
		var corpus []matchText
		for _, source := range texts {
			var sql strings.Builder
			readMigration(source.text, &sql, nil, false)
			corpus = append(corpus, keyedMatchText(sql.String()))
		}
		old := func(text matchText) [][]string { return text.findAllSubmatch(createTriggerPattern) }
		guarded := func(text matchText) [][]string {
			if text.ascii && !strings.Contains(text.folded, "trigger") {
				return nil
			}
			return old(text)
		}
		skipped := 0
		for i, text := range corpus {
			if !reflect.DeepEqual(old(text), guarded(text)) {
				t.Fatalf("required trigger word changed captures in %s", texts[i].name)
			}
			if text.ascii && text.keywordFrom(0, "create") >= 0 && !strings.Contains(text.folded, "trigger") {
				skipped++
			}
		}
		if len(corpus) != 1620 || skipped == 0 {
			t.Fatalf("corpus has %d items and %d omitted regex scans", len(corpus), skipped)
		}
		t.Logf("tested %d SQL texts, %d whole-expression scans omitted", len(corpus), skipped)
		measureMigrationAlternatives(t, 5, func() int {
			count := 0
			for _, text := range corpus {
				count += len(old(text))
			}
			return count
		}, func() int {
			count := 0
			for _, text := range corpus {
				count += len(guarded(text))
			}
			return count
		})
	})

	t.Run("recorded-row-scan", func(t *testing.T) {
		ctx := t.Context()
		conn := connect(t, ctx, testpg.URL(t))
		scenario := recheckCorpus(t, "../dispatch/store", 1226)[0]
		recheckTable(t, ctx, conn, "measure_recorded", scenario)
		versions := migrationsByVersion(scenario.migrations)
		matches := func(version int, name, checksum, applied []byte) bool {
			m := versions[version]
			if m == nil || name == nil || checksum == nil || applied == nil {
				return false
			}
			identity := m.RecordedIdentity()
			return string(name) == identity.Name && string(checksum) == identity.Checksum &&
				string(applied) == m.AppliedChecksum() && (len(applied) == 0 || m.acceptsText(string(applied)))
		}
		const query = "select version, name, checksum, applied_checksum from measure_recorded order by version"
		old := func() int {
			return measureMigrationQuery(t, ctx, conn, query, func(rows pgx.Rows) int {
				var version int
				var name, checksum, applied pgtype.DriverBytes
				count := 0
				for rows.Next() {
					if err := rows.Scan(&version, &name, &checksum, &applied); err != nil {
						t.Fatal(err)
					}
					if matches(version, name, checksum, applied) {
						count++
					}
				}
				return count
			})
		}
		projected := func() int {
			return measureMigrationQuery(t, ctx, conn, query, func(rows pgx.Rows) int {
				var version int
				count := 0
				for rows.Next() {
					if err := rows.Scan(&version, nil, nil, nil); err != nil {
						t.Fatal(err)
					}
					raw := rows.RawValues()
					if matches(version, raw[1], raw[2], raw[3]) {
						count++
					}
				}
				return count
			})
		}
		if a, b := old(), projected(); a != len(scenario.rows) || b != a {
			t.Fatalf("matched %d/%d rows, expected all %d", a, b, len(scenario.rows))
		}
		measureMigrationAlternatives(t, 18, old, projected)
	})
}

func measureMigrationQuery(t *testing.T, ctx context.Context, conn *pgx.Conn, query string, consume func(pgx.Rows) int) int {
	t.Helper()
	rows, err := conn.Query(ctx, query, pgx.QueryExecModeExec)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := consume(rows)
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return count
}

func measureMigrationAlternatives(t *testing.T, repetitions int, old, changed func() int) {
	t.Helper()
	measure := func(run func() int) (time.Duration, int) {
		start := time.Now()
		count := 0
		for range repetitions {
			count += run()
		}
		return time.Since(start), count
	}
	var before, after []time.Duration
	for pair := range 3 {
		first, second := old, changed
		if pair%2 != 0 {
			first, second = second, first
		}
		a, countA := measure(first)
		b, countB := measure(second)
		if countA <= 0 || countA != countB {
			t.Fatalf("paired observation mismatch: %d, %d", countA, countB)
		}
		if pair%2 != 0 {
			a, b = b, a
		}
		before, after = append(before, a), append(after, b)
		t.Logf("pair %d: current=%s alternate=%s (%d timed outputs per arm)", pair+1, a, b, countA)
	}
	slices.Sort(before)
	slices.Sort(after)
	t.Logf("median current=%s alternate=%s", before[1], after[1])
}
