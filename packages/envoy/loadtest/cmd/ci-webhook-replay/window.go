package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	offlineAndLive        = time.Hour
	shortRunsDeliveries   = 60
	minuteRun, controlRun = "minute", "control"
)

func window(args []string) error {
	flags := flag.NewFlagSet("window", flag.ContinueOnError)
	ratesPath := flags.String("rates", "", "rates file")
	dir := flags.String("out", "", "the directory for repositories.txt, checks.txt, pulls.tsv and heads.tsv")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *ratesPath == "" || *dir == "" {
		return errors.New("window needs -rates and -out")
	}
	raw, err := os.ReadFile(*ratesPath)
	if err != nil {
		return err
	}
	var rates ratesFile
	if err := json.Unmarshal(raw, &rates); err != nil {
		return fmt.Errorf("%s: %w", *ratesPath, err)
	}
	seeds, err := windowSeeds(rates)
	if err != nil {
		return err
	}
	for name, lines := range map[string][]string{"repositories.txt": seeds.repositories, "checks.txt": seeds.checks, "pulls.tsv": seeds.pulls, "heads.tsv": seeds.heads} {
		if err := os.WriteFile(filepath.Join(*dir, name), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			return err
		}
	}
	return nil
}

type seeds struct {
	repositories, checks, pulls, heads []string
}

type sentHeads struct {
	phase        string
	first, heads int64
}

func headsSent(rates ratesFile) ([]sentHeads, error) {
	if rates.HeadsEvery <= 0 {
		return nil, errors.New("the rates file gives no new heads (heads_every)")
	}
	var out []sentHeads
	next := int64(0)
	add := func(phase string, checkRuns float64) {
		n := max(int64(checkRuns), 1)
		out = append(out, sentHeads{phase: phase, first: next, heads: (n-1)/rates.HeadsEvery + 1})
		next += n/rates.HeadsEvery + 1
	}
	checkRunRate := func(p phase) (checkRuns, all float64) {
		for _, c := range p.Classes {
			all += c.Rate
			if c.Event == "check_run" {
				checkRuns += c.Rate
			}
		}
		return checkRuns, all
	}
	at := slices.IndexFunc(rates.Phases, func(p phase) bool { return p.Name == "1x" })
	if at < 0 {
		return nil, errors.New("the rates file has no phase 1x")
	}
	ordinary, all := checkRunRate(rates.Phases[at])
	if ordinary <= 0 {
		return nil, errors.New("the phase 1x sends no check run")
	}
	add(minuteRun, shortRunsDeliveries*ordinary/all)
	add(controlRun, shortRunsDeliveries)
	for _, p := range rates.Phases {
		length, err := time.ParseDuration(p.Duration)
		if err != nil {
			return nil, fmt.Errorf("phase %s: %w", p.Name, err)
		}
		rate, _ := checkRunRate(p)
		add(p.Name, rate*length.Seconds())
	}
	add("offline", ordinary*offlineAndLive.Seconds())
	add("live", ordinary*offlineAndLive.Seconds())
	return out, nil
}

func windowSeeds(rates ratesFile) (seeds, error) {
	sent, err := headsSent(rates)
	if err != nil {
		return seeds{}, err
	}
	var out seeds
	for _, p := range rates.Phases {
		for _, c := range p.Classes {
			if c.Event != "check_run" {
				continue
			}
			bodies, err := readClass(c)
			if err != nil {
				return seeds{}, err
			}
			for _, d := range bodies {
				if len(c.Weights) > 0 && c.Weights[d.Action] == 0 {
					continue
				}
				var body struct {
					Repository struct {
						FullName string `json:"full_name"`
					} `json:"repository"`
					CheckRun struct {
						Name string `json:"name"`
					} `json:"check_run"`
				}
				if err := json.Unmarshal(d.Body, &body); err != nil {
					return seeds{}, fmt.Errorf("class %s: %w", c.Name, err)
				}
				if body.CheckRun.Name != "" {
					out.checks = append(out.checks, body.CheckRun.Name)
					out.repositories = append(out.repositories, strings.ToLower(body.Repository.FullName))
				}
			}
		}
	}
	for _, names := range []*[]string{&out.repositories, &out.checks} {
		slices.Sort(*names)
		*names = slices.Compact(*names)
	}
	last := sent[len(sent)-1]
	for _, repo := range out.repositories {
		for head := range last.first + last.heads + 1 {
			out.pulls = append(out.pulls, fmt.Sprintf("%s\t%d\t%s", repo, head+1, headSHA(head)))
		}
	}
	for _, s := range sent {
		out.heads = append(out.heads, fmt.Sprintf("%s\t%d\t%d\t%d", s.phase, s.first, s.heads, s.heads*int64(len(out.repositories))))
	}
	if len(out.checks) == 0 {
		return seeds{}, errors.New("the rates file sends no check run")
	}
	return out, nil
}
