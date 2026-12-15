package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/cijobs"
)

type exclusions []string

func (x *exclusions) String() string { return strings.Join(*x, ",") }
func (x *exclusions) Set(value string) error {
	if strings.Count(value, "/") != 1 || strings.ContainsAny(value, "?\\\n\r") {
		return errors.New("-exclude-repo needs owner/repository")
	}
	*x = append(*x, value)
	return nil
}
func collectionCommand(args []string, stdout, stderr io.Writer) int {
	name := args[0]
	if name == "upload" {
		return uploadCommand(args[1:], stdout, stderr)
	}
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(stderr)
	if name == "next-at" {
		path := f.String("state", "", "collection state file")
		if err := f.Parse(args[1:]); err != nil {
			if err == flag.ErrHelp {
				return 0
			}
			return 2
		}
		if *path == "" || f.NArg() != 0 {
			fmt.Fprintln(stderr, "next-at requires -state <file>")
			return 2
		}
		state, err := cijobs.LoadState(*path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, state.NextAt.Format(time.RFC3339Nano))
		return 0
	}
	dir := f.String("dir", "", "private collection directory on the issue volume")
	installation := f.String("installation", "", "installation id from the daemon evidence")
	route := f.String("route", "broker", "GitHub route: broker; no runtime gh route")
	owners := f.String("primary-owners", "", "comma-separated owners reached by GITHUB_READ; defaults to population owners")
	profile := f.String("alternate-profile", "", "operator-supplied broker read profile for other owners")
	alternateReason := f.String("alternate-reason", "", "reason for the alternate App's broker grant")
	var project, endText, reason string
	var partBytes int64 = cijobs.DefaultPartBytes
	var resume bool
	batchSeconds, maxCalls := cijobs.DefaultBatchSeconds, 0
	var excluded, rereadRepos exclusions
	var dayText, inventoryPath, privatePath, rereadOut, actionsState, actionsRecords string
	if name == "population" {
		f.StringVar(&project, "project", "", "GCP project for Cloud Logging fallback")
		f.Var(&excluded, "exclude-repo", "repository listed but never read; repeat for each authorized exclusion")
		f.StringVar(&reason, "exclude-reason", "", "authorization or policy reason for the excluded repositories")
	}
	if name == "census" || name == "collect" {
		f.StringVar(&endText, "window-end", "", "exclusive RFC3339 UTC midnight ending the seven-day window")
	}
	if name == "collect" {
		f.StringVar(&actionsState, "actions-state", "", "directory in the Actions-history cache format (runs.tsv and jobs/DAY.tsv); it answers the record-free Actions reads it holds, and GitHub does not see them")
		f.StringVar(&actionsRecords, "actions-records", "", "the records directory of the -actions-state directory's owner (REPO/DAY/runs, jobs and attempts); with it the two answer every Actions read they hold whole")
	}
	if name == "reread" {
		f.StringVar(&dayText, "day", "", "UTC day of the inventory's window to read again, YYYY-MM-DD")
		f.Var(&rereadRepos, "repo", "owner/repository to read again; repeat for each, every one of this installation")
		f.StringVar(&inventoryPath, "inventory", "", "the ci-inventory.json to compare with")
		f.StringVar(&privatePath, "private", "", "the inventory's ci-inventory-private.json")
		f.StringVar(&rereadOut, "out", "", "result file; default ci-reread-<installation>-<day>.json in -dir")
	}
	if name == "collect" || name == "reread" {
		f.Int64Var(&partBytes, "part-bytes", cijobs.DefaultPartBytes, "close compressed parts at this size; 0 closes at each batch end; maximum 26214400")
		f.BoolVar(&resume, "resume-after-limit", false, "explicitly authorize a saved secondary-limit stop to resume")
		f.IntVar(&batchSeconds, "batch-seconds", cijobs.DefaultBatchSeconds, "admission cutoff seconds, from 1 through 170; reserves a complete read inside the 170-second maximum")
		f.IntVar(&maxCalls, "max-calls", 0, "optional batch request cap; 0 uses only the pacer's limits")
	}
	if err := f.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *route != "broker" {
		fmt.Fprintf(stderr, "unsupported -route %q; use broker\n", *route)
		return 2
	}
	if *dir == "" || *installation == "" || f.NArg() != 0 || *route != "broker" || name == "population" && project == "" || len(excluded) > 0 && reason == "" || (name == "census" || name == "collect") && endText == "" || name == "reread" && (dayText == "" || len(rereadRepos) == 0 || inventoryPath == "" || privatePath == "") || batchSeconds < 1 || batchSeconds > 170 || partBytes < 0 || partBytes > cijobs.MaxPartBytes || maxCalls < 0 {
		fmt.Fprintln(stderr, "set the required -dir, -installation, -project (population), -window-end (census/collect), -day, -repo, -inventory and -private (reread), and -exclude-reason with exclusions; use -h for ranges")
		return 2
	}
	var day time.Time
	if dayText != "" {
		var err error
		if day, err = time.Parse(time.DateOnly, dayText); err != nil {
			fmt.Fprintln(stderr, "-day must be a UTC date, YYYY-MM-DD")
			return 2
		}
	}
	var end time.Time
	if endText != "" {
		var err error
		end, err = time.Parse(time.RFC3339, endText)
		if err != nil || !strings.HasSuffix(endText, "Z") || !end.Equal(end.UTC().Truncate(24*time.Hour)) {
			fmt.Fprintln(stderr, "-window-end must be an RFC3339 UTC midnight ending in Z")
			return 2
		}
	}
	if actionsRecords != "" && actionsState == "" {
		fmt.Fprintln(stderr, "-actions-records needs -actions-state: the records answer only the runs that directory lists")
		return 2
	}
	var store *cijobs.ActionsState
	if actionsState != "" {
		var err error
		if store, err = cijobs.OpenActionsState(actionsState); err != nil {
			fmt.Fprintln(stderr, "-actions-state:", err)
			return 2
		}
		if actionsRecords != "" {
			if err = store.UseRecords(actionsRecords); err != nil {
				fmt.Fprintln(stderr, "-actions-records:", err)
				return 2
			}
		}
	}
	absolute, err := filepath.Abs(*dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	*dir = absolute
	if err = os.MkdirAll(*dir, 0700); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	engine := cijobs.Engine{ActionsState: store}
	// Consume and unset the bearer before log readers can start a child.
	engine.Transport, err = cijobs.NewHTTPTransport()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	ctx := context.Background()
	var logs []byte
	var population cijobs.Population
	if name == "population" {
		logs, err = cijobs.ReadPopulationLogs(ctx, project, nil)
		if err == nil {
			population, err = cijobs.PopulationFromLogs(logs, "5341240")
		}
	} else {
		var raw []byte
		raw, err = os.ReadFile(filepath.Join(*dir, "population.json"))
		if err == nil {
			err = json.Unmarshal(raw, &population)
		}
		if errors.Is(err, os.ErrNotExist) && name == "collect" {
			err = nil
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	primaryOwners := []string{}
	if *owners != "" {
		primaryOwners = strings.Split(*owners, ",")
	} else {
		for _, installation := range population.Installations {
			primaryOwners = append(primaryOwners, installation.Owner)
		}
	}
	engine.Transport = cijobs.Router{Owners: primaryOwners, Primary: engine.Transport, Broker: cijobs.BrokerTransport{Profile: *profile, Reason: *alternateReason, Dir: *dir}}
	switch name {
	case "population":
		population, err = engine.Population(ctx, *dir, *installation, logs, "5341240", excluded)
		if err == nil && len(excluded) > 0 {
			for i := range population.Installations {
				for j := range population.Installations[i].Repositories {
					repo := &population.Installations[i].Repositories[j]
					if slices.Contains(excluded, repo.Name) {
						repo.Excluded = reason
					}
				}
			}
			var raw []byte
			raw, err = json.MarshalIndent(population, "", "  ")
			if err == nil {
				err = os.WriteFile(filepath.Join(*dir, "population.json"), append(raw, '\n'), 0600)
			}
		}
		if err == nil {
			err = json.NewEncoder(stdout).Encode(population)
		}
	case "census":
		var c cijobs.Census
		c, err = engine.Census(ctx, *dir, *installation, end)
		if err == nil {
			err = json.NewEncoder(stdout).Encode(c)
			fmt.Fprintf(stderr, "repositories\twith runs\twindow runs\thours at 20%%\n%d\t%d\t%d\t%.2f\n", c.Repositories, c.WithRuns, c.Runs, c.Hours)
			keys := make([]string, 0, len(c.Calls))
			for kind := range c.Calls {
				keys = append(keys, kind)
			}
			slices.Sort(keys)
			for _, kind := range keys {
				fmt.Fprintf(stderr, "%s\t%d estimated calls\n", kind, c.Calls[kind])
			}
		}
	case "collect":
		engine.Log = func(b cijobs.Batch) { _ = json.NewEncoder(stderr).Encode(b) }
		b, e := engine.Collect(ctx, cijobs.Options{Dir: *dir, Installation: *installation, WindowEnd: end, PartBytes: partBytes, ResumeAfterLimit: resume, BatchSeconds: batchSeconds, MaxCalls: maxCalls})
		if e != nil {
			fmt.Fprintln(stderr, e)
		}
		if e = json.NewEncoder(stdout).Encode(b); e != nil {
			fmt.Fprintln(stderr, e)
			return 1
		}
		return b.Exit
	case "reread":
		engine.Log = func(b cijobs.Batch) { _ = json.NewEncoder(stderr).Encode(b) }
		b, result, e := engine.Reread(ctx, cijobs.RereadOptions{Collection: cijobs.Options{Dir: *dir, Installation: *installation, PartBytes: partBytes, ResumeAfterLimit: resume, BatchSeconds: batchSeconds, MaxCalls: maxCalls, Reread: &cijobs.RereadScope{Day: day, Repositories: rereadRepos}}, Inventory: inventoryPath, Private: privatePath, Out: rereadOut})
		if e != nil {
			fmt.Fprintln(stderr, e)
			if b.Exit == 0 {
				b.Exit = 1
			}
		}
		if e = json.NewEncoder(stdout).Encode(b); e != nil {
			fmt.Fprintln(stderr, e)
			return 1
		}
		if result != nil {
			if e = json.NewEncoder(stdout).Encode(result); e != nil {
				fmt.Fprintln(stderr, e)
				return 1
			}
			if !result.Agree {
				fmt.Fprintln(stderr, "the re-read disagrees with the inventory past 5% or could not finish its reads")
				return 1
			}
		}
		return b.Exit
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		var pause *cijobs.PausedError
		if errors.As(err, &pause) {
			return 10
		}
		return 1
	}
	return 0
}

func uploadCommand(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("upload", flag.ContinueOnError)
	f.SetOutput(stderr)
	dir := f.String("dir", "", "private collection directory on the issue volume")
	installation := f.String("installation", "", "installation id")
	issue := f.String("issue", "", "Dispatch issue for parts and checkpoint")
	flush := f.Bool("flush", false, "close the open part before uploading the whole local frontier")
	restore := f.Bool("restore", false, "restore missing uploaded parts and replay uploaded orphan parts")
	if err := f.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *dir == "" || *installation == "" || *issue == "" || f.NArg() != 0 {
		fmt.Fprintln(stderr, "upload requires -dir, -installation and -issue")
		return 2
	}
	absolute, err := filepath.Abs(*dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	engine := cijobs.Engine{Uploader: cijobs.DispatchUploader{Issue: *issue, Dir: absolute}}
	if err = engine.Upload(context.Background(), cijobs.UploadOptions{Dir: absolute, Installation: *installation, Flush: *flush, Restore: *restore}); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "upload complete")
	return 0
}
