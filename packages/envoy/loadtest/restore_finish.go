package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	restoreRecordLoaded = "loaded"
	restoreRecordSource = "source"
)

var errRestoreNotLoaded = errors.New("the database records no finished load of a dump (" + restoreSourceSchema + "." + restoreRecordLoaded +
	"), so there is nothing to finish: restore the dump again")

func writeRestoreRecord(ctx context.Context, tx pgx.Tx, table string, rec restoreRecord) error {
	record, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	for _, stmt := range []string{
		`create schema if not exists ` + restoreSourceSchema,
		`create table if not exists ` + restoreSourceSchema + `.` + table + ` (
			singleton boolean primary key default true check (singleton), record jsonb not null)`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("record the restore in %s: %w", table, err)
		}
	}
	if _, err := tx.Exec(ctx, `insert into `+restoreSourceSchema+`.`+table+` (record) values ($1)
		on conflict (singleton) do update set record = excluded.record`, record); err != nil {
		return fmt.Errorf("record the restore in %s: %w", table, err)
	}
	return nil
}

func readRestoreRecord(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, table string) (restoreRecord, bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, `select to_regclass($1) is not null`, restoreSourceSchema+"."+table).Scan(&exists); err != nil {
		return restoreRecord{}, false, fmt.Errorf("read the restore's %s record: %w", table, err)
	}
	if !exists {
		return restoreRecord{}, false, nil
	}
	var raw []byte
	err := q.QueryRow(ctx, `select record from `+restoreSourceSchema+`.`+table).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return restoreRecord{}, false, nil
	}
	if err != nil {
		return restoreRecord{}, false, fmt.Errorf("read the restore's %s record: %w", table, err)
	}
	var rec restoreRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return restoreRecord{}, false, fmt.Errorf("decode the restore's %s record: %w", table, err)
	}
	return rec, true, nil
}

func finishRestore(ctx context.Context, conn *pgx.Conn, logger *log.Logger) (restoreRecord, error) {
	done, ok, err := readRestoreRecord(ctx, conn, restoreRecordSource)
	if err != nil {
		return restoreRecord{}, err
	}
	if ok {
		logger.Printf("the restore was finished already, at %s", done.RestoredAt.UTC().Format(time.RFC3339))
		return done, nil
	}
	rec, ok, err := readRestoreRecord(ctx, conn, restoreRecordLoaded)
	if err != nil {
		return restoreRecord{}, err
	}
	if !ok {
		return restoreRecord{}, errRestoreNotLoaded
	}
	if err := timeRestoreStage(&rec.Stages, logger, restoreStageAnalyze, "analyzed the restored database", func() (int64, error) {
		if _, err := conn.Exec(ctx, `analyze`); err != nil {
			return 0, fmt.Errorf("analyze the restored database: %w", err)
		}
		return 0, nil
	}); err != nil {
		return restoreRecord{}, err
	}
	restored := time.Now().UTC()
	rec.RestoredAt = &restored
	return rec, pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := writeRestoreRecord(ctx, tx, restoreRecordSource, rec); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `drop table `+restoreSourceSchema+`.`+restoreRecordLoaded); err != nil {
			return fmt.Errorf("drop the record of the finished load: %w", err)
		}
		return nil
	})
}

func finishRestoreAt(ctx context.Context, dsn string, logger *log.Logger) (restoreRecord, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return restoreRecord{}, fmt.Errorf("connect to the target: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return finishRestore(ctx, conn, logger)
}
