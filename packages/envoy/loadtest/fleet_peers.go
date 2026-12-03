package main

// loadgen fleet-peers reads the copy's public.server_processes (the registry of live
// envoy-dispatch processes, internal/dispatch/processes) and writes one fleet.json entry per
// Dispatch process of a run: its build, the four fleet columns (schema_version, schema_creatable,
// owner_lock_protocol, file_store, embedder_identity), its first and last heartbeat, and the image
// digest of its build, from -images. It runs in the run's Job's runner at the end of the run,
// before judge-input, which reads fleet.json into judgeInputJSON.Fleet so the report carries it as
// fleet.peers (P-195 items 1 and 6). The fleet.json shape is the report's own reportFleet
// (report.go), so judge-input carries it through unchanged.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
)

// selectFleetProcesses reads every row of the registry, the oldest process first, in the order
// Live reads them (internal/dispatch/processes, selectLive): fleet-peers takes every row a run
// left, live or lapsed, since a process that ended inside the run still served it. owner_lock_protocol
// (migration 20261115100924) and the columns of migration 20261101030537 read their defaults for a
// row of a build that predates them; file_store is null for such a row and reads as false.
const selectFleetProcesses = `
	select commit, started_at, heartbeat_at, schema_version, schema_creatable,
		owner_lock_protocol, coalesce(file_store, false), embedder_identity
	from public.server_processes
	order by started_at, instance`

func runFleetPeers(args []string) error {
	fs := flag.NewFlagSet("fleet-peers", flag.ExitOnError)
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	images := fs.String("images", "", "JSON map of build commit to image reference by digest, as cluster.sh writes it from the Deployments it applied (required)")
	out := fs.String("out", "", "where fleet.json is written, e.g. <step>/fleet.json (required)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen fleet-peers (-pg <postgres url> | -pg-file <path>) -images <file> -out <step>/fleet.json")
		fmt.Fprintln(fs.Output(), "Reads every row of the copy's public.server_processes in one read-only transaction and writes one")
		fmt.Fprintln(fs.Output(), "fleet.json entry per Dispatch process, with the image digest of its build from -images; a build")
		fmt.Fprintln(fs.Output(), "-images does not name is written with an empty digest and listed in missing_images, never guessed.")
		fs.PrintDefaults()
	}
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case pg == "":
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	case *images == "":
		return errors.New("-images is required: the JSON map of build commit to image reference by digest")
	case *out == "":
		return errors.New("-out is required: where fleet.json is written")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	imageMap, err := readImageMap(*images)
	if err != nil {
		return err
	}
	fleet, err := readFleetPeers(context.Background(), pg, imageMap)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create the output directory of %s: %w", *out, err)
		}
	}
	b, err := json.MarshalIndent(fleet, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		return err
	}
	newLogger("fleet-peers").Printf("wrote %s: %d processes, %d builds without an image", *out, len(fleet.Peers), len(fleet.MissingImages))
	return nil
}

// readImageMap reads -images: a JSON map of build commit to the image reference by digest
// cluster.sh wrote from the Deployments it applied.
func readImageMap(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read -images %s: %w", path, err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("-images %s is not a JSON map of build commit to image reference: %w", path, err)
	}
	return m, nil
}

// readFleetPeers reads every public.server_processes row in one read-only transaction and returns
// the report's fleet section: one peer per process, each build's image digest from images, and the
// builds images did not name, deduplicated in first-seen order.
func readFleetPeers(ctx context.Context, pgURL string, images map[string]string) (*reportFleet, error) {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, fmt.Errorf("connect to the copy's database: %w", err)
	}
	defer conn.Close(ctx)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("read public.server_processes: %w", err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, selectFleetProcesses)
	if err != nil {
		return nil, fmt.Errorf("read public.server_processes: %w", err)
	}
	defer rows.Close()
	fleet := &reportFleet{Peers: []fleetPeer{}, MissingImages: []string{}}
	seenMissing := map[string]bool{}
	for rows.Next() {
		var p fleetPeer
		if err := rows.Scan(&p.Build, &p.FirstHeartbeat, &p.LastHeartbeat, &p.SchemaVersion,
			&p.SchemaCreatable, &p.OwnerLockProtocol, &p.FileStore, &p.EmbedderIdentity); err != nil {
			return nil, fmt.Errorf("read public.server_processes: %w", err)
		}
		if digest, ok := images[p.Build]; ok {
			p.ImageDigest = digest
		} else if !seenMissing[p.Build] {
			seenMissing[p.Build] = true
			fleet.MissingImages = append(fleet.MissingImages, p.Build)
		}
		fleet.Peers = append(fleet.Peers, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read public.server_processes: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("read public.server_processes: %w", err)
	}
	return fleet, nil
}
