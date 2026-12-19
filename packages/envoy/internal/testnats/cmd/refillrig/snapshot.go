package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

type snapshotEvidence struct {
	Started  int64          `json:"started"`
	Ended    int64          `json:"ended"`
	Version  string         `json:"version"`
	Command  []string       `json:"command"`
	SHA256   string         `json:"sha256"`
	Original streamEvidence `json:"original"`
}

type restoreEvidence struct {
	Started   int64          `json:"started"`
	Confirmed int64          `json:"confirmed"`
	SHA256    string         `json:"sha256"`
	State     streamEvidence `json:"state"`
}

func runStreamSnapshot(args []string) error {
	flags := flag.NewFlagSet("stream-snapshot", flag.ContinueOnError)
	url := flags.String("nats", "", "NATS URL")
	stream := flags.String("stream", "", "stream name")
	out := flags.String("out", "", "snapshot directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	conn, _, err := connect(*url)
	if err != nil {
		return err
	}
	defer conn.Close()
	proof := snapshotEvidence{Started: time.Now().UnixNano(), Version: conn.ConnectedServerVersion(), Command: append([]string(nil), os.Args...)}
	proof.Original, err = readStream(conn, *stream)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	snap, err := testnats.SnapshotStream(ctx, conn, *stream)
	if err != nil {
		return err
	}
	proof.SHA256, err = snap.WriteDir(*out)
	if err != nil {
		return err
	}
	proof.Ended = time.Now().UnixNano()
	if err := writeJSON(filepath.Join(*out, "capture.json"), proof); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(proof)
}

func runRestore(args []string) error {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	url := flags.String("nats", "", "NATS URL")
	stream := flags.String("stream", "", "stream name")
	from := flags.String("from", "", "snapshot directory")
	out := flags.String("out", "", "optional confirmation JSON file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var capture snapshotEvidence
	if err := readJSON(filepath.Join(*from, "capture.json"), &capture); err != nil {
		return err
	}
	if capture.Original.Info.Config.Name != *stream {
		return fmt.Errorf("archive is for %s, not %s", capture.Original.Info.Config.Name, *stream)
	}
	snap, digest, err := testnats.ReadSnapshotDir(*from)
	if err != nil {
		return err
	}
	if digest != capture.SHA256 {
		return fmt.Errorf("archive differs from capture digest")
	}
	conn, js, err := connect(*url)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := bustest.RequireFixtureServer(js); err != nil {
		return err
	}
	proof := restoreEvidence{Started: time.Now().UnixNano(), SHA256: digest}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := testnats.RestoreStream(ctx, conn, *stream, snap); err != nil {
		return err
	}
	proof.State, err = readStream(conn, *stream)
	if err != nil {
		return err
	}
	proof.Confirmed = time.Now().UnixNano()
	if proof.State.Info.State.LastSeq != capture.Original.Info.State.LastSeq || proof.State.Info.State.Msgs != capture.Original.Info.State.Msgs {
		return fmt.Errorf("restored state differs from captured state: %+v, captured %+v", proof.State.Info.State, capture.Original.Info.State)
	}
	if *out != "" {
		if err := writeJSON(*out, proof); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(proof)
}
