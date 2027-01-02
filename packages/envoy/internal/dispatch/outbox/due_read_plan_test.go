package outbox

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// Each attempt that waits is read beside the others that wait. A read of the whole table comes to more than that.
func TestTheReadsOfWhatIsDueReadNoAttemptThatEnded(t *testing.T) {
	t.Parallel()
	const waiting, ended, most = 150, 20000, waiting * waiting
	database := seedWaitingAmongEnded(t, waiting, ended)
	for _, relayOnly := range []bool{true, false} {
		t.Run(fmt.Sprintf("relay only %t", relayOnly), func(t *testing.T) {
			trace := &storetest.StatementArgsRecorder{}
			outbox := New(Deps{Store: tracedStore(t, database, trace)})
			first, err := outbox.loadDuePassIntents(t.Context(), relayOnly, nil)
			if err != nil || len(first) != batchSize {
				t.Fatalf("the first read found %d attempts, want %d: %v", len(first), batchSize, err)
			}
			behind, err := outbox.loadDuePassIntents(t.Context(), relayOnly, &first[batchSize-1])
			if err != nil || len(behind) != waiting-batchSize {
				t.Fatalf("the read behind it found %d attempts, want %d: %v", len(behind), waiting-batchSize, err)
			}
			reads := trace.Matching("past_bound", "comment_deliveries d")
			if len(reads) != 2 {
				t.Fatalf("the two reads ran %d statements, want 2", len(reads))
			}
			for i, what := range []string{"the first read", "the read behind it"} {
				for _, planMode := range explaintest.PlanCacheModes {
					plan := explaintest.ExplainBuffered(t, t.Context(), database.Pool,
						explaintest.Statement{SQL: reads[i].SQL, Args: reads[i].Args}, planMode, "json")
					read := 0.0
					for _, scan := range explaintest.ScanReads(t, plan) {
						if scan.Relation == "comment_deliveries" && scan.Node.Type != "Bitmap Index Scan" {
							read += scan.RowsRead
						}
					}
					if read < waiting || read > most {
						t.Errorf("under %s, beside %d ended attempts, %s reads %.0f attempts, want from the %d that wait to %d:\n%s",
							planMode, ended, what, read, waiting, most, explaintest.Outline(t, plan))
					}
				}
			}
		})
	}
}

func seedWaitingAmongEnded(t *testing.T, waiting, ended int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `
			insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at, claimed_at,
			    send_event_owner, send_key, send_queued_at, send_tries, send_ended_at, send_outcome)
			select gen_random_uuid(), 'session:s-' || n % 50, 1, 'steer', case when waits then 'pending' else 'sent' end, at, at,
			       case when queued then 'issue:T-' || n % 20 end, case when queued then 'key-' || n end,
			       case when queued then at end, case when queued then 0 end,
			       case when queued and not waits then at end, case when queued and not waits then 'sent' end
			from generate_series(1, $1::int + $2::int) n,
			     lateral (select n > $1 as waits, n > $1 * 4 / 5 as queued, now() - make_interval(secs => $1 + $2 - n) as at) attempt
		`, ended, waiting)
		return err
	}); err != nil {
		t.Fatalf("seed %d attempts that wait beside %d that ended: %v", waiting, ended, err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum analyze comment_deliveries`); err != nil {
		t.Fatal(err)
	}
	return database
}
