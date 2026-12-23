package main

import (
	"encoding/json"
	"fmt"
	"time"
)

type bundleVerification struct {
	Project      string    `json:"project"`
	At           time.Time `json:"at"`
	Until        time.Time `json:"until"`
	MetaSHA256   string    `json:"bundle_meta_sha256"`
	Files        int       `json:"files"`
	Issues       int       `json:"issues"`
	WindowEvents int       `json:"window_events"`
	Roster       int       `json:"roster"`
}

func runReplayVerifyBundle(args []string) error {
	fl := newCommandFlagSet("replay-verify-bundle", "-dir <bundle dir>", "Checks every file listed in bundle.meta.json against its SHA-256. Prints JSON counts, not the bundle's contents.")
	dir := fl.String("dir", "", "bundle directory")
	if err := parseCommandFlags(fl, args); err != nil {
		return err
	}
	if *dir == "" || fl.NArg() != 0 {
		return fmt.Errorf("usage: loadgen replay-verify-bundle -dir <bundle>")
	}
	v, err := verifyBundle(*dir)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
	return nil
}

func verifyBundle(dir string) (bundleVerification, error) {
	b, err := readBundle(dir)
	if err != nil {
		return bundleVerification{}, fmt.Errorf("bundle %s: %w", dir, err)
	}
	return bundleVerification{
		Project: b.Meta.Project, At: b.Meta.At, Until: b.Meta.Until, MetaSHA256: b.MetaSHA256,
		Files: len(b.Meta.Files), Issues: countExisting(b.State.Issues), WindowEvents: len(b.Window),
		Roster: len(b.Roster),
	}, nil
}
