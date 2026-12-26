//go:build natslive

package fanouttest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/fanout/turnon"
)

// PlantedListener is how a planted listener target of ScrapeTarget answers.
type PlantedListener int

const (
	// ListenerScraped is a real listener, its /metrics read over HTTP.
	ListenerScraped PlantedListener = iota
	// ListenerAtZero serves envoy_listener_mark_families_private at 0, as a listener whose
	// private view is not complete does.
	ListenerAtZero
	// ListenerWithoutSeries serves no envoy_listener_mark_families_private, as a listener of an
	// older release does.
	ListenerWithoutSeries
)

// ListenerTarget is one listener target of ScrapeTarget: a rig listener's /metrics URL, or, with no
// URL, a planted target answering as Planted says.
type ListenerTarget struct {
	URL     string
	Planted PlantedListener
}

// ScrapeTargetOptions are a ScrapeTarget's targets: the hub's release, which names their jobs as
// turnon derives them, each fan-out replica's /metrics handler, each role stand-in's (its
// registry's Handler) and each listener target.
type ScrapeTargetOptions struct {
	Release   string
	Stack     turnon.Stack
	Fanout    []http.Handler
	Roles     []http.Handler
	Listeners []ListenerTarget
}

// ScrapeTarget stands in for Managed Prometheus' query API over a rig's targets, implementing
// turnon.SeriesReader: each select scrapes every target of the job it names, or every target, and
// answers the samples whose name and labels match, each carrying its target's job and instance and
// the stack's project_id, cluster and namespace; up answers 1 for each target whose scrape answered
// and 0 for one whose did not. A query answers where it is one selector of label equalities.
type ScrapeTarget struct {
	stack   turnon.Stack
	targets []scrapeTarget
}

type scrapeTarget struct {
	job, instance string
	scrape        func(ctx context.Context) (string, error)
}

// NewScrapeTarget is the stand-in of options' targets.
func NewScrapeTarget(options ScrapeTargetOptions) *ScrapeTarget {
	s := &ScrapeTarget{stack: options.Stack}
	handlers := func(job string, port int, all []http.Handler) {
		for i, h := range all {
			s.targets = append(s.targets, scrapeTarget{job: job, instance: fmt.Sprintf("%s-%d:%d", job, i, port), scrape: handlerText(h)})
		}
	}
	handlers(turnon.FanoutJob(options.Release), 8090, options.Fanout)
	handlers(turnon.RolesJob(options.Release), 9090, options.Roles)
	job := turnon.ListenerJobs(options.Release)[0]
	for i, l := range options.Listeners {
		target := scrapeTarget{job: job, instance: fmt.Sprintf("%s-%d:9020", job, i)}
		switch l.Planted {
		case ListenerAtZero:
			target.scrape = constantText(turnon.ListenerPrivateSeries + " 0\n")
		case ListenerWithoutSeries:
			target.scrape = constantText("envoy_listener_up 1\n")
		default:
			target.scrape = urlText(l.URL)
		}
		s.targets = append(s.targets, target)
	}
	return s
}

func handlerText(h http.Handler) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		recorder := httptest.NewRecorder()
		h.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, "/metrics", nil))
		if recorder.Code != http.StatusOK {
			return "", fmt.Errorf("/metrics answered %d", recorder.Code)
		}
		return recorder.Body.String(), nil
	}
}

func urlText(url string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return "", err
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return "", err
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return "", err
		}
		if response.StatusCode != http.StatusOK {
			return "", fmt.Errorf("%s answered %d", url, response.StatusCode)
		}
		return string(body), nil
	}
}

func constantText(text string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return text, nil }
}

// Select answers sel from the targets.
func (s *ScrapeTarget) Select(ctx context.Context, sel turnon.Selector) ([]turnon.Sample, error) {
	var samples []turnon.Sample
	for _, t := range s.targets {
		if job, ok := sel.Labels["job"]; ok && job != t.job {
			continue
		}
		text, scrapeErr := t.scrape(ctx)
		if sel.Name == "up" {
			up := 1.0
			if scrapeErr != nil {
				up = 0
			}
			sample := turnon.Sample{Labels: s.labels(map[string]string{"__name__": "up", "job": t.job, "instance": t.instance}), Value: up}
			if matches(sample.Labels, sel.Labels) {
				samples = append(samples, sample)
			}
			continue
		}
		if scrapeErr != nil {
			continue
		}
		parsed, err := parseExposition(text)
		if err != nil {
			return nil, fmt.Errorf("the %s target %s: %w", t.job, t.instance, err)
		}
		for _, sample := range parsed {
			if sample.Labels["__name__"] != sel.Name {
				continue
			}
			sample.Labels["job"], sample.Labels["instance"] = t.job, t.instance
			s.labels(sample.Labels)
			if matches(sample.Labels, sel.Labels) {
				samples = append(samples, sample)
			}
		}
	}
	return samples, nil
}

// labels adds the stack's labels to labels and returns it.
func (s *ScrapeTarget) labels(labels map[string]string) map[string]string {
	labels["project_id"], labels["cluster"], labels["namespace"] = s.stack.ProjectID, s.stack.Cluster, s.stack.Namespace
	return labels
}

// selectorPattern is an instant vector selector of label equalities alone.
var selectorPattern = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*(\{[a-zA-Z_][a-zA-Z0-9_]*="(\\.|[^"\\])*"(,[a-zA-Z_][a-zA-Z0-9_]*="(\\.|[^"\\])*")*\})?$`)

// Query answers query as Select answers it where it is one selector of label equalities, and
// refuses any other query.
func (s *ScrapeTarget) Query(ctx context.Context, query string) ([]turnon.Sample, error) {
	if !selectorPattern.MatchString(query) {
		return nil, fmt.Errorf("the stand-in answers one selector of label equalities, not %q", query)
	}
	sel := turnon.Selector{Name: query, Labels: map[string]string{}}
	if i := strings.IndexByte(query, '{'); i >= 0 {
		sel.Name = query[:i]
		if _, err := parseLabels(query[i:], sel.Labels); err != nil {
			return nil, fmt.Errorf("the query %q: %w", query, err)
		}
	}
	return s.Select(ctx, sel)
}

func matches(labels, want map[string]string) bool {
	for name, value := range want {
		if labels[name] != value {
			return false
		}
	}
	return true
}

// parseExposition reads Prometheus' text exposition format, each sample line
// name{label="value",...} value, with its comment lines left out.
func parseExposition(text string) ([]turnon.Sample, error) {
	var samples []turnon.Sample
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		labels := map[string]string{}
		name, rest := line, ""
		if i := strings.IndexAny(line, "{ "); i >= 0 {
			name, rest = line[:i], line[i:]
		}
		labels["__name__"] = name
		if strings.HasPrefix(rest, "{") {
			end, err := parseLabels(rest, labels)
			if err != nil {
				return nil, fmt.Errorf("the line %q: %w", line, err)
			}
			rest = rest[end:]
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return nil, fmt.Errorf("the line %q holds no value", line)
		}
		value, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			return nil, fmt.Errorf("the line %q: %w", line, err)
		}
		samples = append(samples, turnon.Sample{Labels: labels, Value: value})
	}
	return samples, nil
}

// parseLabels reads the label set at the start of rest, {name="value",...}, into labels, and
// returns the index just past its closing brace.
func parseLabels(rest string, labels map[string]string) (int, error) {
	i := 1
	for {
		for i < len(rest) && (rest[i] == ',' || rest[i] == ' ') {
			i++
		}
		if i < len(rest) && rest[i] == '}' {
			return i + 1, nil
		}
		eq := strings.IndexByte(rest[i:], '=')
		if eq < 0 || i+eq+1 >= len(rest) || rest[i+eq+1] != '"' {
			return 0, fmt.Errorf("a label at %d is not name=\"value\"", i)
		}
		name := rest[i : i+eq]
		start := i + eq + 1
		end := start + 1
		for end < len(rest) && rest[end] != '"' {
			if rest[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(rest) {
			return 0, fmt.Errorf("the label %s has no closing quote", name)
		}
		value, err := strconv.Unquote(rest[start : end+1])
		if err != nil {
			return 0, fmt.Errorf("the label %s: %w", name, err)
		}
		labels[name] = value
		i = end + 1
	}
}
