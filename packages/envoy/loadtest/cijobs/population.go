package cijobs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type PausedError struct {
	NextAt time.Time
	Reason string
}

func (p *PausedError) Error() string {
	return "GitHub reads paused until " + p.NextAt.Format(time.RFC3339) + ": " + p.Reason
}

// A complete-list line is one atomic answer. Legacy rate lines retain provisional names
// but cannot establish a pass boundary, even when several lines agree.
func PopulationFromLogs(raw []byte, app string) (Population, error) {
	p := Population{AppID: app, Proof: ProvisionalProof, Source: "legacy github_rate_reading evidence"}
	var lines []json.RawMessage
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		if err := json.Unmarshal(raw, &lines); err != nil {
			return p, err
		}
	} else {
		scan := bufio.NewScanner(bytes.NewReader(raw))
		scan.Buffer(make([]byte, 4096), 4<<20)
		for scan.Scan() {
			line := bytes.TrimSpace(scan.Bytes())
			if json.Valid(line) {
				lines = append(lines, bytes.Clone(line))
			}
		}
		if err := scan.Err(); err != nil {
			return p, err
		}
	}
	scalar := func(b json.RawMessage) string {
		var text string
		if json.Unmarshal(b, &text) == nil {
			return text
		}
		return string(b)
	}
	var newest, refusedAt time.Time
	var selected []Installation
	snapshotSeen, snapshotValid := false, false
	for _, original := range lines {
		var wrapper map[string]json.RawMessage
		if err := json.Unmarshal(original, &wrapper); err != nil {
			return p, err
		}
		line := original
		source := "daemon JSON line"
		if payload, ok := wrapper["jsonPayload"]; ok {
			line = payload
			source = "Cloud Logging jsonPayload"
		}
		var m struct {
			Message string          `json:"msg"`
			App     json.RawMessage `json:"app_id"`
			ID      json.RawMessage `json:"installation_id"`
			Owner   string          `json:"owner"`
			Error   string          `json:"error"`
			Time    time.Time       `json:"time"`
			Count   *int            `json:"installations"`
			List    json.RawMessage `json:"installation_list"`
		}
		if err := json.Unmarshal(line, &m); err != nil {
			return p, err
		}
		if scalar(m.App) != app || m.Message != "github_installation_list" && m.Message != "github_rate_reading" {
			continue
		}
		p.Evidence = append(p.Evidence, bytes.Clone(original))
		if m.Time.IsZero() {
			_ = json.Unmarshal(wrapper["timestamp"], &m.Time)
		}
		if m.Message == "github_rate_reading" {
			if strings.HasPrefix(m.Error, "list the ") {
				if m.Time.After(refusedAt) {
					refusedAt = m.Time
				}
				continue
			}
			id := scalar(m.ID)
			if installationID.MatchString(id) && m.Owner != "" {
				if _, err := findInstallation(&p, id); err != nil {
					p.Installations = append(p.Installations, Installation{ID: id, Owner: m.Owner, Page: 1})
				}
			}
			continue
		}
		if snapshotSeen && m.Time.Before(newest) {
			continue
		}
		snapshotSeen = true
		newest = m.Time
		p.SnapshotAt = m.Time
		p.Snapshot = bytes.Clone(original)
		p.Source = source
		var rows []struct {
			ID    json.RawMessage `json:"id"`
			Owner string          `json:"owner"`
		}
		valid := len(m.List) > 0 && string(m.List) != "null" && json.Unmarshal(m.List, &rows) == nil && m.Count != nil && *m.Count == len(rows) && !m.Time.IsZero() && m.Error == ""
		selected = nil
		seen := map[string]bool{}
		for _, row := range rows {
			id := scalar(row.ID)
			if !installationID.MatchString(id) || row.Owner == "" || seen[id] {
				valid = false
			}
			seen[id] = true
			selected = append(selected, Installation{ID: id, Owner: row.Owner, Page: 1})
		}
		snapshotValid = valid
	}
	if snapshotSeen {
		p.Installations = selected
		p.Complete = snapshotValid && !refusedAt.After(newest)
		if p.Complete {
			p.Proof = "complete github_installation_list answer; deployed producer proof is required separately"
		} else {
			p.Proof = "incomplete: newest installation-list evidence is malformed, partial, or followed by a refused list"
		}
	}
	return p, nil
}
func ReadPopulationLogs(ctx context.Context, project string, run CommandRunner) ([]byte, error) {
	if run == nil {
		run = runCommand
	}
	o := run(ctx, Command{Binary: "kubectl", Args: []string{"-n", "legion", "logs", "-l", "app=legion-infra-daemon", "-c", "legion", "--tail=-1"}, Env: os.Environ()})
	legacy := o.Stdout
	if o.Err == nil && o.ExitCode == 0 {
		p, err := PopulationFromLogs(o.Stdout, "5341240")
		if err == nil && p.Complete {
			return o.Stdout, nil
		}
	}
	if project == "" {
		return nil, errors.New("set -project for the Cloud Logging fallback")
	}
	o = run(ctx, Command{Binary: "gcloud", Args: []string{"logging", "read", `(jsonPayload.msg="github_installation_list" OR jsonPayload.msg="github_rate_reading") AND jsonPayload.app_id="5341240" AND labels."k8s-pod/app"="legion-infra-daemon"`, "--project", project, "--freshness=30m", "--format", "json"}, Env: os.Environ()})
	if o.Err != nil || o.ExitCode != 0 {
		if p, err := PopulationFromLogs(legacy, "5341240"); err == nil && len(p.Installations) > 0 {
			return legacy, nil
		}
		return nil, fmt.Errorf("read daemon installation evidence: %s", strings.TrimSpace(string(o.Stderr)))
	}
	return o.Stdout, nil
}
func (e *Engine) Population(ctx context.Context, dir, id string, logs []byte, app string, excluded []string) (Population, error) {
	p, err := PopulationFromLogs(logs, app)
	if err != nil {
		return p, err
	}
	if dir == "" || !installationID.MatchString(id) {
		return p, errors.New("set -dir and a numeric -installation")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return p, err
	}
	old, oldErr := readPopulation(dir)
	if oldErr == nil {
		for i := range p.Installations {
			if prior, e1 := findInstallation(&old, p.Installations[i].ID); e1 == nil && prior.Owner == p.Installations[i].Owner {
				p.Installations[i] = *prior
			}
		}
		// Legacy evidence has no boundary, so a later partial read cannot erase prior evidence.
		for _, prior := range old.Installations {
			if _, e1 := findInstallation(&p, prior.ID); e1 != nil && !p.Complete {
				p.Installations = append(p.Installations, prior)
			}
		}
		p.Evidence = append(old.Evidence, p.Evidence...)
	} else if !errors.Is(oldErr, os.ErrNotExist) {
		return p, oldErr
	}
	if err = os.WriteFile(filepath.Join(dir, "population-source.json"), logs, 0600); err != nil {
		return p, err
	}
	path := filepath.Join(dir, "population.json")
	save := func() error { return atomicJSON(path, &p) }
	if err = save(); err != nil {
		return p, err
	}
	installation, err := findInstallation(&p, id)
	if err != nil {
		return p, err
	}
	if installation.Listed {
		return p, nil
	}
	meter, err := e.charges(dir, id, installation.Pace, installation.Seq, "", false, false)
	if err != nil {
		return p, err
	}
	pacer := NewPacer(e.clock, meter.Pace)
	pacer.BeginBatch()
	for {
		d := pacer.beforeRead(ctx, false, DefaultBatchSeconds)
		if d.Action == Backoff {
			if err = e.sleep(ctx, d.Delay); err != nil {
				if ctx.Err() != nil {
					continue
				}
				return p, err
			}
			continue
		}
		if d.Action != Continue {
			installation.Pace = pacer.State
			err = save()
			if err != nil {
				return p, err
			}
			if err = e.cleanCharges(dir, id, &meter, pacer); err != nil {
				return p, err
			}
			return p, &PausedError{NextAt: d.NextAt, Reason: d.Reason}
		}
		page := max(installation.Page, 1)
		call := "installation/repositories?per_page=100&page=" + strconv.Itoa(page)
		if e.Transport == nil {
			return p, errors.New("set a GitHub transport")
		}
		if err = e.admit(dir, id, &meter, pacer); err != nil {
			return p, err
		}
		a, readErr := e.Transport.Get(ctx, call)
		meter.Seq++
		a.Seq = meter.Seq
		installation.Seq = a.Seq
		a.Installation = id
		a.Call = call
		a.Purpose = "installation-repositories"
		a.Page = page
		if a.At.IsZero() {
			a.At = e.clock()
		}
		d = pacer.Observe(a, readErr)
		installation.Pace = pacer.State
		if err = e.accounted(dir, id, &meter, pacer); err != nil {
			return p, err
		}
		b, e1 := compressedAnswer(a)
		if e1 != nil {
			return p, e1
		}
		b = append(b, partEnd...)
		if int64(len(b)) > MaxPartBytes {
			return p, errors.New("population answer exceeds 25 MiB")
		}
		name := fmt.Sprintf("ci-population-%s-%05d.tar.gz", id, len(installation.Parts)+1)
		if err = os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			return p, err
		}
		size, hash, e1 := partDigest(filepath.Join(dir, name))
		if e1 != nil {
			return p, e1
		}
		installation.Parts = append(installation.Parts, Part{Name: name, Size: size, SHA256: hash, First: a.Seq, Last: a.Seq})
		if readErr == nil && a.Status >= 200 && a.Status < 300 {
			var body struct {
				Total *int `json:"total_count"`
				Repos []struct {
					Name string `json:"full_name"`
				} `json:"repositories"`
			}
			if err = json.Unmarshal(a.Body, &body); err != nil {
				return p, err
			}
			for _, repo := range body.Repos {
				found := slices.ContainsFunc(installation.Repositories, func(r Repository) bool { return r.Name == repo.Name })
				if found {
					continue
				}
				entry := Repository{Name: repo.Name}
				if slices.Contains(excluded, repo.Name) {
					entry.Excluded = "excluded by operator under the repository access policy"
				}
				installation.Repositories = append(installation.Repositories, entry)
			}
			installation.Page = page + 1
			if !more(a, len(body.Repos)) {
				if body.Total != nil && len(installation.Repositories) != *body.Total {
					return p, fmt.Errorf("installation repository rows %d differ from total_count %d", len(installation.Repositories), *body.Total)
				}
				installation.Listed = true
			}
		}
		if err = save(); err != nil {
			return p, err
		}
		if installation.Listed {
			return p, e.cleanCharges(dir, id, &meter, pacer)
		}
		if d.Action == EndBatch {
			if err = e.cleanCharges(dir, id, &meter, pacer); err != nil {
				return p, err
			}
			return p, &PausedError{NextAt: d.NextAt, Reason: d.Reason}
		}
		if d.Action == Unreadable || d.Action == Stop {
			return p, fmt.Errorf("installation repositories unread: status %d, answer %d", a.Status, a.Seq)
		}
	}
}
