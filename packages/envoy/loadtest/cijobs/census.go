package cijobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type censusProgress struct {
	End     time.Time `json:"window_end"`
	Repo    int       `json:"repo"`
	Pending []Request `json:"pending"`
	Result  Census    `json:"result"`
	Pace    PaceState `json:"pace"`
	Seq     uint64    `json:"seq"`
	Parts   []Part    `json:"parts"`
	Probed  bool      `json:"probed"`
	Done    bool      `json:"done"`
}

func (e *Engine) Census(ctx context.Context, dir, id string, end time.Time) (Census, error) {
	start, discovery, err := window(end)
	if err != nil {
		return Census{}, err
	}
	if !installationID.MatchString(id) {
		return Census{}, errors.New("set a numeric -installation")
	}
	p, err := readPopulation(dir)
	if err != nil {
		return Census{}, err
	}
	installation, err := findInstallation(&p, id)
	if err != nil {
		return Census{}, err
	}
	if !installation.Listed {
		return Census{}, errors.New("list this installation's repositories first")
	}
	path := filepath.Join(dir, "ci-census-"+id+".json")
	c := censusProgress{End: end, Pace: installation.Pace, Result: Census{Installation: id, Calls: map[string]int{}, Assumptions: []string{
		"Repositories with runs means a nonzero discovery-range probe; window runs counts creation in the seven-day window.",
		"Run pages use measured daily totals and a short final page, with 72/7 times the window's pages estimated for discovery; a zero discovery probe needs one collection page.",
		"Job pages start at one per window run; older qualifying re-runs and multi-page job responses can raise this lower bound.",
		"Attempt jobs and earlier-attempt records extrapolate each daily probe's returned run_attempt.",
		"Environments, commits, pulls and branches start at one page per non-excluded repository.",
		"Deployments and approvals assume one reviewer environment and deployment per active repository and one status page each.",
		"Distinct heads use the window run count plus one non-Actions head per repository, capped at 200 sampled heads.",
		"Histories and suite enumeration start at one page per root/head and one suite per head; observed collection pages update these estimates.",
		"Hours exclude allowance/secondary pauses and an unknown number of calls lost with local accounting; observed replay requests are counted.",
		"These are planning estimates, not observed job counts or a completeness proof.",
	}}}
	raw, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(raw, &c); err != nil {
			return c.Result, err
		}
		if !c.End.Equal(end) {
			return c.Result, errors.New("census window differs from saved window")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return c.Result, err
	}
	if c.Result.MeasuredCalls == nil {
		c.Result.MeasuredCalls = map[string]int{}
	}
	if err = refreshCensus(dir, id, &c.Result); err != nil {
		return c.Result, err
	}
	if c.Done {
		return c.Result, atomicJSON(path, &c)
	}
	for _, name := range []string{"run-pages", "jobs-pages", "attempt-jobs", "earlier-attempt-records", "environments", "deployments", "deployment-statuses", "approvals", "commits", "pulls", "branches", "history-pages", "suite-check-runs", "check-suite-pages"} {
		if _, ok := c.Result.Calls[name]; !ok {
			c.Result.Calls[name] = 0
		}
	}
	c.Result.Calls["history-pages"] = max(c.Result.Calls["history-pages"], c.Result.Repositories)
	meter, err := e.charges(dir, id, c.Pace, c.Seq, "", false, false)
	if err != nil {
		return c.Result, err
	}
	pacer := NewPacer(e.clock, meter.Pace)
	pacer.BeginBatch()
	save := func() error {
		c.Pace = pacer.State
		installation.Pace = pacer.State
		if err := atomicJSON(filepath.Join(dir, "population.json"), &p); err != nil {
			return err
		}
		return atomicJSON(path, &c)
	}
	for !c.Done {
		if c.Repo >= len(installation.Repositories) {
			c.Done = true
			break
		}
		repo := installation.Repositories[c.Repo]
		if repo.Excluded != "" {
			c.Repo++
			continue
		}
		if !c.Probed && len(c.Pending) == 0 {
			c.Pending = []Request{{Purpose: "census-probe", From: discovery, To: end.Add(-time.Second), Page: 1}}
		}
		if len(c.Pending) == 0 {
			c.Repo++
			c.Probed = false
			continue
		}
		d := pacer.beforeRead(ctx, false, DefaultBatchSeconds)
		if d.Action == Backoff {
			if err = e.sleep(ctx, d.Delay); err != nil {
				if ctx.Err() != nil {
					continue
				}
				return c.Result, err
			}
			continue
		}
		if d.Action != Continue {
			if err = save(); err != nil {
				return c.Result, err
			}
			if err = e.cleanCharges(dir, id, &meter, pacer); err != nil {
				return c.Result, err
			}
			return c.Result, &PausedError{NextAt: d.NextAt, Reason: d.Reason}
		}
		q := c.Pending[0]
		request := q
		request.Purpose = "runs"
		call := strings.Replace(requestCall(repo.Name, request, start, end), "per_page=100", "per_page=1", 1)
		if e.Transport == nil {
			return c.Result, errors.New("set a GitHub transport")
		}
		if err = e.admit(dir, id, &meter, pacer); err != nil {
			return c.Result, err
		}
		a, readErr := e.Transport.Get(ctx, call)
		meter.Seq++
		c.Seq = meter.Seq
		a.Seq = c.Seq
		a.Installation = id
		a.Call = call
		a.Purpose = q.Purpose
		a.Repo = repo.Name
		a.RangeFrom = q.From
		a.RangeTo = q.To
		a.Page = 1
		if a.At.IsZero() {
			a.At = e.clock()
		}
		d = pacer.Observe(a, readErr)
		c.Result.MeasuredCalls[q.Purpose]++
		if err = e.accounted(dir, id, &meter, pacer); err != nil {
			return c.Result, err
		}
		b, e1 := compressedAnswer(a)
		if e1 != nil {
			return c.Result, e1
		}
		b = append(b, partEnd...)
		if int64(len(b)) > MaxPartBytes {
			return c.Result, errors.New("census answer exceeds 25 MiB")
		}
		name := fmt.Sprintf("ci-census-%s-%05d.tar.gz", id, len(c.Parts)+1)
		if err = os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			return c.Result, err
		}
		size, hash, e1 := partDigest(filepath.Join(dir, name))
		if e1 != nil {
			return c.Result, e1
		}
		c.Parts = append(c.Parts, Part{Name: name, Size: size, SHA256: hash, First: c.Seq, Last: c.Seq})
		if readErr == nil && a.Status >= 200 && a.Status < 300 {
			var body struct {
				Total *int `json:"total_count"`
				Runs  []struct {
					Attempt int `json:"run_attempt"`
				} `json:"workflow_runs"`
			}
			if err = json.Unmarshal(a.Body, &body); err != nil {
				return c.Result, err
			}
			if body.Total == nil {
				return c.Result, errors.New("census answer lacks total_count")
			}
			c.Pending = c.Pending[1:]
			if q.Purpose == "census-probe" {
				c.Probed = true
				c.Result.Repositories++
				for _, kind := range []string{"environments", "commits", "pulls", "branches"} {
					c.Result.Calls[kind]++
				}
				if *body.Total > 0 {
					c.Result.WithRuns++
					for day := range 7 {
						from := start.AddDate(0, 0, day)
						c.Pending = append(c.Pending, Request{Purpose: "census-day", Page: 1, From: from, To: from.AddDate(0, 0, 1).Add(-time.Second)})
					}
				}
			} else if *body.Total > 1000 {
				if !q.From.Before(q.To) {
					return c.Result, fmt.Errorf("census one-second range holds %d runs", *body.Total)
				}
				mid := q.From.Add(time.Duration(int64(q.To.Sub(q.From)/time.Second)/2) * time.Second)
				c.Pending = append([]Request{{Purpose: "census-day", Page: 1, From: q.From, To: mid}, {Purpose: "census-day", Page: 1, From: mid.Add(time.Second), To: q.To}}, c.Pending...)
			} else {
				n := *body.Total
				c.Result.Runs += n
				c.Result.Calls["run-pages"] += n/100 + 1
				c.Result.Calls["jobs-pages"] += n
				c.Result.Calls["approvals"] += n
				attempt := 1
				if len(body.Runs) > 0 {
					attempt = max(body.Runs[0].Attempt, 1)
				}
				c.Result.Calls["earlier-attempt-records"] += n * (attempt - 1)
				c.Result.Calls["attempt-jobs"] += n * (attempt - 1)
			}
		}
		if err = save(); err != nil {
			return c.Result, err
		}
		if d.Action == EndBatch {
			if err = e.cleanCharges(dir, id, &meter, pacer); err != nil {
				return c.Result, err
			}
			return c.Result, &PausedError{NextAt: d.NextAt, Reason: d.Reason}
		}
		if d.Action == Unreadable || d.Action == Stop {
			return c.Result, fmt.Errorf("census source unread: %s status %d answer %d", repo.Name, a.Status, a.Seq)
		}
	}
	c.Result.Calls["run-pages"] = int(math.Ceil(float64(c.Result.Calls["run-pages"])*72/7)) + c.Result.Repositories - c.Result.WithRuns
	c.Result.Calls["deployments"] = c.Result.WithRuns
	c.Result.Calls["deployment-statuses"] = c.Result.WithRuns
	heads := min(c.Result.Runs+c.Result.Repositories, c.Result.Repositories*200)
	c.Result.Calls["suite-check-runs"] = heads
	c.Result.Calls["check-suite-pages"] = heads
	if err = refreshCensus(dir, id, &c.Result); err != nil {
		return c.Result, err
	}
	total := 0
	for _, n := range c.Result.Calls {
		total += n
	}
	if pacer.State.Limit > 0 {
		c.Result.Hours = float64(total) / float64(max(pacer.State.Limit/5, 1))
	}
	if err = save(); err != nil {
		return c.Result, err
	}
	return c.Result, e.cleanCharges(dir, id, &meter, pacer)
}

func refreshCensus(dir, id string, c *Census) error {
	state, err := LoadState(filepath.Join(dir, StateName(id)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if c.MeasuredCalls == nil {
		c.MeasuredCalls = map[string]int{}
	}
	kinds := map[string]string{"runs": "run-pages", "jobs": "jobs-pages", "attempt-jobs": "attempt-jobs", "run-attempt": "earlier-attempt-records", "environments": "environments", "deployments": "deployments", "deployment-statuses": "deployment-statuses", "approvals": "approvals", "commits": "commits", "pulls": "pulls", "branches": "branches", "history": "history-pages", "check-suites": "check-suite-pages", "suite-check-runs": "suite-check-runs"}
	for purpose, kind := range kinds {
		count := state.RequestCounts[purpose]
		c.MeasuredCalls["collection:"+purpose] = count
		if state.Done {
			c.Calls[kind] = count
		} else {
			c.Calls[kind] = max(c.Calls[kind], count)
		}
	}
	if state.Pace.Limit > 0 {
		total := 0
		for _, count := range c.Calls {
			total += count
		}
		c.Hours = float64(total) / float64(max(state.Pace.Limit/5, 1))
	}
	return nil
}
