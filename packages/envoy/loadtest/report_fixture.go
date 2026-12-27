package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

const replayPreparedFile = "replay-prepared.json"

type fixturePreparation struct {
	Ran            *bool  `json:"ran"`
	SeedDumpSHA256 string `json:"seed_dump_sha256"`
	Project        string `json:"project"`
	Person         string `json:"person"`
	EventsChanged  *int64 `json:"events_changed"`
	Unread         string `json:"unread,omitempty"`
}

func readStepFixturePreparation(step string) *fixturePreparation {
	record, found, err := readStepFile[struct {
		Preparation *fixturePreparation `json:"fixture_preparation"`
	}](filepath.Join(step, replayPreparedFile), "replay preparation", "a replay preparation record", true)
	if err != nil {
		return &fixturePreparation{Unread: err.Error()}
	}
	if !found {
		return nil
	}
	return record.Preparation
}

func renderFixturePreparationMarkdown(b *strings.Builder, preparation *fixturePreparation) {
	fmt.Fprint(b, "\n## Fixture preparation\n\n")
	switch {
	case preparation == nil:
		fmt.Fprintf(b, "Unrecorded: %s supplies no fixture_preparation record; whether preparation ran is not established.\n", replayPreparedFile)
	case preparation.Unread != "":
		fmt.Fprintf(b, "Unmeasured: %s\n", preparation.Unread)
	case preparation.Ran == nil:
		fmt.Fprintln(b, "Unrecorded: the preparation record does not state whether fixture preparation ran.")
	case !*preparation.Ran:
		fmt.Fprintln(b, "The preparation record states that fixture preparation did not run.")
	case preparation.EventsChanged == nil || *preparation.EventsChanged < 0 || preparation.SeedDumpSHA256 == "":
		fmt.Fprintln(b, "Unmeasured: the record says fixture preparation ran but lacks a valid changed-event count or source checksum.")
	default:
		fmt.Fprintf(b, "Fixture preparation ran: changed %d project.created event(s) for project %s, person %s. Source seed dump SHA-256: `%s`.\n",
			*preparation.EventsChanged, preparation.Project, preparation.Person, preparation.SeedDumpSHA256)
	}
}
