package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	headroomMixFlag   = "--headroom-mix"
	headroomEditsFlag = "--headroom-edit-documents"
	headroomItemsFlag = "--headroom-mix-items"
)

// campaignStepFlags each give one headroom step a file, as F=FILE.
var campaignStepFlags = []string{headroomMixFlag, headroomEditsFlag, headroomItemsFlag}

// campaignLoadFlags name the files that run-job compresses where --mix is a load by agents.
var campaignLoadFlags = []string{"--mix", "--phase-mix", headroomMixFlag, "--" + editDocumentsFlag, headroomEditsFlag}

// campaignItemsFlags name the files that run-job compresses and gives a Secret each.
var campaignItemsFlags = []string{"--" + mixItemsFlag, headroomItemsFlag}

// campaignLoads names what the runs of a campaign send, so that its record tells the files of one
// campaign from another's.
type campaignLoads struct {
	MixSHA256           string            `json:"mix_sha256"`
	PhaseMixSHA256      string            `json:"phase_mix_sha256,omitempty"`
	MixItemsSHA256      string            `json:"mix_items_sha256,omitempty"`
	HeadroomMixSHA256   map[string]string `json:"headroom_mix_sha256,omitempty"`
	HeadroomEditsSHA256 map[string]string `json:"headroom_edit_documents_sha256,omitempty"`
	HeadroomItemsSHA256 map[string]string `json:"headroom_mix_items_sha256,omitempty"`
	Agents              int               `json:"agents,omitempty"`
	Share               float64           `json:"share,omitempty"`
}

// splitHeadroomMixes takes the headroom steps' own files out of the replay's arguments, since a run
// without headroom steps refuses them.
func splitHeadroomMixes(args []string) (rest, mixes []string) {
	for i := 0; i < len(args); i++ {
		if slices.Contains(campaignStepFlags, args[i]) && i+1 < len(args) {
			mixes = append(mixes, args[i], args[i+1])
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	return rest, mixes
}

// readLoads refuses, before the campaign makes anything, a load that its runs would refuse only
// beside a built copy.
func (cfg *campaignConfig) readLoads() error {
	path := argAfterFlag(cfg.ReplayArgs, "--mix")
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("--mix: %w", err)
	}
	var head struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return fmt.Errorf("--mix %s: %w", path, err)
	}
	loads := &campaignLoads{MixSHA256: sha256Hex(b)}
	if phase := argAfterFlag(cfg.ReplayArgs, "--phase-mix"); phase != "" {
		b, err := os.ReadFile(phase)
		if err != nil {
			return fmt.Errorf("--phase-mix: %w", err)
		}
		loads.PhaseMixSHA256 = sha256Hex(b)
	}
	var items *mixItemsInput
	if path := argAfterFlag(cfg.ReplayArgs, "--"+mixItemsFlag); path != "" {
		if items, err = readMixItems(path); err != nil {
			return err
		}
		loads.MixItemsSHA256 = items.sha256
	}
	if path := argAfterFlag(cfg.ReplayArgs, "--"+mixAgentSessionsFlag); path != "" {
		if _, err := readAgentSessions(path, 1); err != nil {
			return fmt.Errorf("--%s: %w", mixAgentSessionsFlag, err)
		}
	}
	if share := argAfterFlag(cfg.ReplayArgs, "--share"); share != "" {
		if loads.Share, err = strconv.ParseFloat(share, 64); err != nil {
			return fmt.Errorf("--share %q is not a number", share)
		}
		if err := checkMixShare(loads.Share); err != nil {
			return err
		}
		if loads.Share < 1 && cfg.Floors == floorsTenfold {
			return fmt.Errorf("--share %s sends a part of the load, which decides nothing about a run at ten times, and -floors %s counts each run: give no --share, or -floors none", share, floorsTenfold)
		}
	}
	cfg.Loads = loads
	if head.Schema != mixAgentsSchema {
		switch {
		case cfg.Floors == floorsTenfold:
			return fmt.Errorf("--mix %s has schema %d, a day's capture, and -floors %s holds each run to the planned load of a file of schema %d: give the file that loadgen mix-agents -target %d writes",
				path, head.Schema, floorsTenfold, mixAgentsSchema, tenfoldLiveSessions)
		case len(cfg.HeadroomMix) > 0:
			return fmt.Errorf("%s is for a load by agents, and --mix %s has schema %d: its headroom steps take its rate multiple times the factor", cfg.HeadroomMix[0], path, head.Schema)
		}
		return nil
	}
	mix, _, err := readCompleteMix("--mix", path)
	if err != nil {
		return err
	}
	loads.Agents = mix.Agents.Target
	if items != nil {
		if err := items.checkHour(mix, mix.Agents.Hour.UTC().Hour()); err != nil {
			return err
		}
	}
	for _, flag := range []string{"--rate-multiple", "--session-multiple"} {
		given, err := strconv.ParseFloat(argAfterFlag(cfg.ReplayArgs, flag), 64)
		if err != nil {
			return fmt.Errorf("%s is required: --mix %s is a load by agents, whose multiple is %g", flag, path, mix.Agents.Multiple)
		}
		if err := mix.Agents.checkMultiple(flag, given); err != nil {
			return err
		}
	}
	if want := mix.Agents.ScheduleSHA256; want != "" {
		var got string
		if b, err := os.ReadFile(cfg.Schedule); err == nil {
			got = sha256Hex(b)
		}
		if got != want {
			return fmt.Errorf("--mix %s is a load by agents that the schedule of SHA-256 %s shapes, and -schedule %q is not that file", path, want, cfg.Schedule)
		}
	}
	if loads.HeadroomMixSHA256, err = readHeadroomMixes(path, mix.Agents, cfg.Headroom, cfg.HeadroomMix); err != nil {
		return err
	}
	if loads.HeadroomEditsSHA256, err = readHeadroomEdits(mix.Agents, cfg.Headroom, cfg.HeadroomMix); err != nil {
		return err
	}
	loads.HeadroomItemsSHA256, err = readHeadroomItems(mix.Agents, cfg.Headroom, cfg.HeadroomMix)
	return err
}

var headroomFactorForm = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)(?:-([01][0-9]|2[0-3]))?$`)

// headroomFactor reads F or F-HH: how many times the measured load's agents a step after the hour has, and the
// hour of the day, in UTC, whose load it sends where that is not the measured one.
func headroomFactor(s string) (by float64, hour string, err error) {
	m := headroomFactorForm.FindStringSubmatch(s)
	if m == nil {
		return 0, "", fmt.Errorf("the headroom factor %q is neither F nor F-HH", s)
	}
	by, err = strconv.ParseFloat(m[1], 64)
	return by, m[2], err
}

// stepHour is the hour HH of the measured load's day, or the measured hour for a step that names none.
func (a *mixAgents) stepHour(hour string) (time.Time, error) {
	at := a.Hour.UTC()
	if hour == "" {
		return at, nil
	}
	of, err := strconv.Atoi(hour)
	return time.Date(at.Year(), at.Month(), at.Day(), of, 0, 0, 0, time.UTC), err
}

// headroomFiles reads the files that one of campaignStepFlags gives to the headroom steps, by their factors.
func headroomFiles(flag string, factors, args []string) (map[string]string, error) {
	files := map[string]string{}
	for i := 1; i < len(args); i += 2 {
		if args[i-1] != flag {
			continue
		}
		factor, file, ok := strings.Cut(args[i], "=")
		switch {
		case !ok || file == "":
			return nil, fmt.Errorf("%s %q is not F=FILE, a factor of -headroom and the file that its step takes", flag, args[i])
		case !slices.Contains(factors, factor):
			return nil, fmt.Errorf("%s %s names no factor of -headroom %q", flag, args[i], strings.Join(factors, ","))
		case files[factor] != "":
			return nil, fmt.Errorf("%s names the factor %s twice", flag, factor)
		}
		files[factor] = file
	}
	return files, nil
}

// readHeadroomEdits reads the edited documents that a step of another hour has of its own. A step without such a
// file takes those of the measured hour.
func readHeadroomEdits(a *mixAgents, factors, args []string) (map[string]string, error) {
	return readHourFiles(headroomEditsFlag, editDocumentsFlag, a, factors, args, func(file string) (time.Time, string, error) {
		edited, err := readEditDocuments(file)
		if err != nil {
			return time.Time{}, "", err
		}
		return edited.File.Hour, edited.SHA256, nil
	})
}

// readHeadroomItems reads the items that production's requests named in the hour of a step of another hour. A step
// without such a file draws without items, since those of the measured hour are not its own.
func readHeadroomItems(a *mixAgents, factors, args []string) (map[string]string, error) {
	return readHourFiles(headroomItemsFlag, mixItemsFlag, a, factors, args, func(file string) (time.Time, string, error) {
		items, err := readMixItems(file)
		if err != nil {
			return time.Time{}, "", err
		}
		return items.doc.Hour, items.sha256, nil
	})
}

// readHourFiles holds each file that flag gives a step of another hour to that hour, and gives its SHA-256.
func readHourFiles(flag, measured string, a *mixAgents, factors, args []string, read func(file string) (hour time.Time, sha256 string, err error)) (map[string]string, error) {
	files, err := headroomFiles(flag, factors, args)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	sums := map[string]string{}
	for factor, file := range files {
		_, hour, err := headroomFactor(factor)
		if err != nil {
			return nil, err
		}
		if hour == "" {
			return nil, fmt.Errorf("%s %s=%s is for a step of another hour, and this one has the measured hour, whose file --%s names", flag, factor, file, measured)
		}
		of, sum, err := read(file)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", flag, factor, err)
		}
		at, err := a.stepHour(hour)
		if err != nil {
			return nil, err
		}
		if !of.Equal(at) {
			return nil, fmt.Errorf("%s %s=%s is of the hour %s, and its step of %s", flag, factor, file, stampUTC(of), stampUTC(at))
		}
		sums[factor] = sum
	}
	return sums, nil
}

// readHeadroomMixes holds each headroom step's load to the same week and hour as the measured one, or to the hour
// of the same day that its factor names, for the factor times its agents: no multiple or share takes a load by
// agents above its own file.
func readHeadroomMixes(path string, a *mixAgents, factors, args []string) (map[string]string, error) {
	files, err := headroomFiles(headroomMixFlag, factors, args)
	if err != nil {
		return nil, err
	}
	sums := map[string]string{}
	for _, factor := range factors {
		by, hour, err := headroomFactor(factor)
		if err != nil {
			return nil, err
		}
		want, file := int(math.Round(float64(a.Target)*by)), files[factor]
		if file == "" {
			return nil, fmt.Errorf("-headroom %s needs %s %s=FILE: --mix %s is a load by agents; make FILE with loadgen mix-agents and the flags that made --mix, but -target %d",
				factor, headroomMixFlag, factor, path, want)
		}
		step, sum, err := readCompleteMix(headroomMixFlag+" "+factor, file)
		if err != nil {
			return nil, err
		}
		b := step.Agents
		if b == nil {
			return nil, fmt.Errorf("%s %s=%s has schema %d, and not %d, a load by agents", headroomMixFlag, factor, file, step.Schema, mixAgentsSchema)
		}
		type part struct {
			name      string
			mix, step any
		}
		at, err := a.stepHour(hour)
		if err != nil {
			return nil, err
		}
		same := "the same week and hour"
		parts := []part{{"week_sha256", a.WeekSHA256, b.WeekSHA256}, {"capture_sha256", a.CaptureSHA256, b.CaptureSHA256}}
		if hour == "" {
			parts = append(parts, part{"hour_sha256", a.HourSHA256, b.HourSHA256}, part{"schedule_sha256", a.ScheduleSHA256, b.ScheduleSHA256},
				part{"registered", a.Registered, b.Registered}, part{"closes", a.Closes, b.Closes}, part{"chosen_by", a.ChosenBy, b.ChosenBy})
		} else {
			same = "the same week from " + hour + ":00Z of the same day on"
		}
		for _, p := range append([]part{{"hour", at, b.Hour.UTC()}}, parts...) {
			if !reflect.DeepEqual(p.mix, p.step) {
				return nil, fmt.Errorf("%s %s=%s has another agents.%s than --mix %s: it is no load of %s", headroomMixFlag, factor, file, p.name, path, same)
			}
		}
		if b.Target != want {
			return nil, fmt.Errorf("%s %s=%s is a load of %d agents, and not of %d, the factor times those of --mix", headroomMixFlag, factor, file, b.Target, want)
		}
		sums[factor] = sum
	}
	return sums, nil
}

// carriedSize is what a file adds to its Job's Secret: run-job compresses the loads of a campaign
// by agents, two of which are larger than one Secret.
func (cfg campaignConfig) carriedSize(flag, path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("no regular file")
	}
	compressed := slices.Contains(campaignItemsFlags, flag) || cfg.Loads != nil && cfg.Loads.Agents > 0 && slices.Contains(campaignLoadFlags, flag)
	if !compressed || strings.HasSuffix(path, ".gz") {
		return info.Size(), nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write(b); err != nil {
		return 0, err
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	return int64(packed.Len()), nil
}
