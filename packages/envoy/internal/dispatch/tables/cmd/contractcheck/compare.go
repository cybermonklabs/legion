package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

type artifactPaths struct {
	summary, coverage, binding string
}

type comparison struct {
	editedMigrations, postgres   string
	migrationsBase, contractBase string
	pinnedSource, pinnedRevision string
	base, pinned                 artifactPaths
}

const garbagePercent = 40

func (c comparison) run(stdout, stderr io.Writer) int {
	defer debug.SetGCPercent(debug.SetGCPercent(garbagePercent))
	refused, changes, err := c.refusals()
	for _, line := range refused {
		fmt.Fprintf(stderr, "contractcheck: REFUSED %s\n", line)
	}
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "contractcheck: %v\n", err)
		return 2
	case len(refused) > 0:
		return 1
	case changes == 0:
		fmt.Fprintln(stdout, "contractcheck: 0 contractions")
	default:
		fmt.Fprintf(stdout, "contractcheck: %d contraction(s) verified against pinned release and base\n", changes)
	}
	return 0
}

func (c comparison) refusals() (refused []string, changes int, err error) {
	if c.editedMigrations == "" || c.postgres == "" || c.migrationsBase == "" || c.contractBase == "" || c.pinnedSource == "" {
		return nil, 0, errors.New("arguments: comparison needs --edited-migrations --postgres --migrations-base --contract-base --pinned-source")
	}
	var report contractstore.Report
	if err := c.editedMigration(&report, "--base-state", c.migrationsBase, "--contractions"); err != nil {
		return nil, 0, fmt.Errorf("read contractions: %w", err)
	}
	if changes = len(report.Changes()); changes == 0 {
		return nil, 0, nil
	}
	var archives contractstore.Archives
	var schema contractstore.Snapshot
	var previous, base *contractstore.Source
	var pinnedErr, baseErr error
	var reads sync.WaitGroup
	reads.Go(func() { schema, previous, pinnedErr = c.readPinned(&archives) })
	reads.Go(func() { base, baseErr = c.readBase(&archives) })
	reads.Wait()
	if pinnedErr != nil {
		return nil, changes, fmt.Errorf("pinned previous release: %w", pinnedErr)
	}
	if baseErr != nil {
		return nil, changes, fmt.Errorf("change base artifact: %w", baseErr)
	}
	if refused, err = contractstore.CheckReport(report, schema, base, previous); err != nil {
		err = fmt.Errorf("historical execution dependencies: %w", err)
	}
	return refused, changes, err
}

func (c comparison) readPinned(archives *contractstore.Archives) (schema contractstore.Snapshot, source *contractstore.Source, err error) {
	files, err := archives.Read(c.pinnedSource)
	if err != nil {
		return schema, nil, fmt.Errorf("read its original sources: %w", err)
	}
	var schemaErr error
	var reads sync.WaitGroup
	reads.Go(func() { schema, schemaErr = c.readSchema(files) })
	source, err = readSource(c.pinned, c.pinnedRevision, files, "previous-release")
	reads.Wait()
	return schema, source, errors.Join(schemaErr, err)
}

func (c comparison) readSchema(files fs.FS) (schema contractstore.Snapshot, err error) {
	root, err := os.MkdirTemp("", "contract-pinned-")
	if err != nil {
		return schema, err
	}
	defer os.RemoveAll(root)
	migrations, err := fs.Sub(files, contractstore.MigrationDir)
	if err != nil {
		return schema, err
	}
	if err := os.CopyFS(filepath.Join(root, filepath.FromSlash(contractstore.MigrationDir)), migrations); err != nil {
		return schema, fmt.Errorf("write its migrations: %w", err)
	}
	if err := c.editedMigration(&schema, "--schema-snapshot", root); err != nil {
		return schema, fmt.Errorf("read its schema: %w", err)
	}
	return schema, nil
}

func (c comparison) readBase(archives *contractstore.Archives) (*contractstore.Source, error) {
	state, err := os.ReadFile(c.contractBase)
	if err != nil {
		return nil, err
	}
	switch state := strings.TrimSpace(string(state)); state {
	case "none", "unset":
		return nil, nil
	case "base":
	default:
		return nil, fmt.Errorf("unsupported state %q", state)
	}
	directory := filepath.Dir(c.contractBase)
	revision, err := os.ReadFile(filepath.Join(directory, "revision"))
	if err != nil {
		return nil, err
	}
	files, err := archives.Read(filepath.Join(directory, "files.tar"))
	if err != nil {
		return nil, fmt.Errorf("read its original sources: %w", err)
	}
	return readSource(c.base, strings.TrimSpace(string(revision)), files, "base")
}

func readSource(paths artifactPaths, revision string, files fs.FS, role string) (*contractstore.Source, error) {
	if paths.summary == "" || paths.coverage == "" || paths.binding == "" || revision == "" {
		return nil, fmt.Errorf("%s comparison input binding, summary, coverage or revision is missing", role)
	}
	artifact, err := contractsource.ReadArtifact(paths.summary, paths.coverage, revision, files)
	if err != nil {
		return nil, err
	}
	if err := verifyComparisonBinding(paths.binding, paths.summary, paths.coverage, role, artifact.Summary.Inputs); err != nil {
		return nil, err
	}
	build := artifact.Summary.Inputs.Build
	if build.GOOS != "linux" || build.GOARCH != "amd64" || build.CGO {
		return nil, errors.New("historical execution artifact has a non-production build selection")
	}
	return &contractstore.Source{Artifact: artifact, Files: files}, nil
}

func (c comparison) editedMigration(result any, args ...string) error {
	command := exec.Command(c.editedMigrations, append(args, "--postgres", c.postgres)...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return json.Unmarshal(stdout.Bytes(), result)
}
