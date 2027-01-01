package onesource

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const workedSince = `with main as materialized (select split_part(pg_read_file('postmaster.pid'), E'\n', 1) as pid),
	read as materialized (select pid, string_to_array(regexp_replace(pg_read_file('/proc/' || pid || '/stat', true), '^.*\) ', ''), ' ') as f from pg_ls_dir('/proc') pid where pid ~ '^[0-9]+$')
	select (sum(f[12]::float8 + f[13]::float8 + case when read.pid = main.pid then f[14]::float8 + f[15]::float8 else 0 end) / 100)::float8
	from read, main where read.pid = main.pid or f[2] = main.pid`

func worked(ctx context.Context, db *pgx.Conn) *float64 {
	for range workedTries {
		var seconds *float64
		if err := db.QueryRow(ctx, workedSince).Scan(&seconds); err == nil {
			return seconds
		}
	}
	return nil
}

const workedTries = 3
