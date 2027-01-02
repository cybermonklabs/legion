package main

import (
	_ "embed"
	"errors"
	"io"
)

//go:embed replay-2026-10-26.json
var replayDefaultManifest []byte

//go:embed cluster/replay-residual.md
var replayResidualText []byte

func runReplayInput(args []string, w io.Writer) error {
	fs := newCommandFlagSet("replay-input", "<manifest|residual>", "Prints the replay manifest or residual notes the binary carries for cluster.sh.")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("name manifest or residual")
	}
	var b []byte
	switch fs.Arg(0) {
	case "manifest":
		b = replayDefaultManifest
	case "residual":
		b = replayResidualText
	default:
		return errors.New("name manifest or residual")
	}
	_, err := w.Write(b)
	return err
}
