package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func notificationConfig(cfg Config) (nats.StreamConfig, error) {
	for _, row := range topology.Declared() {
		if row.Name() == topology.Stream {
			config := row.Config()
			config.MaxBytes, config.Replicas = -1, cfg.Replicas
			config.Duplicates, config.MaxAge = cfg.PerID.Window, cfg.PerID.Window
			return config, nil
		}
	}
	return nats.StreamConfig{}, fmt.Errorf("the topology declares no notification stream")
}

// createDeclared uses the table's native configuration type so no table field is lost in a
// hand-written conversion to the newer jetstream API's configuration.
func (r *rig) createDeclared(ctx context.Context, config nats.StreamConfig) error {
	config.MaxBytes, config.Replicas = -1, r.cfg.Replicas
	if config.Name == topology.Stream {
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		config.Metadata[topology.StreamIDMetadataKey] = nuid.Next()
	}
	r.track(config.Name)
	js, err := r.nc.JetStream(nats.MaxWait(apiTimeout))
	if err != nil {
		return err
	}
	_, err = js.AddStream(&config, nats.Context(ctx))
	return err
}

func (r *rig) makeBackupStores(ctx context.Context, keep string) error {
	for _, row := range topology.Declared() {
		if !row.BackedUp || row.Name() == keep {
			continue
		}
		config := row.Config()
		if row.Name() == topology.Stream {
			var err error
			config, err = notificationConfig(r.cfg)
			if err != nil {
				return err
			}
		}
		if err := r.createDeclared(ctx, config); err != nil {
			return err
		}
	}
	return nil
}

func (r *rig) backupState(ctx context.Context) (StreamState, error) {
	var state StreamState
	for _, row := range topology.Declared() {
		if !row.BackedUp {
			continue
		}
		info, err := r.streamInfo(ctx, row.Name())
		if err != nil {
			return StreamState{}, err
		}
		state.Streams++
		state.Messages += info.State.Msgs
		state.LastSeq += info.State.LastSeq
		state.Bytes += info.State.Bytes
		state.Subjects += info.State.NumSubjects
		state.Consumers += info.State.Consumers
	}
	return state, nil
}

// executeBackup never retains stdout, argv or destination in a result. Stderr is bounded and
// goes only to the error of a failed run, for which Run returns no Result.
func (r *rig) executeBackup(ctx context.Context) (CommandRun, error) {
	before, err := r.backupState(ctx)
	if err != nil {
		return CommandRun{}, err
	}
	started := time.Now()
	command := exec.CommandContext(ctx, r.cfg.BackupCmd[0], r.cfg.BackupCmd[1:]...)
	var stderr stderrPrefix
	command.Stdout, command.Stderr = io.Discard, &stderr
	err = command.Run()
	code := 0
	if err != nil {
		code = -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		return CommandRun{}, fmt.Errorf("backup command exit code %d: %v; stderr (at most 4096 bytes): %s", code, err, stderr.String())
	}
	after, err := r.backupState(ctx)
	if err != nil {
		return CommandRun{}, err
	}
	if before != after {
		return CommandRun{}, fmt.Errorf("backup changed stream state: before %+v; after %+v", before, after)
	}
	return CommandRun{ExitCode: code, Seconds: time.Since(started).Seconds(), Before: before, After: after}, nil
}

type stderrPrefix struct{ buf bytes.Buffer }

func (b *stderrPrefix) Write(p []byte) (int, error) {
	n := len(p)
	if left := 4096 - b.buf.Len(); left > 0 {
		_, _ = b.buf.Write(p[:min(left, n)])
	}
	return n, nil
}

func (b *stderrPrefix) String() string { return b.buf.String() }

func (r *rig) preflight(ctx context.Context, result *Result) error {
	if err := r.makeBackupStores(ctx, ""); err != nil {
		return err
	}
	command, err := r.executeBackup(ctx)
	if err != nil {
		return err
	}
	result.Preflight = command
	return r.deleteAndQuiesce(ctx, r.madeStreams(), nil)
}

func (r *rig) backup(ctx context.Context, stream string) (Peak, error) {
	var commands []CommandRun
	peak, err := r.peakDuring(ctx, stream, "backup", func(*jetstream.StreamInfo) error {
		command, err := r.executeBackup(ctx)
		if err == nil {
			commands = append(commands, command)
		}
		return err
	})
	if err != nil {
		return Peak{}, err
	}
	for i := range peak.Runs {
		peak.Runs[i].Command = &commands[i]
	}
	return peak, nil
}

// phase appends one complete line, then fsyncs it before the corresponding operation starts or
// finishes. No private configuration is written into the phase log.
func (r *rig) phase(phase string) error {
	if r.cfg.PhaseFile == "" {
		return nil
	}
	file, err := os.OpenFile(r.cfg.PhaseFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open phase file: %w", err)
	}
	_, writeErr := fmt.Fprintf(file, "%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), phase)
	syncErr := file.Sync()
	return errors.Join(writeErr, syncErr, file.Close())
}

// writeBackupUser renders the same allow-list-only static authorization as the backup tests.
// The no-auth identity is deliberately unrestricted: the rig runs only on its own empty cluster.
func writeBackupUser(dir string) error {
	backup, err := nkeys.CreateUser()
	if err != nil {
		return err
	}
	defer backup.Wipe()
	admin, err := nkeys.CreateUser()
	if err != nil {
		return err
	}
	defer admin.Wipe()
	seed, err := backup.Seed()
	if err != nil {
		return err
	}
	defer clear(seed)
	public, err := backup.PublicKey()
	if err != nil {
		return err
	}
	adminPublic, err := admin.PublicKey()
	if err != nil {
		return err
	}
	quoted := func(subjects []string) string {
		out := make([]string, len(subjects))
		for i, subject := range subjects {
			out[i] = strconv.Quote(subject)
		}
		return strings.Join(out, ", ")
	}
	grant := natsgrant.Backup()
	auth := fmt.Sprintf("authorization {\n  users = [ {nkey: %q}, {nkey: %q, permissions: {publish: {allow: [%s]}, subscribe: {allow: [%s]}}} ]\n}\nno_auth_user: %q\n", adminPublic, public, quoted(grant.Publish), quoted(grant.Subscribe), adminPublic)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, item := range []struct {
		name string
		data []byte
	}{{"backup.seed", append(seed, '\n')}, {"auth.conf", []byte(auth)}} {
		file, err := os.OpenFile(filepath.Join(dir, item.name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(item.data)
		if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
			return err
		}
	}
	return nil
}
