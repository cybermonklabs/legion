package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//go:embed copy-ledger-*.json
var copyLedgerFiles embed.FS

type copySchemaMigration struct {
	Version  int64  `json:"version"`
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
}

type copyMigrationLedger struct {
	ServerCommit string                `json:"server_commit"`
	Migrations   []copySchemaMigration `json:"migrations"`
}

var supportedCopyLedgers = sync.OnceValues(func() ([]copyMigrationLedger, error) {
	entries, err := copyLedgerFiles.ReadDir(".")
	if err != nil {
		return nil, err
	}
	var ledgers []copyMigrationLedger
	for _, entry := range entries {
		raw, err := copyLedgerFiles.ReadFile(entry.Name())
		if err != nil {
			return nil, err
		}
		var ledger copyMigrationLedger
		if err := json.Unmarshal(raw, &ledger); err != nil {
			return nil, fmt.Errorf("decode migration ledger %s: %w", entry.Name(), err)
		}
		if ledger.ServerCommit == "" || len(ledger.Migrations) == 0 {
			return nil, fmt.Errorf("migration ledger %s has no server commit or migrations", entry.Name())
		}
		ledgers = append(ledgers, ledger)
	}
	return ledgers, nil
})

func copyLedgerDifferences(want, got []copySchemaMigration) []string {
	var failures []string
	for w, g := 0, 0; (w < len(want) || g < len(got)) && len(failures) < 3; {
		switch {
		case g == len(got) || w < len(want) && want[w].Version < got[g].Version:
			failures = append(failures, fmt.Sprintf("missing migration %d %s sha256:%s", want[w].Version, want[w].Name, want[w].Checksum))
			w++
		case w == len(want) || got[g].Version < want[w].Version:
			failures = append(failures, fmt.Sprintf("unexpected migration %d %s sha256:%s", got[g].Version, got[g].Name, got[g].Checksum))
			g++
		default:
			if want[w] != got[g] {
				failures = append(failures, fmt.Sprintf("migration %d records %s sha256:%s; want %s sha256:%s", got[g].Version, got[g].Name, got[g].Checksum, want[w].Name, want[w].Checksum))
			}
			w++
			g++
		}
	}
	return failures
}

func checkImageMigratedCopyLedger(ctx context.Context, pool *store.Pool) error {
	rows, err := pool.Query(ctx, `select version, coalesce(name, ''), coalesce(checksum, '')
		from public.schema_migrations order by version`)
	if err != nil {
		return fmt.Errorf("read image-migrated migration ledger: %w", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[copySchemaMigration])
	if err != nil {
		return fmt.Errorf("read image-migrated migration ledger: %w", err)
	}
	ledgers, err := supportedCopyLedgers()
	if err != nil {
		return err
	}
	var failures []string
	for _, ledger := range ledgers {
		differences := copyLedgerDifferences(ledger.Migrations, got)
		if len(differences) == 0 {
			return nil
		}
		failures = append(failures, ledger.ServerCommit+": "+strings.Join(differences, "; "))
	}
	return fmt.Errorf("image-migrated schema refused before writing: migration ledger differs from every supported server:\n%s", strings.Join(failures, "\n"))
}

var copyRequiredTriggers = []string{
	"artifact_versions.artifact_versions_search",
	"artifact_versions.artifact_versions_document_search",
	"embeddings.embeddings_project_key_label",
	"issues.issues_priority_members_insert",
	"issues.issues_priority_members_parent",
	"issues.issues_priority_members_fields",
	"issues.issues_priority_members_pair",
	"issues.issues_priority_members_rank",
	"issues.issues_issue_resolved_insert",
	"issues.issues_issue_resolved_update",
	"priority_tuples.priority_tuples_priority_members",
	"issue_components.issue_components_issue_resolved",
	"issue_components.issue_components_issue_resolved_moved",
	"priority_members.priority_members_event_hour",
	"search_items.search_items_bm25_terms_insert",
	"search_items.search_items_bm25_terms_update",
	"search_items.search_items_word_counts_insert",
	"search_items.search_items_word_counts_update",
	"search_items.search_items_word_counts_delete",
}

var copyRequiredFunctions = []string{
	"embeddings_owner_project_key(text,text)",
	"priority_members_lock()",
	"priority_members_recompute(text[],text,boolean)",
	"issue_resolved_recompute(text[],boolean)",
	"issue_embedding_spec(text)",
	"issue_search_vector(text,text,text)",
	"search_text(text)",
	"search_document_text(text)",
	"search_vector(text,text)",
	"ask_search_suffix(jsonb,jsonb)",
}

func checkCopyRequiredBehavior(ctx context.Context, pool *store.Pool) error {
	rows, err := pool.Query(ctx, `select 'trigger ' || required || ' is missing or disabled'
		from unnest($1::text[]) required
		where not exists (select from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where t.tgrelid = to_regclass('public.' || split_part(required, '.', 1))
			and t.tgname = split_part(required, '.', 2) and t.tgenabled in ('O', 'A'))
		union all
		select 'function ' || required || ' is missing'
		from unnest($2::text[]) required where to_regprocedure('public.' || required) is null
		order by 1`, copyRequiredTriggers, copyRequiredFunctions)
	if err != nil {
		return fmt.Errorf("read copy behavior dependencies: %w", err)
	}
	failures, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read copy behavior dependencies: %w", err)
	}
	if len(failures) > 0 {
		return fmt.Errorf("image-migrated schema refused before writing:\n%s", strings.Join(failures, "\n"))
	}
	return nil
}

func checkImageMigratedCopySchema(ctx context.Context, pool *store.Pool, afterCopyFills []string) error {
	if err := checkImageMigratedCopyLedger(ctx, pool); err != nil {
		return err
	}
	unruled, err := copyTablesWithNoRule(ctx, pool)
	if err != nil {
		return err
	}
	if len(unruled) > 0 {
		return fmt.Errorf("image-migrated schema refused before writing: no copy rule names %s", strings.Join(unruled, ", "))
	}
	if err := checkCopyRequiredBehavior(ctx, pool); err != nil {
		return err
	}
	if !slices.Contains(afterCopyFills, "search_items") {
		return errors.New("search_items: this server has no fill and prepare was given none (-after-copy-fill search_items)")
	}
	return nil
}

func requireCopySearchFill(ctx context.Context, pool *store.Pool, copyID string) error {
	var done bool
	if err := pool.QueryRow(ctx, `select exists (select from public.loadtest_copy_progress
		where copy_id = $1 and step = 'search-fill' and table_name = '' and replica = 0)`, copyID).Scan(&done); err != nil {
		return fmt.Errorf("read the image-migrated copy's search fill success: %w", err)
	}
	if !done {
		return errors.New("the image-migrated copy is not ready: copy-fills has not completed search_items for this copy")
	}
	return nil
}
