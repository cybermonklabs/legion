// Package mlflowgrades reads the grader's counts of one experiment from an MLflow tracking server:
// the one run of the grade experiment whose tag experiment.id names the experiment, and the history
// of its metrics checked.score, checked.points, total.points, checked.functions and
// total.functions. It can send two requests and no other: runs/search for that one tag in the
// grade experiment, and metrics/get-history for one of those metric keys of the run it found. It
// writes nothing, and keeps each experiment's answer for a few minutes.
package mlflowgrades

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const (
	keyScore          = "checked.score"
	keyPoints         = "checked.points"
	keyPointsTotal    = "total.points"
	keyFunctions      = "checked.functions"
	keyFunctionsTotal = "total.functions"
)

var metricKeys = []string{keyScore, keyPoints, keyPointsTotal, keyFunctions, keyFunctionsTotal}

var (
	experimentID     = regexp.MustCompile(`^[a-z][a-z0-9-]{1,29}$`)
	gradeExperiment  = regexp.MustCompile(`^[0-9]{1,19}$`)
	runID            = regexp.MustCompile(`^[0-9a-f]{32}$`)
	errNotExperiment = errors.New("is not an experiment ID")
)

const (
	answerLimit = 4 << 20
	pageLimit   = 20
	historySize = 1000
)

// Client is a reader of one MLflow server's grade experiment. Build it with New.
type Client struct {
	base       *url.URL
	experiment string
	http       *http.Client
	timeout    time.Duration
	keep       time.Duration
	now        func() time.Time

	mu    sync.Mutex
	cache map[string]kept
}

type kept struct {
	at     time.Time
	grades []activity.ExperimentGrade
}

// New is the client of the MLflow server at base, an http or https URL with no path, query or
// fragment, whose grade experiment is the MLflow experiment ID experiment. It refuses any other
// base or experiment.
func New(base, experiment string) (*Client, error) {
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		strings.Trim(parsed.Path, "/") != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return nil, fmt.Errorf("the MLflow URL %q is not an http or https URL with a host alone", base)
	}
	if !gradeExperiment.MatchString(experiment) {
		return nil, fmt.Errorf("the MLflow grade experiment %q is not an MLflow experiment ID", experiment)
	}
	parsed.Path = ""
	return &Client{base: parsed, experiment: experiment, http: &http.Client{}, timeout: 4 * time.Second,
		keep: 5 * time.Minute, now: time.Now, cache: map[string]kept{}}, nil
}

// RunMissing is the error of an experiment that has no run in the grade experiment.
var RunMissing = errors.New("the grade experiment holds no run of the experiment")

// RunAmbiguous is the error of an experiment that has more than one run in the grade experiment.
var RunAmbiguous = errors.New("the grade experiment holds more than one run of the experiment")

// ExperimentGrades gives each push of experiment that the grader scored, oldest first: the push's
// time (its step), and at that step the accepted point theorems, how many exist, the functions the
// grader checked and how many exist, each nil when the run logs none at that step. It reads at most
// a few seconds, and answers from its copy of the last few minutes when it has one.
func (c *Client) ExperimentGrades(ctx context.Context, experiment string) ([]activity.ExperimentGrade, error) {
	if !experimentID.MatchString(experiment) {
		return nil, fmt.Errorf("read the grades: %q %w", experiment, errNotExperiment)
	}
	c.mu.Lock()
	if entry, ok := c.cache[experiment]; ok && c.now().Sub(entry.at) < c.keep {
		c.mu.Unlock()
		return entry.grades, nil
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	run, err := c.run(ctx, experiment)
	if err != nil {
		return nil, err
	}
	histories := map[string]map[int64]float64{}
	for _, key := range metricKeys {
		if histories[key], err = c.history(ctx, run, key); err != nil {
			return nil, err
		}
	}
	grades, err := gradesOf(histories)
	if err != nil {
		return nil, fmt.Errorf("read the grades of experiment %s: %w", experiment, err)
	}
	c.mu.Lock()
	c.cache[experiment] = kept{at: c.now(), grades: grades}
	c.mu.Unlock()
	return grades, nil
}

func (c *Client) run(ctx context.Context, experiment string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"experiment_ids": []string{c.experiment},
		"filter":         "tags.`experiment.id` = '" + experiment + "'",
		"max_results":    2,
	})
	if err != nil {
		return "", err
	}
	var answer struct {
		Runs []struct {
			Info struct {
				RunID string `json:"run_id"`
			} `json:"info"`
		} `json:"runs"`
	}
	if err := c.send(ctx, http.MethodPost, "/api/2.0/mlflow/runs/search", nil, body, &answer); err != nil {
		return "", err
	}
	switch {
	case len(answer.Runs) == 0:
		return "", RunMissing
	case len(answer.Runs) > 1:
		return "", RunAmbiguous
	case !runID.MatchString(answer.Runs[0].Info.RunID):
		return "", fmt.Errorf("read the grades: MLflow names the run %q, which is no run ID", answer.Runs[0].Info.RunID)
	}
	return answer.Runs[0].Info.RunID, nil
}

func (c *Client) history(ctx context.Context, run, key string) (map[int64]float64, error) {
	type point struct {
		value     float64
		timestamp int64
	}
	newest := map[int64]point{}
	token := ""
	for range pageLimit {
		query := url.Values{"run_id": {run}, "metric_key": {key}, "max_results": {strconv.Itoa(historySize)}}
		if token != "" {
			query.Set("page_token", token)
		}
		var answer struct {
			Metrics []struct {
				Key       string          `json:"key"`
				Value     json.RawMessage `json:"value"`
				Timestamp int64           `json:"timestamp"`
				Step      int64           `json:"step"`
			} `json:"metrics"`
			NextPageToken string `json:"next_page_token"`
		}
		if err := c.send(ctx, http.MethodGet, "/api/2.0/mlflow/metrics/get-history", query, nil, &answer); err != nil {
			return nil, err
		}
		for _, m := range answer.Metrics {
			var value float64
			if m.Key != key || json.Unmarshal(m.Value, &value) != nil {
				return nil, fmt.Errorf("read the grades: MLflow answers a value of %q for the history of %s", m.Key, key)
			}
			if old, seen := newest[m.Step]; !seen || m.Timestamp >= old.timestamp {
				newest[m.Step] = point{value: value, timestamp: m.Timestamp}
			}
		}
		if token = answer.NextPageToken; token == "" {
			out := make(map[int64]float64, len(newest))
			for step, p := range newest {
				out[step] = p.value
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("read the grades: the history of %s runs past %d pages", key, pageLimit)
}

func (c *Client) send(ctx context.Context, method, path string, query url.Values, body []byte, into any) error {
	target := *c.base
	target.Path = path
	target.RawQuery = query.Encode()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("read the grades: %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, answerLimit+1))
	switch {
	case err != nil:
		return fmt.Errorf("read the grades: %s %s: %w", method, path, err)
	case response.StatusCode != http.StatusOK:
		return fmt.Errorf("read the grades: %s %s answered %d", method, path, response.StatusCode)
	case len(data) > answerLimit:
		return fmt.Errorf("read the grades: %s %s answered more than %d bytes", method, path, answerLimit)
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("read the grades: %s %s: %w", method, path, err)
	}
	return nil
}

func count(history map[int64]float64, step int64) (*int, error) {
	value, ok := history[step]
	if !ok {
		return nil, nil
	}
	if value < 0 || value != math.Trunc(value) || value > math.MaxInt32 {
		return nil, fmt.Errorf("the value %v at step %d is no count", value, step)
	}
	return new(int(value)), nil
}

func gradesOf(histories map[string]map[int64]float64) ([]activity.ExperimentGrade, error) {
	steps := make([]int64, 0, len(histories[keyScore]))
	for step := range histories[keyScore] {
		steps = append(steps, step)
	}
	sort.Slice(steps, func(i, j int) bool { return steps[i] < steps[j] })
	grades := make([]activity.ExperimentGrade, 0, len(steps))
	for _, step := range steps {
		grade := activity.ExperimentGrade{At: time.UnixMilli(step).UTC()}
		for key, into := range map[string]**int{keyPoints: &grade.Points, keyPointsTotal: &grade.PointsTotal,
			keyFunctions: &grade.Functions, keyFunctionsTotal: &grade.FunctionsTotal} {
			n, err := count(histories[key], step)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
			*into = n
		}
		grades = append(grades, grade)
	}
	return grades, nil
}
