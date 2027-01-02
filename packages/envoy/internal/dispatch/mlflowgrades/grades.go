// Package mlflowgrades reads an experiment's own record from an MLflow tracking server: the one run
// of the grade experiment whose tag experiment.id names the experiment, its tags
// ci.not_graded.<step>, and the history of its metrics checked.score, checked.points, total.points,
// ci.not_graded, functions.judged, functions.proved, functions.linked, functions.unmeasured and
// total.functions. It can send two requests and no other: runs/search for that one tag in the grade
// experiment, and metrics/get-history for one of those metric keys of the run it found. Each request
// carries a Google ID token of the account that the server's Identity-Aware Proxy admits, so the
// server must be https, or http on this machine. It writes nothing, and keeps each experiment's
// record for a few minutes, with the time it read it.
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

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	keyScore          = "checked.score"
	keyPoints         = "checked.points"
	keyPointsTotal    = "total.points"
	keyNotGraded      = "ci.not_graded"
	keyJudged         = "functions.judged"
	keyProved         = "functions.proved"
	keyLinked         = "functions.linked"
	keyUnmeasured     = "functions.unmeasured"
	keyFunctionsTotal = "total.functions"
	notGradedTag      = "ci.not_graded."
)

var metricKeys = []string{keyScore, keyPoints, keyPointsTotal, keyNotGraded, keyJudged, keyProved, keyLinked, keyUnmeasured,
	keyFunctionsTotal}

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

// IDTokens gives the ID token that each request carries, as cipherclient.AccountIDTokens does.
type IDTokens interface {
	Token(ctx context.Context) (string, error)
}

// Client is a reader of one MLflow server's grade experiment. Build it with New.
type Client struct {
	base       *url.URL
	experiment string
	tokens     IDTokens
	http       *http.Client
	timeout    time.Duration
	keep       time.Duration
	now        func() time.Time

	mu    sync.Mutex
	cache map[string]kept
}

type kept struct {
	at     time.Time
	record activity.ExperimentRecord
}

// New is the client of the MLflow server at base, an https URL, or http on this machine, with no
// path, query or fragment, whose grade experiment is the MLflow experiment ID experiment, and whose
// requests carry the ID tokens of tokens. It refuses any other base or experiment, and no tokens.
func New(base, experiment string, tokens IDTokens) (*Client, error) {
	parsed, err := serverURL(base)
	if err != nil {
		return nil, err
	}
	if err := CheckExperiment(experiment); err != nil {
		return nil, err
	}
	if tokens == nil {
		return nil, errors.New("the MLflow client has no identity token source")
	}
	parsed.Path = ""
	return &Client{base: parsed, experiment: experiment, tokens: tokens, http: redirects.Refused(&http.Client{}), timeout: 4 * time.Second,
		keep: 5 * time.Minute, now: time.Now, cache: map[string]kept{}}, nil
}

// CheckURL refuses a base that New refuses: anything but an https URL, or http on this machine, with
// a host and no path, query, fragment or user.
func CheckURL(base string) error {
	_, err := serverURL(base)
	return err
}

// CheckExperiment refuses an experiment that New refuses: anything but an MLflow experiment ID.
func CheckExperiment(experiment string) error {
	if !gradeExperiment.MatchString(experiment) {
		return fmt.Errorf("the MLflow grade experiment %q is not an MLflow experiment ID", experiment)
	}
	return nil
}

func serverURL(base string) (*url.URL, error) {
	parsed, err := url.Parse(base)
	if err != nil || !cipherclient.TrustedBrokerURL(base) || strings.Trim(parsed.Path, "/") != "" || parsed.RawQuery != "" ||
		parsed.Fragment != "" || parsed.User != nil {
		return nil, fmt.Errorf("the MLflow URL %q is not an https URL, or http on this machine, with a host alone", base)
	}
	return parsed, nil
}

// RunMissing is the error of an experiment that has no run in the grade experiment.
var RunMissing = errors.New("the grade experiment holds no run of the experiment")

// RunAmbiguous is the error of an experiment that has more than one run in the grade experiment.
var RunAmbiguous = errors.New("the grade experiment holds more than one run of the experiment")

// NoToken marks a read that got no ID token of the account to send MLflow.
var NoToken = errors.New("no identity token for MLflow")

// Status is the error of an MLflow answer whose HTTP status is not 200.
type Status struct{ Code int }

func (s *Status) Error() string { return fmt.Sprintf("answered %d", s.Code) }

// ExperimentGrades gives the record of experiment: one reading for each step of the run's metrics,
// oldest first, at the step's time, with the time the client read it. It reads at most a few
// seconds, and answers from its copy of the last few minutes when it has one.
func (c *Client) ExperimentGrades(ctx context.Context, experiment string) (activity.ExperimentRecord, error) {
	if !experimentID.MatchString(experiment) {
		return activity.ExperimentRecord{}, fmt.Errorf("read the grades: %q %w", experiment, errNotExperiment)
	}
	c.mu.Lock()
	if entry, ok := c.cache[experiment]; ok && c.now().Sub(entry.at) < c.keep {
		c.mu.Unlock()
		return entry.record, nil
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	run, why, err := c.run(ctx, experiment)
	if err != nil {
		return activity.ExperimentRecord{}, err
	}
	histories := map[string]map[int64]float64{}
	for _, key := range metricKeys {
		if histories[key], err = c.history(ctx, run, key); err != nil {
			return activity.ExperimentRecord{}, err
		}
	}
	readings, err := readingsOf(histories, why)
	if err != nil {
		return activity.ExperimentRecord{}, fmt.Errorf("read the grades of experiment %s: %w", experiment, err)
	}
	record := activity.ExperimentRecord{ReadAt: c.now().UTC(), Readings: readings}
	c.mu.Lock()
	c.cache[experiment] = kept{at: record.ReadAt, record: record}
	c.mu.Unlock()
	return record, nil
}

func (c *Client) run(ctx context.Context, experiment string) (string, map[int64]string, error) {
	body, err := json.Marshal(map[string]any{
		"experiment_ids": []string{c.experiment},
		"filter":         "tags.`experiment.id` = '" + experiment + "'",
		"max_results":    2,
	})
	var answer struct {
		Runs []struct {
			Info struct {
				RunID string `json:"run_id"`
			} `json:"info"`
			Data struct {
				Tags []struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				} `json:"tags"`
			} `json:"data"`
		} `json:"runs"`
	}
	if err != nil {
		return "", nil, err
	}
	if err := c.send(ctx, http.MethodPost, "/api/2.0/mlflow/runs/search", nil, body, &answer); err != nil {
		return "", nil, err
	}
	switch {
	case len(answer.Runs) == 0:
		return "", nil, RunMissing
	case len(answer.Runs) > 1:
		return "", nil, RunAmbiguous
	case !runID.MatchString(answer.Runs[0].Info.RunID):
		return "", nil, fmt.Errorf("read the grades: MLflow names the run %q, which is no run ID", answer.Runs[0].Info.RunID)
	}
	why := map[int64]string{}
	for _, tag := range answer.Runs[0].Data.Tags {
		if step, ok := strings.CutPrefix(tag.Key, notGradedTag); ok {
			if n, err := strconv.ParseInt(step, 10, 64); err == nil {
				why[n] = tag.Value
			}
		}
	}
	return answer.Runs[0].Info.RunID, why, nil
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
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("read the grades: mint the identity token of %s %s: %w: %w", method, path, NoToken, err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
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
		return fmt.Errorf("read the grades: %s %s %w", method, path, &Status{Code: response.StatusCode})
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

func flag(history map[int64]float64, step int64) (bool, error) {
	value, ok := history[step]
	switch {
	case !ok || value == 0:
		return false, nil
	case value == 1:
		return true, nil
	}
	return false, fmt.Errorf("the value %v at step %d is neither 0 nor 1", value, step)
}

func readingsOf(histories map[string]map[int64]float64, why map[int64]string) ([]activity.ExperimentGrade, error) {
	seen := map[int64]bool{}
	for _, history := range histories {
		for step := range history {
			seen[step] = true
		}
	}
	steps := make([]int64, 0, len(seen))
	for step := range seen {
		steps = append(steps, step)
	}
	sort.Slice(steps, func(i, j int) bool { return steps[i] < steps[j] })
	readings := make([]activity.ExperimentGrade, 0, len(steps))
	for _, step := range steps {
		r := activity.ExperimentGrade{At: time.UnixMilli(step).UTC(), NotGradedWhy: why[step]}
		score, scored := histories[keyScore][step]
		if scored && (math.IsNaN(score) || math.IsInf(score, 0)) {
			return nil, fmt.Errorf("%s: the value %v at step %d is not a number", keyScore, score, step)
		}
		r.Scored, r.Score = scored, score
		var err error
		if r.NotGraded, err = flag(histories[keyNotGraded], step); err != nil {
			return nil, fmt.Errorf("%s: %w", keyNotGraded, err)
		}
		if r.Judged, err = flag(histories[keyJudged], step); err != nil {
			return nil, fmt.Errorf("%s: %w", keyJudged, err)
		}
		for key, into := range map[string]**int{keyPoints: &r.Points, keyPointsTotal: &r.PointsTotal, keyProved: &r.Proved,
			keyLinked: &r.Linked, keyUnmeasured: &r.Unmeasured, keyFunctionsTotal: &r.FunctionsTotal} {
			if *into, err = count(histories[key], step); err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
		}
		readings = append(readings, r)
	}
	return readings, nil
}
