package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

var mixReadable = `(select readable.key from public.projects readable where ` + access.ProjectClause("readable.key", mixSharedTokenViewer) + `)`

type mixListText func(list string) string

func (text mixListText) of(list string) string {
	if text == nil {
		return list
	}
	return text(list)
}

func readMixListText(ctx context.Context, conn *pgx.Conn) (mixListText, error) {
	var named string
	if err := conn.QueryRow(ctx, `select coalesce('(' || string_agg(quote_literal(named.key), ', ' order by named.key) || ')', '(null::text)')
		from `+mixReadable+` named(key)`).Scan(&named); err != nil {
		return nil, fmt.Errorf("the projects that the shared token reads: %w", err)
	}
	return func(list string) string { return strings.ReplaceAll(list, mixReadable, named) }, nil
}

func mixIssueReadable(key string) string {
	return `(select owning.project_key from public.issues owning where owning.key = ` + key + `) in ` + mixReadable
}

func mixSharedTokenItem(alias string) string {
	file := `(select file.session_id from public.artifacts file where file.id = ` + alias + `.artifact_id)`
	return `(select case when owning.project_key is null then ` + access.OwnedRowClause("null::text", file, mixSharedTokenViewer) + `
			else owning.project_key in ` + mixReadable + ` end
		from (select coalesce((select issue.project_key from public.issues issue where issue.key = ` + alias + `.issue_key),
			(select document.project_key from public.artifacts document where document.id = ` + alias + `.artifact_id)) as project_key offset 0) owning)
		and ` + outsideProbeItems(alias)
}

func (s *mixSetup) listing(name string) func(rows int) {
	began := time.Now()
	return func(rows int) {
		if s.listed != nil {
			s.listed(name, rows, time.Since(began))
		}
	}
}
