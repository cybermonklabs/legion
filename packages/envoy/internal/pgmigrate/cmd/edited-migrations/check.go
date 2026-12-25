package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Under the 60 seconds of a small test, so that the check reports its own failure.
const checkBound = 55 * time.Second

// schemaSnapshot prints the schema that every migration of the tree at root builds.
func schemaSnapshot(root, postgres string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), checkBound)
	defer cancel()
	snapshot, err := func() (contractstore.Snapshot, error) {
		set, err := loadHead(root, migrationDir)
		if err != nil {
			return contractstore.Snapshot{}, err
		}
		server, err := startServer(ctx, postgres, stderr)
		if err != nil {
			return contractstore.Snapshot{}, err
		}
		defer server.close()
		if err := server.load(ctx, set); err != nil {
			return contractstore.Snapshot{}, err
		}
		return contractstore.Read(ctx, server.super)
	}()
	if err == nil {
		err = json.NewEncoder(stdout).Encode(snapshot)
	}
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: %v\n", err)
		return 1
	}
	return 0
}

// checkAdded runs the added files in version order on the base's schema. With contractions each file
// runs with full rights and a file that fails is an error; else each file runs as the owner it names,
// and the first one that is refused ends the run.
func checkAdded(ctx context.Context, base *changeBase, head, added []pgmigrate.Migration, owners *ownership, postgres string, contractions bool, log io.Writer) (contractstore.Report, []string, error) {
	began := time.Now()
	report := contractstore.Report{Migrations: []contractstore.MigrationChanges{}}
	ctx, cancel := context.WithTimeout(ctx, checkBound)
	defer cancel()
	files, err := base.read(migrationDir)
	if err != nil {
		return report, nil, err
	}
	set, err := pgmigrate.Load(files, migrationDir)
	if err != nil {
		return report, nil, fmt.Errorf("load the base's %s: %w", migrationDir, err)
	}
	server, err := startServer(ctx, postgres, log)
	if err != nil {
		return report, nil, err
	}
	defer server.close()
	if err := server.load(ctx, set); err != nil {
		return report, nil, err
	}
	if err := server.prepare(ctx, head); err != nil {
		return report, nil, err
	}
	if report.Base, err = contractstore.Read(ctx, server.super); err != nil {
		return report, nil, err
	}
	var refused []string
	for _, migration := range added {
		var owner string
		if !contractions {
			owner, _ = ownerLine(migration)
		}
		fileBegan := time.Now()
		changes, err := server.runFile(ctx, owners, migration, owner)
		fmt.Fprintf(log, "edited-migrations: %s ran in %.3fs\n", migration.Name, time.Since(fileBegan).Seconds())
		if err != nil {
			if contractions {
				return report, nil, err
			}
			return report, append(refused, err.Error()), nil
		}
		if len(changes) > 0 {
			report.Migrations = append(report.Migrations, contractstore.MigrationChanges{Migration: migration.Name, Changes: changes})
		}
		if !contractions {
			refused = append(refused, checkContract(migration, changes)...)
		}
	}
	report.Head, err = contractstore.Read(ctx, server.super)
	fmt.Fprintf(log, "edited-migrations: added migrations checked in %.3fs\n", time.Since(began).Seconds())
	return report, refused, err
}
