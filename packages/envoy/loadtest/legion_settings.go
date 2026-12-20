package main

// loadgen legion-settings: names the Legion daemons' stand-in (loadgen stub-legion) in each
// project's Legion setting through Dispatch's own route, PUT /api/v2/projects/{key}/legion/daemon,
// as a person the server knows (setPerson): on a cluster copy, which takes no person in a header,
// that person signs in through the stand-in issuer the runner's environment names. A project the
// copy lacks, as a seed does, is made first through POST /api/v1/projects.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// legionSettingsTimeout bounds the whole of one legion-settings run, its sign-in included.
const legionSettingsTimeout = 5 * time.Minute

// legionProjectKey is a project key as Dispatch takes one in a path.
var legionProjectKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)

// legionSettingsOptions is what `loadgen legion-settings` was given.
type legionSettingsOptions struct {
	dispatchURL, stateURL, person string
	projects                      []string
}

func legionSettingsArgs(args []string) (legionSettingsOptions, error) {
	fs := newCommandFlagSet("legion-settings", "", "")
	dispatchURL := fs.String("dispatch-url", "", "the Dispatch whose projects are set (required)")
	stateURL := fs.String("state-url", "", "the Legion daemons' stand-in's address as Dispatch reaches it, the state_url each project's setting names (required)")
	person := fs.String("person", "", "the person who sets each project's Legion daemon, signed in as loadgen signs in every person (required)")
	projects := fs.String("projects", "", "the comma-separated keys of the projects to set (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen legion-settings -dispatch-url <url> -state-url <url> -person <name> -projects <KEY,...>")
		_, _ = fmt.Fprintln(fs.Output(), "Names -state-url in each project's Legion setting through Dispatch's own route, as -person, making a")
		_, _ = fmt.Fprintln(fs.Output(), "project Dispatch lacks first. Exits non-zero, naming the project and Dispatch's answer, on any other answer.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return legionSettingsOptions{}, err
	}
	opts := legionSettingsOptions{dispatchURL: strings.TrimRight(*dispatchURL, "/"), stateURL: *stateURL, person: *person}
	for _, key := range strings.Split(*projects, ",") {
		if key = strings.TrimSpace(key); key != "" {
			opts.projects = append(opts.projects, key)
		}
	}
	switch {
	case fs.NArg() > 0:
		return legionSettingsOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case opts.dispatchURL == "" || opts.stateURL == "" || opts.person == "" || len(opts.projects) == 0:
		return legionSettingsOptions{}, errors.New("-dispatch-url, -state-url, -person and -projects are required")
	}
	for _, raw := range []string{opts.dispatchURL, opts.stateURL} {
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return legionSettingsOptions{}, fmt.Errorf("%q is no http(s) address", raw)
		}
	}
	for _, key := range opts.projects {
		if !legionProjectKey.MatchString(key) {
			return legionSettingsOptions{}, fmt.Errorf("-projects names %q, which is no project key", key)
		}
	}
	return opts, nil
}

func runLegionSettings(args []string) error {
	opts, err := legionSettingsArgs(args)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), legionSettingsTimeout)
	defer cancel()
	if err := setLegionDaemons(ctx, newAPI(opts.dispatchURL, "", 1), opts); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stdout, "loadgen legion-settings: %d projects name %s as their Legion daemon\n", len(opts.projects), opts.stateURL)
	return nil
}

// setLegionDaemons names opts.stateURL in each project's Legion setting, as opts.person, making a
// project Dispatch answers 404 for first; any other answer than 200 to the setting, or than a 2xx
// to the project's making, stops it, naming the project and the answer.
func setLegionDaemons(ctx context.Context, a *api, opts legionSettingsOptions) error {
	w := who{person: opts.person}
	setting := map[string]string{"state_url": opts.stateURL}
	for _, key := range opts.projects {
		path := "/api/v2/projects/" + key + "/legion/daemon"
		res := a.callRetry(ctx, http.MethodPut, path, w, setting)
		if res.err == nil && res.status == http.StatusNotFound {
			made := a.callRetry(ctx, http.MethodPost, "/api/v1/projects", w, map[string]string{"key": key, "name": "Legion stand-in " + key})
			if !made.ok() {
				return fmt.Errorf("the copy holds no project %s, which the Legion sample names, and making it answered %s", key, answerOf(made))
			}
			res = a.callRetry(ctx, http.MethodPut, path, w, setting)
		}
		if res.err != nil || res.status != http.StatusOK {
			return fmt.Errorf("naming %s in %s's Legion setting answered %s", opts.stateURL, key, answerOf(res))
		}
	}
	return nil
}

// answerOf is a call's answer in words: its status and body, or the error that left it none.
func answerOf(res callResult) string {
	if res.err != nil {
		return res.err.Error()
	}
	return fmt.Sprintf("%d %s", res.status, strings.TrimSpace(string(res.body)))
}
