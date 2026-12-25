package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("contractcheck", flag.ContinueOnError)
	flags.SetOutput(stderr)
	editedMigrations := flags.String("edited-migrations", "", "path to the edited-migrations executable")
	postgres := flags.String("postgres", "", "path to the PostgreSQL 18 postgres executable")
	migrationsBase := flags.String("migrations-base", "", "state file of @envoy_migrations_base")
	contractBase := flags.String("contract-base", "", "state file of @dispatch_contract_base")
	pinnedSource := flags.String("pinned-source", "", "path to @dispatch_previous_release_source//:source.tar")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *editedMigrations == "" || *postgres == "" || *migrationsBase == "" || *contractBase == "" || *pinnedSource == "" {
		fmt.Fprintln(stderr, "usage: contractcheck --edited-migrations <exe> --postgres <exe> --migrations-base <state> --contract-base <state> --pinned-source <tar>")
		return 2
	}
	raw, err := runCommand(*editedMigrations, "--base-state", *migrationsBase, "--postgres", *postgres, "--contractions")
	if err != nil {
		fmt.Fprintf(stderr, "contractcheck: read contractions: %v\n", err)
		return 2
	}
	var report contractstore.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		fmt.Fprintf(stderr, "contractcheck: decode contractions: %v\n", err)
		return 2
	}
	changes := report.Changes()
	if len(changes) == 0 {
		fmt.Fprintln(stdout, "contractcheck: 0 contractions")
		return 0
	}
	pinnedDir, err := os.MkdirTemp("", "contract-pinned-")
	if err != nil {
		fmt.Fprintf(stderr, "contractcheck: scratch dir: %v\n", err)
		return 2
	}
	defer os.RemoveAll(pinnedDir)
	if err := contractstore.ExtractTarMigrations(*pinnedSource, pinnedDir); err != nil {
		fmt.Fprintf(stderr, "contractcheck: extract pinned migrations: %v\n", err)
		return 2
	}
	pinnedRaw, err := runCommand(*editedMigrations, "--schema-snapshot", pinnedDir, "--postgres", *postgres)
	if err != nil {
		fmt.Fprintf(stderr, "contractcheck: read pinned schema: %v\n", err)
		return 2
	}
	var pinned contractstore.Snapshot
	if err := json.Unmarshal(pinnedRaw, &pinned); err != nil {
		fmt.Fprintf(stderr, "contractcheck: decode pinned schema: %v\n", err)
		return 2
	}
	pinnedFiles, err := contractstore.ReadTarSources(*pinnedSource, "")
	if err != nil {
		fmt.Fprintf(stderr, "contractcheck: read pinned sources: %v\n", err)
		return 2
	}
	stateBytes, err := os.ReadFile(*contractBase)
	if err != nil {
		fmt.Fprintf(stderr, "contractcheck: read contract base state: %v\n", err)
		return 2
	}
	var baseFS fs.FS
	if strings.TrimSpace(string(stateBytes)) == "base" {
		loaded, err := contractstore.ReadTarSources(filepath.Join(filepath.Dir(*contractBase), "files.tar"), "files/")
		if err != nil {
			fmt.Fprintf(stderr, "contractcheck: read base sources: %v\n", err)
			return 2
		}
		baseFS = loaded
	}
	refused, err := contractstore.CheckReport(report, pinned, baseFS, pinnedFiles)
	if err != nil {
		fmt.Fprintf(stderr, "contractcheck: %v\n", err)
		return 2
	}
	for _, line := range refused {
		fmt.Fprintf(stderr, "contractcheck: REFUSED %s\n", line)
	}
	if len(refused) > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "contractcheck: %d contraction(s) verified against pinned release and base\n", len(changes))
	return 0
}

func runCommand(exe string, args ...string) ([]byte, error) {
	cmd := exec.Command(exe, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(errBuf.String()))
	}
	return out.Bytes(), nil
}
