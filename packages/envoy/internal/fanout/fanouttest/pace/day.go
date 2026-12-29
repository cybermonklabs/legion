package pace

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/topology"
)

// MailboxMaxBytes caps the rig's ENVOY_MAILBOXES, which discards its oldest copies beyond it, so a
// whole day's copies fit the run's disk.
const MailboxMaxBytes = 16 << 30

// Day is a staged day loaded into a running rig, and the plan of the replica that reads it; the
// plan's GiveUp is the caller's.
type Day struct {
	Rig  *fanouttest.Rig
	Plan fanouttest.ReplicaConfig
	// Pace is the time the loaded messages take at SustainedMessagesASecond, and a minute.
	Pace time.Duration
	dir  string
}

// StartDay starts the rig of three server processes in dir, makes its stores, loads the first span
// of the staged day at replay (all of it where span is 0), and sets r's server, replay, load,
// windows and span of the day. The caller stops the day, also when StartDay fails after starting
// its rig.
func StartDay(ctx context.Context, server, dir, replay string, span time.Duration, r *Result) (*Day, error) {
	rig, err := fanouttest.StartRig(ctx, fanouttest.RigConfig{Server: server, Dir: dir})
	if err != nil {
		return nil, fmt.Errorf("start the rig of %s: %w", server, err)
	}
	d := &Day{Rig: rig, dir: dir}
	if r.Server, err = serverVersion(rig.Monitors[0]); err != nil {
		return d, err
	}
	if err := fanouttest.MakeStores(ctx, rig.URLs, MailboxMaxBytes); err != nil {
		return d, fmt.Errorf("make the rig's stores: %w", err)
	}
	if r.Replay, err = hashed(replay); err != nil {
		return d, err
	}
	border := time.Now()
	loaded, err := load(ctx, rig, replay, span)
	if err != nil {
		return d, err
	}
	r.From, r.End = loaded.Header.From, loaded.End
	r.Load = Load{Messages: loaded.Messages, Lists: loaded.Lists, Grown: loaded.Grown, FirstSeq: loaded.FirstSeq, LastSeq: loaded.LastSeq, Seconds: loaded.Seconds}
	r.Windows = fanouttest.Windows(loaded, topology.FanoutSliceOf, topology.FanoutSlices)
	var marks []uint64
	for _, w := range r.Windows {
		marks = append(marks, w.PrevSeq, w.LastSeq)
	}
	marks = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(marks))), func(seq uint64) bool { return seq == 0 })
	d.Pace = time.Duration(float64(loaded.Messages)/fanouttest.SustainedMessagesASecond*float64(time.Second)) + time.Minute
	d.Plan = fanouttest.ReplicaConfig{
		URLs: rig.URLs, Process: "fanout-pace-replica", LogFirst: loaded.FirstSeq, LogLast: loaded.LastSeq,
		Marks: marks, InstructionsFrom: border,
	}
	return d, nil
}

// Stop stops the day's rig and copies each member's log into out, as nats-<attempt>-<member>.log.
func (d *Day) Stop(out string) error {
	d.Rig.Stop()
	logs, err := filepath.Glob(filepath.Join(d.dir, "attempt*", "n*", "nats.log"))
	if err != nil {
		return err
	}
	var errs []error
	for _, log := range logs {
		member := filepath.Dir(log)
		data, err := os.ReadFile(log)
		if err == nil {
			err = os.WriteFile(filepath.Join(out, fmt.Sprintf("nats-%s-%s.log", filepath.Base(filepath.Dir(member)), filepath.Base(member))), data, 0o644)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func serverVersion(monitor string) (string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	response, err := client.Get(monitor + "/varz")
	if err != nil {
		return "", fmt.Errorf("read the rig's server version: %w", err)
	}
	defer response.Body.Close()
	var varz struct {
		Version   string `json:"version"`
		GitCommit string `json:"git_commit"`
	}
	if err := json.NewDecoder(response.Body).Decode(&varz); err != nil {
		return "", fmt.Errorf("decode the rig's /varz: %w", err)
	}
	return fmt.Sprintf("nats-server v%s, git commit %s", varz.Version, varz.GitCommit), nil
}

func hashed(path string) (Replay, error) {
	file, err := os.Open(path)
	if err != nil {
		return Replay{}, fmt.Errorf("open the staged day: %w", err)
	}
	defer file.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, file)
	if err != nil {
		return Replay{}, fmt.Errorf("read the staged day: %w", err)
	}
	return Replay{Path: path, Bytes: n, SHA256: hex.EncodeToString(sum.Sum(nil))}, nil
}

func load(ctx context.Context, rig *fanouttest.Rig, path string, span time.Duration) (*fanouttest.Loaded, error) {
	conn, err := nats.Connect(rig.URL(), nats.Name("fanout-pace loader"))
	if err != nil {
		return nil, fmt.Errorf("connect the loader: %w", err)
	}
	defer conn.Close()
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open the staged day: %w", err)
	}
	loaded, err := fanouttest.Load(ctx, conn, bufio.NewReaderSize(file, 1<<20), fanouttest.LoadConfig{Until: span})
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, fmt.Errorf("load the staged day: %w", err)
	}
	return loaded, nil
}
