package main

// loadgen delivery-settings gives a copy that holds no delivery settings those of the repository
// Dispatch is deployed from, through the copy's own route, PUT /api/v1/settings/delivery, as an
// operator gives a Dispatch its settings. The route first has the GitHub App read the deploy
// repository, and on the copy the App's GitHub is the fake, so the command runs once the copy's
// Dispatch and the fake serve. The merges driver reads the settings (deliverySettingsOf), and a copy
// holds none where its source, a seed or production's dump, holds none. Its record,
// delivery-settings.json, is kept beside the copy, so each later run on the copy still says the
// settings are the load test's (merges.json's settings_given, through loadgen run -merge-settings).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"time"
)

// deliverySettingsTimeout bounds the whole of one delivery-settings run.
const deliverySettingsTimeout = 5 * time.Minute

// deliverySettingsPath is the settings route the command reads and writes.
const deliverySettingsPath = "/api/v1/settings/delivery"

// deliverySettingsSession is the session the command's write names: a bearer that proves no session
// of its own, as the replay's personal token proves none, names one in the body.
const deliverySettingsSession = "loadgen-delivery-settings"

// deliverySettingsInput is the body of PUT /api/v1/settings/delivery in the route's own shape
// (internal/dispatch/api/settings_delivery.go), with the members the load test's settings set;
// the route stores null for each optional job name it is not sent.
type deliverySettingsInput struct {
	DeployRepo           string         `json:"deploy_repo"`
	DeployWorkflowPath   string         `json:"deploy_workflow_path"`
	ProductionJobNames   []string       `json:"production_job_names"`
	PRChecksWorkflowPath string         `json:"pr_checks_workflow_path"`
	PopulationAuthors    []string       `json:"population_authors"`
	Actor                map[string]any `json:"actor"`
}

// mergesDeliverySettings are the settings the command gives. Their deploy repository is
// theorem-labs/agent-infra, the repository Dispatch is deployed from, with its deploy workflow,
// envoy.yaml, whose push runs on main apply each program as a job named by the program's key,
// dispatch's among them, and the workflow of its pull requests' checks; their population is the
// authors of its pull requests merged on 2026-11-30, the mix's named day (a GitHub search of the
// repository).
var mergesDeliverySettings = deliverySettingsInput{
	DeployRepo:           "theorem-labs/agent-infra",
	DeployWorkflowPath:   ".github/workflows/envoy.yaml",
	ProductionJobNames:   []string{"dispatch"},
	PRChecksWorkflowPath: ".github/workflows/pull-request.yaml",
	PopulationAuthors:    []string{"legion-implementer[bot]", "sjawhar-agent[bot]", "theorem-labs-main-push[bot]", "legion-reviewer[bot]"},
	Actor:                sessionActor(deliverySettingsSession),
}

// deliverySettingsRecord is delivery-settings.json: whether the load test gave the copy its
// delivery settings, and when it gave them, or when it found the copy holding settings it had not
// given.
type deliverySettingsRecord struct {
	Given bool      `json:"given"`
	At    time.Time `json:"at"`
}

func runDeliverySettings(args []string) error {
	fs := newCommandFlagSet("delivery-settings", "", "")
	dispatchURL := fs.String("url", "", "the copy's Dispatch, once it and the GitHub fake serve (required)")
	tokenFile := fs.String("token-file", "", "file holding a personal token of the copy, the replay's (loadgen mix-credentials' personal-token), the bearer of the read and the write (required; never printed)")
	out := fs.String("out", "", "the record, delivery-settings.json beside the copy, which loadgen run -merge-settings reads; one that says the settings were given is kept as it is (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen delivery-settings -url <dispatch url> -token-file <path> -out delivery-settings.json")
		_, _ = fmt.Fprintln(fs.Output(), "Reads the copy's delivery settings (GET "+deliverySettingsPath+"). A copy that holds none gets those of")
		_, _ = fmt.Fprintln(fs.Output(), mergesDeliverySettings.DeployRepo+" through the route's own write (PUT "+deliverySettingsPath+"), which the merges")
		_, _ = fmt.Fprintln(fs.Output(), "driver reads; a copy that holds settings keeps them. The record says whether the load test gave them,")
		_, _ = fmt.Fprintln(fs.Output(), "and when: {\"given\": bool, \"at\": time}. A record that says given is kept, and nothing is read or")
		_, _ = fmt.Fprintln(fs.Output(), "written; with no record, held settings count as given where the write's own session ("+deliverySettingsSession+")")
		_, _ = fmt.Fprintln(fs.Output(), "wrote them. Exits non-zero, naming the answer's status and body, on a read or a write the route refuses.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *dispatchURL == "" || *tokenFile == "" || *out == "":
		return errors.New("-url, -token-file and -out are required: the copy's Dispatch, the bearer and the record")
	}
	if u, err := url.Parse(*dispatchURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("-url %q is no http(s) address", *dispatchURL)
	}
	var token string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), deliverySettingsTimeout)
	defer cancel()
	return giveDeliverySettings(ctx, newAPI(*dispatchURL, token, 1), *out, newLogger("delivery-settings"))
}

// giveDeliverySettings gives the copy that a reaches mergesDeliverySettings where it holds no
// delivery settings, and writes the record at out. A record at out that says the settings were
// given is kept, and the copy is not read: the settings it holds are the ones the load test gave.
// With no such record, settings the copy holds count as given where this command's own session
// wrote them, as on a copy where an earlier run gave them and a new runner holds no record.
func giveDeliverySettings(ctx context.Context, a *api, out string, lg *log.Logger) error {
	b, err := os.ReadFile(out)
	switch {
	case err == nil:
		var kept deliverySettingsRecord
		if err := json.Unmarshal(b, &kept); err != nil || kept.At.IsZero() {
			return fmt.Errorf("-out %s is not a record of loadgen delivery-settings", out)
		}
		if kept.Given {
			lg.Printf("%s says the load test gave the copy its delivery settings at %s: kept", out, kept.At.Format(time.RFC3339))
			return nil
		}
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("-out: %w", err)
	}
	res := a.callRetry(ctx, http.MethodGet, deliverySettingsPath, who{}, nil)
	if res.err != nil || res.status != http.StatusOK {
		return fmt.Errorf("GET %s answered %s", deliverySettingsPath, answerOf(res))
	}
	var held *struct {
		DeployRepo string `json:"deploy_repo"`
		UpdatedBy  struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"updated_by"`
	}
	if err := json.Unmarshal(res.body, &held); err != nil {
		return fmt.Errorf("GET %s answered no settings and no null: %w", deliverySettingsPath, err)
	}
	if held != nil {
		given := held.UpdatedBy.Kind == "session" && held.UpdatedBy.ID == deliverySettingsSession
		if err := writeIndentedJSON(out, deliverySettingsRecord{Given: given, At: time.Now().UTC()}); err != nil {
			return err
		}
		if given {
			lg.Printf("the copy holds the delivery settings of %s that %s wrote: the load test gave them; %s records it", held.DeployRepo, deliverySettingsSession, out)
		} else {
			lg.Printf("the copy holds delivery settings of its own, deploy repository %s: gave none; %s records it", held.DeployRepo, out)
		}
		return nil
	}
	res = a.callRetry(ctx, http.MethodPut, deliverySettingsPath, who{}, mergesDeliverySettings)
	if !res.ok() {
		return fmt.Errorf("PUT %s refused the delivery settings of %s: %s", deliverySettingsPath, mergesDeliverySettings.DeployRepo, answerOf(res))
	}
	if err := writeIndentedJSON(out, deliverySettingsRecord{Given: true, At: time.Now().UTC()}); err != nil {
		return err
	}
	lg.Printf("the copy held no delivery settings: gave those of %s, deploy workflow %s, by %d population authors, for the merges driver; %s records it",
		mergesDeliverySettings.DeployRepo, mergesDeliverySettings.DeployWorkflowPath, len(mergesDeliverySettings.PopulationAuthors), out)
	return nil
}
