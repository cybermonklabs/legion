package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const productionFlagsFile = "production-flags.json"

type productionFlags struct {
	Instance        string            `json:"instance"`
	ReadAt          time.Time         `json:"read_at"`
	Tier            string            `json:"tier"`
	Edition         string            `json:"edition"`
	DatabaseVersion string            `json:"database_version"`
	Flags           map[string]string `json:"flags"`
}

func runProductionFlags(args []string) error {
	return productionFlagsCommand(context.Background(), args, googleTokenSource, time.Now)
}

func productionFlagsCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), now func() time.Time) error {
	fs := newCommandFlagSet("production-flags", "-project <project> -instance <name> -out <file> [-api <url>]",
		`Reads one Cloud SQL instance from the Admin API (GET `+campaignSQLAdmin+`/projects/<project>/instances/<name>)
as this process's Google identity (Application Default Credentials) and writes its database flags as
one JSON file, to which cluster.sh prepare, shape, calibrate, derive and failover hold a scratch
instance before any load (--production-flags). Any answer but 200, another instance's and one that
lists no flag are refused, naming the call, and write no file.

JSON fields: instance, read_at (when the read began, UTC), tier, edition, database_version and flags
(each database flag's value under its name, as the Admin API gives it).`)
	project := fs.String("project", "", "the Google project the instance lives in (required)")
	instance := fs.String("instance", "", "the Cloud SQL instance's name (required)")
	out := fs.String("out", "", "where the file is written (required)")
	api := fs.String("api", campaignSQLAdmin, "the Cloud SQL Admin API's versioned base URL, for a test server")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *project == "":
		return errors.New("-project is required: the Google project the Cloud SQL instance lives in")
	case *instance == "":
		return errors.New("-instance is required: the Cloud SQL instance's name")
	case *out == "":
		return errors.New("-out is required: where the instance's flags are written")
	}
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	read, err := readProductionFlags(ctx, *api, tokens, *project, *instance, now())
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, read); err != nil {
		return err
	}
	newLogger("production-flags").Printf("wrote %s: the %s of %s (%s, %s, %s), read at %s",
		*out, plural(len(read.Flags), "flag"), read.Instance, read.Tier, read.Edition, read.DatabaseVersion, stampUTC(read.ReadAt))
	return nil
}

func readProductionFlags(ctx context.Context, api string, tokens oauth2.TokenSource, project, instance string, at time.Time) (productionFlags, error) {
	endpoint := api + "/projects/" + url.PathEscape(project) + "/instances/" + url.PathEscape(instance)
	call := "GET " + endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return productionFlags{}, err
	}
	bearer, err := cloudsqlBearer(tokens)
	if err != nil {
		return productionFlags{}, fmt.Errorf("%s: %w", call, err)
	}
	req.Header.Set("Authorization", bearer)
	resp, err := shortClient.Do(req)
	if err != nil {
		return productionFlags{}, fmt.Errorf("%s failed: %w", call, err)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<24))
	_ = resp.Body.Close()
	if err != nil {
		return productionFlags{}, fmt.Errorf("%s failed: %w", call, err)
	}
	if resp.StatusCode != http.StatusOK {
		return productionFlags{}, fmt.Errorf("%s answered %d: %s", call, resp.StatusCode, trunc(b))
	}
	var answer struct {
		Name            string `json:"name"`
		DatabaseVersion string `json:"databaseVersion"`
		Settings        struct {
			Tier          string `json:"tier"`
			Edition       string `json:"edition"`
			DatabaseFlags []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"databaseFlags"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(b, &answer); err != nil {
		return productionFlags{}, fmt.Errorf("%s answered no instance: %w", call, err)
	}
	if answer.Name != instance {
		return productionFlags{}, fmt.Errorf("%s answered the instance %q", call, answer.Name)
	}
	if len(answer.Settings.DatabaseFlags) == 0 {
		return productionFlags{}, fmt.Errorf("%s lists no database flag, so no instance can be held to them", call)
	}
	read := productionFlags{Instance: answer.Name, ReadAt: at.UTC(), Tier: answer.Settings.Tier, Edition: answer.Settings.Edition,
		DatabaseVersion: answer.DatabaseVersion, Flags: map[string]string{}}
	for _, f := range answer.Settings.DatabaseFlags {
		read.Flags[f.Name] = f.Value
	}
	return read, nil
}

func (p productionFlags) changes(before productionFlags) []string {
	var out []string
	change := func(what, from, to string) {
		if from != to {
			out = append(out, fmt.Sprintf("%s from %s to %s", what, cmp.Or(from, "none"), cmp.Or(to, "none")))
		}
	}
	change("tier", before.Tier, p.Tier)
	change("edition", before.Edition, p.Edition)
	change("database_version", before.DatabaseVersion, p.DatabaseVersion)
	names := slices.Concat(slices.Collect(maps.Keys(before.Flags)), slices.Collect(maps.Keys(p.Flags)))
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		change(name, before.Flags[name], p.Flags[name])
	}
	return out
}

func (p productionFlags) list() string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Flags)) {
		out = append(out, name+"="+p.Flags[name])
	}
	return strings.Join(out, ", ")
}
