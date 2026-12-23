package main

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

const deliverySettingsTimeout = 5 * time.Minute

const deliverySettingsPath = "/api/v1/settings/delivery"

const deliverySettingsSession = "loadgen-delivery-settings"

type deliverySettingsInput struct {
	DeployRepo           string         `json:"deploy_repo"`
	DeployWorkflowPath   string         `json:"deploy_workflow_path"`
	ProductionJobNames   []string       `json:"production_job_names"`
	PRChecksWorkflowPath string         `json:"pr_checks_workflow_path"`
	PopulationAuthors    []string       `json:"population_authors"`
	Actor                map[string]any `json:"actor"`
}

var mergesDeliverySettings = deliverySettingsInput{
	DeployRepo:           "theorem-labs/agent-infra",
	DeployWorkflowPath:   ".github/workflows/envoy.yaml",
	ProductionJobNames:   []string{"dispatch"},
	PRChecksWorkflowPath: ".github/workflows/pull-request.yaml",
	PopulationAuthors:    []string{"legion-implementer[bot]", "sjawhar-agent[bot]", "theorem-labs-main-push[bot]", "legion-reviewer[bot]"},
	Actor:                sessionActor(deliverySettingsSession),
}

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
