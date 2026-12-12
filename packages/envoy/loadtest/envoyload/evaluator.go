package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
)

// The rule evaluator (README "The record", `evaluator`): a Prometheus of the `promtool` row's
// release (fetch_prometheus.go) that scrapes the run's programs at production's intervals and
// evaluates the alert rules of the harness's own checkout, rendered by packages/envoy/alertrules.
// The harness reads Prometheus's answers about its alerts, rules and targets as they are; it
// counts nothing itself. A rule whose every series belongs to a program the run file does not
// start (seriesProgram) is not_run: Prometheus never loads it. Of the rules it evaluates, one that
// reads a series no program of the run serves at the start is reported not_served with the series
// it lacks, which the judge passes only for a build with before_counters: true (job.not-served).

// The production intervals: the probe is scraped every 10 s, the listener and Dispatch every
// 60 s, and the rules are evaluated every 30 s (the rules' own tests, packages/envoy/alerts/check,
// evaluate at the same three). The harness reads the alerts, the rules and the targets every 5 s,
// so it sees the result of each evaluation.
const (
	probeScrapeInterval    = 10 * time.Second
	listenerScrapeInterval = 60 * time.Second
	dispatchScrapeInterval = 60 * time.Second
	evaluationInterval     = 30 * time.Second
	alertReadInterval      = 5 * time.Second
)

// The rules files, relative to the harness's checkout: the source the evaluator renders, and the
// render production deploys, which the source's own test holds to a fresh render.
const (
	rulesSourcePath    = "packages/envoy/alerts/delivery.rules.yaml"
	rulesCommittedPath = "packages/envoy/alerts/delivery.rules.rendered.yaml"
)

// The evaluator's files, under the run's work directory, and its child process.
const (
	evaluatorDir         = "evaluator"
	evaluatorRulesFile   = "delivery.rules.yaml"
	evaluatorConfigFile  = "prometheus.yml"
	evaluatorDataDir     = "data"
	evaluatorProgram     = "prometheus"
	evaluatorInstanceID  = "prometheus"
	scrapeProbe          = "probe"
	metricsPath          = "/metrics"
	evaluatorReadyPath   = "/-/ready"
	evaluatorAlertsPath  = "/api/v1/alerts"
	evaluatorRulesPath   = "/api/v1/rules"
	evaluatorTargetsPath = "/api/v1/targets"
)

// Defaults of EvaluatorConfig, and bounds of the evaluator's own requests.
const (
	defaultEvaluatorAddress      = "127.0.0.1:19090"
	defaultEvaluatorReadyTimeout = time.Minute
	evaluatorHTTPTimeout         = 10 * time.Second
	evaluatorReadyPoll           = 100 * time.Millisecond
	// maxEvaluatorAnswer bounds a body the evaluator reads: a /metrics answer of a program, or one
	// of Prometheus's answers.
	maxEvaluatorAnswer = 64 << 20
	// maxEvaluatorReadErrors is how many failed reads the record keeps by their error; it counts
	// every one.
	maxEvaluatorReadErrors = 20
)

// The states of an alerting rule in Prometheus's /api/v1/rules answer, and the two of them an
// active alert instance in /api/v1/alerts has. A rule is unknown until Prometheus first evaluates
// it, with the zero time as its lastEvaluation, and inactive, pending or firing from then on
// (rules/alerting.go of the pinned release).
const (
	ruleUnknown  = "unknown"
	ruleInactive = "inactive"
	rulePending  = "pending"
	ruleFiring   = "firing"
)

// The status of a rule in the record.
const (
	ruleServed    = "served"
	ruleNotServed = "not_served"
	ruleNotRun    = "not_run"
)

// probeSeriesPrefix begins the name of each series the probe serves (seriesProgram).
const probeSeriesPrefix = "envoy_probe_"

// ScrapeTarget is one program generation the evaluator scrapes: its program (listener, dispatch
// or probe), its instance id, and the host:port that answers its /metrics. Started is whether the
// generation runs when Start is called: Start reads its /metrics once, to learn which series the
// build serves. A generation the run starts later is scraped from then on but not read at start.
type ScrapeTarget struct {
	Program    string
	InstanceID string
	Address    string
	Started    bool
}

// ProcessStarter starts cmd as a child whose output the attempt spools and whose end its
// finalization awaits: AttemptRecorder.StartChild.
type ProcessStarter func(ctx context.Context, program, instanceID string, cmd *exec.Cmd) (*ProcessSpool, error)

// EvaluatorConfig is what NewEvaluator is given.
type EvaluatorConfig struct {
	// Checkout is the harness's checkout, at the harness commit.
	Checkout string
	// WorkDir is the run's work directory; the evaluator writes under WorkDir/evaluator.
	WorkDir string
	// Prometheus is the server FetchPrometheus extracted.
	Prometheus FetchedPrometheus
	// Targets are the run's program generations. Their programs are the programs the run file
	// starts, which decide each not_run rule.
	Targets []ScrapeTarget
	// Overrides are the run file's rule_overrides, none by default.
	Overrides []RuleOverride
	// Start starts Prometheus as a child of the attempt.
	Start ProcessStarter
	// HTTP reads the programs' /metrics and Prometheus's answers; one of the evaluator's own where nil.
	HTTP *http.Client
	// Address is the loopback host:port Prometheus listens on; 127.0.0.1:19090 where empty.
	Address string
	// ReadyTimeout bounds the wait for Prometheus's /-/ready; a minute where 0.
	ReadyTimeout time.Duration
}

// EvaluatorRecord is the record's `evaluator` section (testdata/results-v1.schema.json).
type EvaluatorRecord struct {
	PrometheusVersion string             `json:"prometheus_version"`
	RulesSource       string             `json:"rules_source"`
	RulesRendered     string             `json:"rules_rendered"`
	RulesCommitted    string             `json:"rules_committed"`
	Intervals         EvaluatorIntervals `json:"intervals"`
	RuleOverrides     []RuleOverrideUsed `json:"rule_overrides"`
	Rules             []EvaluatorRule    `json:"rules"`
	// MetricsAtStart is each /metrics answer Start read, by its digest; Body holds the bytes for
	// the caller to store as an object.
	MetricsAtStart []MetricsAtStart `json:"metrics_at_start"`
	// Alerts is each active alert instance /api/v1/alerts answered, as it answered it.
	Alerts []ActiveAlert `json:"alerts"`
	// Targets is each target /api/v1/targets answered, with each scrape time it reported.
	Targets []ScrapedTarget `json:"targets"`
	// Reads counts the reads of the three answers; ReadFailures those of which one answer or more
	// failed, the first of whose errors ReadErrors keeps.
	Reads        int                  `json:"reads"`
	ReadFailures int                  `json:"read_failures"`
	ReadErrors   []EvaluatorReadError `json:"read_errors"`
}

// EvaluatorIntervals are the evaluator's intervals in seconds.
type EvaluatorIntervals struct {
	ProbeScrapeS    float64 `json:"probe_scrape_s"`
	ListenerScrapeS float64 `json:"listener_scrape_s"`
	DispatchScrapeS float64 `json:"dispatch_scrape_s"`
	EvaluationS     float64 `json:"evaluation_s"`
	AlertReadS      float64 `json:"alert_read_s"`
}

// RuleOverrideUsed is one rule_overrides entry the render applied: the alert, and the expression
// and `for` that replaced the render's, empty for the one an entry left as rendered.
type RuleOverrideUsed struct {
	Alert string `json:"alert"`
	Expr  string `json:"expr"`
	For   string `json:"for"`
}

// EvaluatorRule is one rule of the render: its group and alert, its expression and the series it
// reads, whether the run's programs serve each of them (status, and missing_series where not),
// Prometheus's last health and error of it, and each change of its state. A not_run rule names in
// Program the program its series need, which the run file does not start.
type EvaluatorRule struct {
	Group         string           `json:"group"`
	Alert         string           `json:"alert"`
	Expr          string           `json:"expr"`
	Series        []string         `json:"series"`
	Status        string           `json:"status"`
	Program       string           `json:"program,omitempty"`
	MissingSeries []string         `json:"missing_series"`
	Health        string           `json:"health"`
	LastError     string           `json:"last_error"`
	Transitions   []RuleTransition `json:"transitions"`
}

// RuleTransition is a rule's state as Prometheus reported it, from the evaluation at At, the
// rule's lastEvaluation, until the next transition; ReadAt is when the harness first read it. At
// is nil where lastEvaluation is Prometheus's zero time: the unknown state of a rule it has not
// evaluated yet, which no evaluation made and which shows no state of the rule's alert.
type RuleTransition struct {
	State  string     `json:"state"`
	At     *time.Time `json:"at"`
	ReadAt time.Time  `json:"read_at"`
}

// MetricsAtStart is one /metrics answer Start read: its status, 200, or 404 from a build that
// serves no /metrics and so no series, and the SHA-256, size and bytes of a 200's body.
type MetricsAtStart struct {
	Program    string    `json:"program"`
	InstanceID string    `json:"instance_id"`
	Address    string    `json:"address"`
	ReadAt     time.Time `json:"read_at"`
	Status     int       `json:"status"`
	SHA256     string    `json:"sha256"`
	Bytes      int       `json:"bytes"`
	Body       []byte    `json:"-"`
}

// ActiveAlert is one alert instance of /api/v1/alerts, told apart by its labels and the time it
// became active: each state it was read in, from the read that first saw it.
type ActiveAlert struct {
	Labels     map[string]string `json:"labels"`
	ActiveAt   time.Time         `json:"active_at"`
	States     []AlertStateRead  `json:"states"`
	LastReadAt time.Time         `json:"last_read_at"`
}

// AlertStateRead is a state of an active alert instance (pending or firing) and the read that
// first saw it.
type AlertStateRead struct {
	State  string    `json:"state"`
	ReadAt time.Time `json:"read_at"`
}

// ScrapedTarget is one target of /api/v1/targets and each distinct lastScrape it reported.
type ScrapedTarget struct {
	ScrapePool string         `json:"scrape_pool"`
	ScrapeURL  string         `json:"scrape_url"`
	Scrapes    []TargetScrape `json:"scrapes"`
}

// TargetScrape is a target's lastScrape, the health and error of that scrape, and the read that
// first saw it.
type TargetScrape struct {
	At     time.Time `json:"at"`
	Health string    `json:"health"`
	Error  string    `json:"error"`
	ReadAt time.Time `json:"read_at"`
}

// EvaluatorReadError is a read of Prometheus's answers that failed.
type EvaluatorReadError struct {
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

// Evaluator runs one attempt's Prometheus.
type Evaluator struct {
	cfg        EvaluatorConfig
	http       *http.Client
	base       string
	dir        string
	configPath string
	rulesPath  string
	rendered   []byte
	overrides  []RuleOverrideUsed
	child      *ProcessSpool

	mu       sync.Mutex
	rules    []EvaluatorRule
	observed map[ruleKey]*ruleObservation
	metrics  []MetricsAtStart
	alerts   []ActiveAlert
	targets  []ScrapedTarget
	reads    int
	failures int
	errs     []EvaluatorReadError
}

// ruleKey names a rule as /api/v1/rules does: its group and its name.
type ruleKey struct{ group, alert string }

// ruleObservation is what the reads saw of one rule.
type ruleObservation struct {
	health, lastError string
	transitions       []RuleTransition
}

// NewEvaluator renders the rules of cfg.Checkout's packages/envoy/alerts/delivery.rules.yaml with
// the run's overrides, marks not_run each rule whose every series belongs to a program none of
// cfg.Targets is, and writes under cfg.WorkDir/evaluator the render of the other rules, the file
// Prometheus loads, and Prometheus's configuration. It starts nothing.
func NewEvaluator(cfg EvaluatorConfig) (*Evaluator, error) {
	if cfg.Checkout == "" || cfg.WorkDir == "" {
		return nil, errors.New("evaluator: a checkout and a work directory are required")
	}
	if err := checkScrapeTargets(cfg.Targets); err != nil {
		return nil, err
	}
	cfg.Address = cmp.Or(cfg.Address, defaultEvaluatorAddress)
	if cfg.ReadyTimeout == 0 {
		cfg.ReadyTimeout = defaultEvaluatorReadyTimeout
	}
	e := &Evaluator{cfg: cfg, http: cfg.HTTP, base: "http://" + cfg.Address, observed: map[ruleKey]*ruleObservation{}}
	if e.http == nil {
		e.http = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone(), Timeout: evaluatorHTTPTimeout}
	}
	// Absolute, since Prometheus runs in this directory and reads rule_files from its config's.
	dir, err := filepath.Abs(filepath.Join(cfg.WorkDir, evaluatorDir))
	if err != nil {
		return nil, fmt.Errorf("evaluator: %w", err)
	}
	e.dir = dir
	e.rulesPath = filepath.Join(e.dir, evaluatorRulesFile)
	e.configPath = filepath.Join(e.dir, evaluatorConfigFile)

	group, overrides, err := renderRules(cfg.Checkout, cfg.Overrides)
	if err != nil {
		return nil, err
	}
	e.overrides = overrides
	// The run file's programs: a rule none of whose series they serve is not_run, and loaded nowhere.
	started := map[string]bool{}
	for _, t := range cfg.Targets {
		started[t.Program] = true
	}
	evaluated := alertrules.Group{Name: group.Name, Rules: []alertrules.AlertingRule{}}
	for _, r := range group.Rules {
		series, err := ruleSeries(r.Expr)
		if err != nil {
			return nil, fmt.Errorf("evaluator: rule %s: %w", r.Alert, err)
		}
		rule := EvaluatorRule{Group: group.Name, Alert: r.Alert, Expr: r.Expr, Series: nonNilSlice(series), MissingSeries: []string{}}
		if programs := rulePrograms(series); len(programs) > 0 && !slices.ContainsFunc(programs, func(p string) bool { return started[p] }) {
			rule.Status, rule.Program = ruleNotRun, strings.Join(programs, ",")
		} else {
			evaluated.Rules = append(evaluated.Rules, r)
		}
		e.rules = append(e.rules, rule)
	}
	if e.rendered, err = evaluated.Marshal(); err != nil {
		return nil, fmt.Errorf("evaluator: %w", err)
	}
	config, err := prometheusConfig(cfg.Targets, e.rulesPath)
	if err != nil {
		return nil, fmt.Errorf("evaluator: %w", err)
	}
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		return nil, fmt.Errorf("evaluator: %w", err)
	}
	if err := os.WriteFile(e.rulesPath, e.rendered, 0o644); err != nil {
		return nil, fmt.Errorf("evaluator: %w", err)
	}
	if err := os.WriteFile(e.configPath, config, 0o644); err != nil {
		return nil, fmt.Errorf("evaluator: %w", err)
	}
	return e, nil
}

// checkScrapeTargets refuses a target of an unknown program, with an instance id that is no plain
// path segment or an address that is no host:port, and two targets of one program and instance.
func checkScrapeTargets(targets []ScrapeTarget) error {
	var problems []error
	seen := map[string]bool{}
	for i, t := range targets {
		switch t.Program {
		case programListener, programDispatch, scrapeProbe:
		default:
			problems = append(problems, fmt.Errorf("target %d: program %q is none of %s, %s and %s", i, t.Program, programListener, programDispatch, scrapeProbe))
		}
		if !instanceIDPattern.MatchString(t.InstanceID) {
			problems = append(problems, fmt.Errorf("target %d: instance id %q is no plain name", i, t.InstanceID))
		}
		if _, _, err := net.SplitHostPort(t.Address); err != nil {
			problems = append(problems, fmt.Errorf("target %d (%s): address %q: %w", i, t.InstanceID, t.Address, err))
		}
		if job := scrapeJob(t); seen[job] {
			problems = append(problems, fmt.Errorf("target %d: %s is named twice", i, job))
		} else {
			seen[job] = true
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("evaluator: %w", errors.Join(problems...))
	}
	return nil
}

// scrapeJob is the scrape job of a target: its program and its instance id.
func scrapeJob(t ScrapeTarget) string {
	return t.Program + "-" + t.InstanceID
}

// scrapeInterval is how often production scrapes a program.
func scrapeInterval(program string) time.Duration {
	switch program {
	case scrapeProbe:
		return probeScrapeInterval
	case programDispatch:
		return dispatchScrapeInterval
	default:
		return listenerScrapeInterval
	}
}

// renderRules renders the checkout's rules source at its production values through alertrules,
// then replaces the expression or `for` of each rule an override names. It refuses an override
// of an alert the render does not have, or of one alert twice.
func renderRules(checkout string, overrides []RuleOverride) (alertrules.Group, []RuleOverrideUsed, error) {
	file, err := alertrules.Load(filepath.Join(checkout, filepath.FromSlash(rulesSourcePath)))
	if err != nil {
		return alertrules.Group{}, nil, fmt.Errorf("evaluator: %w", err)
	}
	group, err := file.Render(nil)
	if err != nil {
		return alertrules.Group{}, nil, fmt.Errorf("evaluator: %w", err)
	}
	used := make([]RuleOverrideUsed, 0, len(overrides))
	var problems []error
	for i, o := range overrides {
		j := slices.IndexFunc(group.Rules, func(r alertrules.AlertingRule) bool { return r.Alert == o.Alert })
		switch {
		case j < 0:
			problems = append(problems, fmt.Errorf("rule_overrides[%d] names alert %q, which %s does not have", i, o.Alert, rulesSourcePath))
			continue
		case slices.ContainsFunc(used, func(u RuleOverrideUsed) bool { return u.Alert == o.Alert }):
			problems = append(problems, fmt.Errorf("rule_overrides[%d] overrides alert %q twice", i, o.Alert))
			continue
		}
		if o.Expr != "" {
			group.Rules[j].Expr = o.Expr
		}
		if o.For != "" {
			group.Rules[j].For = o.For
		}
		used = append(used, RuleOverrideUsed(o))
	}
	if len(problems) > 0 {
		return alertrules.Group{}, nil, fmt.Errorf("evaluator: %w", errors.Join(problems...))
	}
	return group, used, nil
}

// The parts of a Prometheus configuration file the evaluator writes.
type (
	promConfigFile struct {
		Global        promGlobal         `yaml:"global"`
		RuleFiles     []string           `yaml:"rule_files"`
		ScrapeConfigs []promScrapeConfig `yaml:"scrape_configs"`
	}
	promGlobal struct {
		EvaluationInterval string `yaml:"evaluation_interval"`
	}
	promScrapeConfig struct {
		JobName        string             `yaml:"job_name"`
		ScrapeInterval string             `yaml:"scrape_interval"`
		MetricsPath    string             `yaml:"metrics_path"`
		StaticConfigs  []promStaticConfig `yaml:"static_configs"`
	}
	promStaticConfig struct {
		Targets []string `yaml:"targets"`
	}
)

// prometheusConfig is the evaluator's Prometheus configuration: the rules evaluated every 30 s
// from the rendered file, and one scrape job for each target at its program's interval.
func prometheusConfig(targets []ScrapeTarget, rulesFile string) ([]byte, error) {
	c := promConfigFile{
		Global:        promGlobal{EvaluationInterval: promDuration(evaluationInterval)},
		RuleFiles:     []string{rulesFile},
		ScrapeConfigs: []promScrapeConfig{},
	}
	for _, t := range targets {
		c.ScrapeConfigs = append(c.ScrapeConfigs, promScrapeConfig{
			JobName:        scrapeJob(t),
			ScrapeInterval: promDuration(scrapeInterval(t.Program)),
			MetricsPath:    metricsPath,
			StaticConfigs:  []promStaticConfig{{Targets: []string{t.Address}}},
		})
	}
	return yaml.Marshal(c)
}

// promDuration writes d in whole seconds, as Prometheus reads a duration.
func promDuration(d time.Duration) string {
	return strconv.FormatInt(int64(d/time.Second), 10) + "s"
}

// HarnessRules is the harness's record of the rules the evaluator ran (HarnessMeta.Rules).
func (e *Evaluator) HarnessRules() *HarnessRules {
	return &HarnessRules{Source: rulesSourcePath, Rendered: e.rulesPath, RenderedSHA256: sha256Hex(e.rendered)}
}

// Start reads the /metrics of each started target once and reports each rule it evaluates that
// reads a series none of those answers serves as not_served, a target that answers 404 serving
// none; then it starts Prometheus as a child of the attempt and waits for its /-/ready.
func (e *Evaluator) Start(ctx context.Context) error {
	switch {
	case e.child != nil:
		return errors.New("evaluator: already started")
	case e.cfg.Start == nil || e.cfg.Prometheus.Binary == "":
		return errors.New("evaluator: a process starter and a Prometheus binary are required")
	}
	if err := e.readMetricsAtStart(ctx); err != nil {
		return err
	}
	cmd := exec.Command(e.cfg.Prometheus.Binary,
		"--config.file="+e.configPath,
		"--storage.tsdb.path="+filepath.Join(e.dir, evaluatorDataDir),
		"--web.listen-address="+e.cfg.Address,
	)
	cmd.Dir = e.dir
	child, err := e.cfg.Start(context.WithoutCancel(ctx), evaluatorProgram, evaluatorInstanceID, cmd)
	if err != nil {
		return fmt.Errorf("evaluator: %w", err)
	}
	e.child = child
	return e.waitReady(ctx)
}

// readMetricsAtStart reads the /metrics of each started target and sets the status of each rule
// that is not not_run from the union of the series they serve. A target that answers 404 serves
// no /metrics, so no series, as the route probe records it; any other answer but 200 fails.
// controls/h-v-job-not-run-from-scrape.patch, a mutation no run applies, makes a rule not_run here
// from the series these answers lack; the evaluator's test of a dropped listener series refuses it.
func (e *Evaluator) readMetricsAtStart(ctx context.Context) error {
	served := map[string]bool{}
	var reads []MetricsAtStart
	for _, t := range e.cfg.Targets {
		if !t.Started {
			continue
		}
		read := MetricsAtStart{Program: t.Program, InstanceID: t.InstanceID, Address: t.Address, ReadAt: time.Now().UTC(), Status: http.StatusOK}
		body, err := e.get(ctx, "http://"+t.Address+metricsPath)
		var refused *statusError
		switch {
		case errors.As(err, &refused) && refused.code == http.StatusNotFound:
			read.Status = refused.code
		case err != nil:
			return fmt.Errorf("evaluator: the /metrics of %s: %w", t.InstanceID, err)
		default:
			names, err := servedSeriesOf(body)
			if err != nil {
				return fmt.Errorf("evaluator: the /metrics of %s: %w", t.InstanceID, err)
			}
			maps.Copy(served, names)
			read.SHA256, read.Bytes, read.Body = sha256Hex(body), len(body), body
		}
		reads = append(reads, read)
	}
	if len(reads) == 0 {
		return errors.New("evaluator: no target is started, so no /metrics shows which series the builds serve")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.metrics = reads
	for i := range e.rules {
		if e.rules[i].Status != ruleNotRun {
			e.rules[i].Status, e.rules[i].MissingSeries = ruleStatus(e.rules[i].Series, served)
		}
	}
	return nil
}

// seriesProgram is the program that serves a series the rules read, by a fixed map of the rules
// file's series: the probe serves each envoy_probe_* series, the listener every other. The run
// file's programs and this map alone make a rule not_run, never a scrape.
func seriesProgram(series string) string {
	if strings.HasPrefix(series, probeSeriesPrefix) {
		return scrapeProbe
	}
	return programListener
}

// rulePrograms is each program that serves one of series (seriesProgram), sorted and each once.
func rulePrograms(series []string) []string {
	programs := make([]string, 0, len(series))
	for _, s := range series {
		programs = append(programs, seriesProgram(s))
	}
	slices.Sort(programs)
	return slices.Compact(programs)
}

// ruleStatus is served where served holds each of series, and otherwise not_served with the
// series it lacks.
func ruleStatus(series []string, served map[string]bool) (string, []string) {
	missing := []string{}
	for _, s := range series {
		if !served[s] {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		return ruleNotServed, missing
	}
	return ruleServed, missing
}

// waitReady waits for Prometheus's /-/ready to answer 200, failing at once when the child ends.
func (e *Evaluator) waitReady(ctx context.Context) error {
	readyCtx, cancel := context.WithTimeout(ctx, e.cfg.ReadyTimeout)
	defer cancel()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-e.child.Done():
			return fmt.Errorf("evaluator: prometheus ended before it was ready: %s", waitText(e.child.Output().WaitResult))
		case <-readyCtx.Done():
			return fmt.Errorf("evaluator: prometheus's %s did not answer 200 within %s: %w", evaluatorReadyPath, e.cfg.ReadyTimeout, readyCtx.Err())
		case <-timer.C:
		}
		if _, err := e.get(readyCtx, e.base+evaluatorReadyPath); err == nil {
			return nil
		}
		timer.Reset(evaluatorReadyPoll)
	}
}

// waitText is a child's wait result as JSON, for an error.
func waitText(r *WaitResult) string {
	data, err := json.Marshal(r)
	if err != nil {
		return err.Error()
	}
	return string(data)
}

// Read reads /api/v1/alerts, /api/v1/rules and /api/v1/targets at once and then every 5 s until
// ctx ends, which returns nil. A failed read is recorded and the reads go on; Prometheus's end
// before ctx's returns an error.
func (e *Evaluator) Read(ctx context.Context) error {
	if e.child == nil {
		return errors.New("evaluator: Read before Start")
	}
	ticker := time.NewTicker(alertReadInterval)
	defer ticker.Stop()
	for {
		_ = e.readOnce(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-e.child.Done():
			return fmt.Errorf("evaluator: prometheus ended during the run: %s", waitText(e.child.Output().WaitResult))
		case <-ticker.C:
		}
	}
}

// readOnce reads the three answers and records what each that parsed holds. A read that fails
// while ctx is live counts as a failed read.
func (e *Evaluator) readOnce(ctx context.Context) error {
	readAt := time.Now().UTC()
	var problems []error
	var (
		alerts  []promAlert
		rules   []promRule
		targets []promTarget
	)
	for _, read := range []struct {
		path  string
		parse func([]byte) error
	}{
		{evaluatorAlertsPath, func(b []byte) (err error) { alerts, err = parseAlertsAnswer(b); return err }},
		{evaluatorRulesPath, func(b []byte) (err error) { rules, err = parseRulesAnswer(b); return err }},
		{evaluatorTargetsPath, func(b []byte) (err error) { targets, err = parseTargetsAnswer(b); return err }},
	} {
		body, err := e.get(ctx, e.base+read.path)
		if err == nil {
			err = read.parse(body)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", read.path, err))
		}
	}
	err := errors.Join(problems...)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.observeAlerts(alerts, readAt)
	e.observeRules(rules, readAt)
	e.observeTargets(targets, readAt)
	if ctx.Err() != nil {
		return err
	}
	e.reads++
	if err != nil {
		e.failures++
		if len(e.errs) < maxEvaluatorReadErrors {
			e.errs = append(e.errs, EvaluatorReadError{At: readAt, Error: err.Error()})
		}
	}
	return err
}

// get answers the body of a GET of url, refusing any status but 200 with a *statusError.
func (e *Evaluator) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxEvaluatorAnswer+1))
	switch {
	case err != nil:
		return nil, err
	case len(body) > maxEvaluatorAnswer:
		return nil, fmt.Errorf("GET %s answered more than %d bytes", url, maxEvaluatorAnswer)
	case resp.StatusCode != http.StatusOK:
		return nil, &statusError{url: url, status: resp.Status, code: resp.StatusCode}
	}
	return body, nil
}

// statusError is a GET answered with a status other than 200.
type statusError struct {
	url, status string
	code        int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("GET %s answered %s", e.url, e.status)
}

// observeAlerts records each instance of an alerts answer, and each state it is in that it was
// not in at the read before. It adds nothing the answer does not hold.
func (e *Evaluator) observeAlerts(alerts []promAlert, readAt time.Time) {
	for _, a := range alerts {
		i := slices.IndexFunc(e.alerts, func(seen ActiveAlert) bool {
			return seen.ActiveAt.Equal(a.ActiveAt) && maps.Equal(seen.Labels, a.Labels)
		})
		if i < 0 {
			e.alerts = append(e.alerts, ActiveAlert{Labels: nonNilMap(a.Labels), ActiveAt: a.ActiveAt, States: []AlertStateRead{}})
			i = len(e.alerts) - 1
		}
		seen := &e.alerts[i]
		if n := len(seen.States); n == 0 || seen.States[n-1].State != a.State {
			seen.States = append(seen.States, AlertStateRead{State: a.State, ReadAt: readAt})
		}
		seen.LastReadAt = readAt
	}
}

// observeRules records each change of an alerting rule's state, with the evaluation that made it,
// none for the unknown state of a rule Prometheus has not evaluated yet.
func (e *Evaluator) observeRules(rules []promRule, readAt time.Time) {
	for _, r := range rules {
		k := ruleKey{r.Group, r.Name}
		o := e.observed[k]
		if o == nil {
			o = &ruleObservation{}
			e.observed[k] = o
		}
		o.health, o.lastError = r.Health, r.LastError
		if n := len(o.transitions); n == 0 || o.transitions[n-1].State != r.State {
			tr := RuleTransition{State: r.State, ReadAt: readAt}
			if !r.LastEvaluation.IsZero() {
				at := r.LastEvaluation
				tr.At = &at
			}
			o.transitions = append(o.transitions, tr)
		}
	}
}

// observeTargets records each target and each lastScrape it reports that the read before did
// not. A target not yet scraped reports no scrape.
func (e *Evaluator) observeTargets(targets []promTarget, readAt time.Time) {
	for _, t := range targets {
		i := slices.IndexFunc(e.targets, func(seen ScrapedTarget) bool {
			return seen.ScrapePool == t.ScrapePool && seen.ScrapeURL == t.ScrapeURL
		})
		if i < 0 {
			e.targets = append(e.targets, ScrapedTarget{ScrapePool: t.ScrapePool, ScrapeURL: t.ScrapeURL, Scrapes: []TargetScrape{}})
			i = len(e.targets) - 1
		}
		seen := &e.targets[i]
		if t.LastScrape.IsZero() {
			continue
		}
		if n := len(seen.Scrapes); n == 0 || !seen.Scrapes[n-1].At.Equal(t.LastScrape) {
			seen.Scrapes = append(seen.Scrapes, TargetScrape{At: t.LastScrape, Health: t.Health, Error: t.LastError, ReadAt: readAt})
		}
	}
}

// Stop reads the answers a last time, ends Prometheus with SIGTERM, and waits for it until ctx
// ends, when it kills it. It fails where Prometheus ended before Stop or did not exit 0.
func (e *Evaluator) Stop(ctx context.Context) error {
	if e.child == nil {
		return nil
	}
	select {
	case <-e.child.Done():
		return fmt.Errorf("evaluator: prometheus ended before its stop: %s", waitText(e.child.Output().WaitResult))
	default:
	}
	_ = e.readOnce(ctx)
	if err := e.child.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("evaluator: %w", err)
	}
	select {
	case <-e.child.Done():
	case <-ctx.Done():
		_ = e.child.Signal(syscall.SIGKILL)
		<-e.child.Done()
		return fmt.Errorf("evaluator: prometheus did not end on SIGTERM before %w, and was killed", ctx.Err())
	}
	if r := e.child.Output().WaitResult; !r.Succeeded() {
		return fmt.Errorf("evaluator: prometheus's stop: %s", waitText(r))
	}
	return nil
}

// Record is the `evaluator` section as it stands: a copy that later reads leave alone. A not_run
// rule's status is set by NewEvaluator, every other rule's once Start has read the targets'
// /metrics.
func (e *Evaluator) Record() EvaluatorRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := EvaluatorRecord{
		PrometheusVersion: e.cfg.Prometheus.Pin.Version,
		RulesSource:       rulesSourcePath,
		RulesRendered:     e.rulesPath,
		RulesCommitted:    rulesCommittedPath,
		Intervals: EvaluatorIntervals{
			ProbeScrapeS:    probeScrapeInterval.Seconds(),
			ListenerScrapeS: listenerScrapeInterval.Seconds(),
			DispatchScrapeS: dispatchScrapeInterval.Seconds(),
			EvaluationS:     evaluationInterval.Seconds(),
			AlertReadS:      alertReadInterval.Seconds(),
		},
		RuleOverrides:  slices.Clone(e.overrides),
		Rules:          make([]EvaluatorRule, len(e.rules)),
		MetricsAtStart: slices.Clone(e.metrics),
		Alerts:         make([]ActiveAlert, len(e.alerts)),
		Targets:        make([]ScrapedTarget, len(e.targets)),
		Reads:          e.reads,
		ReadFailures:   e.failures,
		ReadErrors:     slices.Clone(e.errs),
	}
	for i, rule := range e.rules {
		rule.Series, rule.MissingSeries = slices.Clone(rule.Series), slices.Clone(rule.MissingSeries)
		rule.Transitions = []RuleTransition{}
		if o := e.observed[ruleKey{rule.Group, rule.Alert}]; o != nil {
			rule.Health, rule.LastError, rule.Transitions = o.health, o.lastError, slices.Clone(o.transitions)
		}
		r.Rules[i] = rule
	}
	for i, a := range e.alerts {
		a.Labels, a.States = maps.Clone(a.Labels), slices.Clone(a.States)
		r.Alerts[i] = a
	}
	for i, t := range e.targets {
		t.Scrapes = slices.Clone(t.Scrapes)
		r.Targets[i] = t
	}
	r.MetricsAtStart = nonNilSlice(r.MetricsAtStart)
	r.ReadErrors = nonNilSlice(r.ReadErrors)
	return r
}

// servedSeriesOf is each series a raw /metrics answer serves, by name: the name of each sample,
// each family a # TYPE line declares, with or without samples, and for a histogram's family its
// _bucket, _count and _sum series, for a summary's its _count and _sum.
func servedSeriesOf(body []byte) (map[string]bool, error) {
	exp, err := parseExposition(body)
	if err != nil {
		return nil, err
	}
	served := make(map[string]bool, len(exp.types)+len(exp.samples))
	for name, typ := range exp.types {
		served[name] = true
		switch typ {
		case "histogram":
			served[name+"_bucket"], served[name+"_count"], served[name+"_sum"] = true, true, true
		case "summary":
			served[name+"_count"], served[name+"_sum"] = true, true
		}
	}
	for _, s := range exp.samples {
		served[s.name] = true
	}
	return served, nil
}

// promqlKeywords are the words PromQL's lexer reads, in any case, as an operator, a modifier, an
// aggregation or a number, never as a metric's name: a metric of such a name is written
// {__name__="..."}.
var promqlKeywords = map[string]bool{
	"and": true, "or": true, "unless": true, "atan2": true, "bool": true, "offset": true,
	"by": true, "without": true, "on": true, "ignoring": true, "group_left": true, "group_right": true,
	"sum": true, "avg": true, "count": true, "min": true, "max": true, "group": true, "stddev": true,
	"stdvar": true, "topk": true, "bottomk": true, "count_values": true, "quantile": true,
	"limitk": true, "limit_ratio": true, "start": true, "end": true, "step": true, "inf": true, "nan": true,
}

// labelListKeywords are the keywords a parenthesised list of label names may follow.
var labelListKeywords = map[string]bool{"by": true, "without": true, "on": true, "ignoring": true, "group_left": true, "group_right": true}

// ruleSeries is each metric name a PromQL expression reads, sorted and each once. It scans the
// expression as PromQL's lexer reads it: an identifier is a metric's name unless it is a keyword,
// a function's name (an identifier before "("), a label of a matcher block or of the list after
// by, without, on, ignoring, group_left or group_right, or part of a number or a duration; a
// string, a range or subquery in brackets and a # comment name nothing. A matcher block with no
// name before it names the metric of its __name__="..." matcher, or of a quoted name standing
// alone. A histogram's _bucket, _count or _sum series is named as the expression writes it, and
// servedSeriesOf serves it from its family. The parser of Prometheus's own module is not used:
// packages/envoy/alerts/check keeps it in a module of its own, out of this module's graph.
func ruleSeries(expr string) ([]string, error) {
	names := map[string]bool{}
	s := expr
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case isPromQLQuote(c):
			end, err := skipPromQLString(s, i)
			if err != nil {
				return nil, err
			}
			i = end
		case c == '[':
			end := strings.IndexByte(s[i:], ']')
			if end < 0 {
				return nil, fmt.Errorf("the range at byte %d of %q is never closed", i, expr)
			}
			i += end + 1
		case c == '{':
			name, end, err := readMatchers(s, i)
			if err != nil {
				return nil, fmt.Errorf("%q: %w", expr, err)
			}
			if name != "" {
				names[name] = true
			}
			i = end
		case '0' <= c && c <= '9' || c == '.' && i+1 < len(s) && '0' <= s[i+1] && s[i+1] <= '9':
			i = skipPromQLNumber(s, i)
		case metricNameByte(c, true):
			start := i
			for i < len(s) && metricNameByte(s[i], false) {
				i++
			}
			word, next := s[start:i], skipPromQLSpace(s, i)
			keyword := strings.ToLower(word)
			switch {
			case labelListKeywords[keyword]:
				if next < len(s) && s[next] == '(' {
					end := strings.IndexByte(s[next:], ')')
					if end < 0 {
						return nil, fmt.Errorf("the label list after %s at byte %d of %q is never closed", word, start, expr)
					}
					i = next + end + 1
				}
			case promqlKeywords[keyword], next < len(s) && s[next] == '(':
			default:
				names[word] = true
				if next < len(s) && s[next] == '{' {
					_, end, err := readMatchers(s, next)
					if err != nil {
						return nil, fmt.Errorf("%q: %w", expr, err)
					}
					i = end
				}
			}
		default:
			i++
		}
	}
	return slices.Sorted(maps.Keys(names)), nil
}

// readMatchers reads the matcher block whose "{" is s[i], and answers the metric name it gives
// (a __name__="..." matcher, or a quoted name standing alone; "" for none) and the index past its
// "}".
func readMatchers(s string, i int) (string, int, error) {
	name := ""
	for i++; ; {
		i = skipPromQLSpace(s, i)
		switch {
		case i >= len(s):
			return "", 0, errors.New("a matcher block is never closed")
		case s[i] == '}':
			return name, i + 1, nil
		}
		label, quoted := "", isPromQLQuote(s[i])
		if quoted {
			end, err := skipPromQLString(s, i)
			if err != nil {
				return "", 0, err
			}
			if label, err = unquotePromQL(s[i:end]); err != nil {
				return "", 0, err
			}
			i = end
		} else {
			start := i
			for i < len(s) && labelNameByte(s[i], i == start) {
				i++
			}
			if i == start {
				return "", 0, fmt.Errorf("no label name at byte %d", start)
			}
			label = s[start:i]
		}
		i = skipPromQLSpace(s, i)
		op := ""
		for _, candidate := range []string{"=~", "!~", "!=", "="} {
			if strings.HasPrefix(s[i:], candidate) {
				op = candidate
				break
			}
		}
		switch {
		case op == "" && quoted:
			name = label
		case op == "":
			return "", 0, fmt.Errorf("the label %s at byte %d has no matcher", label, i)
		default:
			i = skipPromQLSpace(s, i+len(op))
			if i >= len(s) || !isPromQLQuote(s[i]) {
				return "", 0, fmt.Errorf("the value of the label %s is not quoted", label)
			}
			end, err := skipPromQLString(s, i)
			if err != nil {
				return "", 0, err
			}
			value, err := unquotePromQL(s[i:end])
			if err != nil {
				return "", 0, err
			}
			if label == "__name__" && op == "=" {
				name = value
			}
			i = end
		}
		if i = skipPromQLSpace(s, i); i < len(s) && s[i] == ',' {
			i++
		}
	}
}

// isPromQLQuote is whether c opens a PromQL string.
func isPromQLQuote(c byte) bool {
	return c == '"' || c == '\'' || c == '`'
}

// skipPromQLString answers the index past the string whose opening quote is s[i]. A backslash
// escapes the next byte, except in a raw string.
func skipPromQLString(s string, i int) (int, error) {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == '\\' && q != '`':
			j++
		case s[j] == q:
			return j + 1, nil
		}
	}
	return 0, fmt.Errorf("the string at byte %d is never closed", i)
}

// unquotePromQL is the value of a PromQL string literal.
func unquotePromQL(lit string) (string, error) {
	if lit[0] == '\'' {
		body := strings.ReplaceAll(strings.ReplaceAll(lit[1:len(lit)-1], `\'`, `'`), `"`, `\"`)
		lit = `"` + body + `"`
	}
	value, err := strconv.Unquote(lit)
	if err != nil {
		return "", fmt.Errorf("the string %s: %w", lit, err)
	}
	return value, nil
}

// skipPromQLNumber answers the index past the number or duration at s[i]: digits, letters, dots
// and underscores, and a sign after the exponent of a decimal.
func skipPromQLNumber(s string, i int) int {
	hex := strings.HasPrefix(s[i:], "0x") || strings.HasPrefix(s[i:], "0X")
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case labelNameByte(c, false) || c == '.':
		case (c == '+' || c == '-') && !hex && (s[i-1] == 'e' || s[i-1] == 'E'):
		default:
			return i
		}
	}
	return i
}

// skipPromQLSpace answers the index of the first byte at or after i that is no white space.
func skipPromQLSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

// promAlert is an instance of Prometheus's /api/v1/alerts answer.
type promAlert struct {
	Labels   map[string]string `json:"labels"`
	State    string            `json:"state"`
	ActiveAt time.Time         `json:"activeAt"`
}

// promRule is an alerting rule of Prometheus's /api/v1/rules answer, with its group's name.
type promRule struct {
	Group          string    `json:"-"`
	Name           string    `json:"name"`
	Type           string    `json:"type"`
	State          string    `json:"state"`
	Health         string    `json:"health"`
	LastError      string    `json:"lastError"`
	LastEvaluation time.Time `json:"lastEvaluation"`
}

// promTarget is an active target of Prometheus's /api/v1/targets answer.
type promTarget struct {
	ScrapePool string    `json:"scrapePool"`
	ScrapeURL  string    `json:"scrapeUrl"`
	Health     string    `json:"health"`
	LastError  string    `json:"lastError"`
	LastScrape time.Time `json:"lastScrape"`
}

// decodePromAnswer reads the data of a Prometheus API answer into data, refusing an answer whose
// status is not success.
func decodePromAnswer(body []byte, data any) error {
	var answer struct {
		Status string          `json:"status"`
		Error  string          `json:"error"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return err
	}
	if answer.Status != "success" {
		return fmt.Errorf("the answer's status is %q: %s", answer.Status, answer.Error)
	}
	return json.Unmarshal(answer.Data, data)
}

// parseAlertsAnswer is each active alert instance of an /api/v1/alerts answer. That answer holds
// pending and firing instances alone, and an instance in any other state is refused: an inactive
// rule has no instance there.
func parseAlertsAnswer(body []byte) ([]promAlert, error) {
	var data struct {
		Alerts []promAlert `json:"alerts"`
	}
	if err := decodePromAnswer(body, &data); err != nil {
		return nil, err
	}
	for _, a := range data.Alerts {
		if a.State != rulePending && a.State != ruleFiring {
			return nil, fmt.Errorf("the alert %v is %q, neither %s nor %s", a.Labels, a.State, rulePending, ruleFiring)
		}
	}
	return data.Alerts, nil
}

// parseRulesAnswer is each alerting rule of an /api/v1/rules answer, in the answer's order; a
// recording rule has no state and is left out. It refuses a state that is none of unknown,
// inactive, pending and firing, and an inactive, pending or firing rule with no lastEvaluation,
// which Prometheus reports as unknown. An unknown rule may carry a lastEvaluation: Prometheus
// reads a rule's state before its evaluation time, so a read as the first evaluation ends can
// see both.
func parseRulesAnswer(body []byte) ([]promRule, error) {
	var data struct {
		Groups []struct {
			Name  string     `json:"name"`
			Rules []promRule `json:"rules"`
		} `json:"groups"`
	}
	if err := decodePromAnswer(body, &data); err != nil {
		return nil, err
	}
	var rules []promRule
	for _, g := range data.Groups {
		for _, r := range g.Rules {
			if r.Type != "alerting" {
				continue
			}
			switch r.State {
			case ruleUnknown:
			case ruleInactive, rulePending, ruleFiring:
				if r.LastEvaluation.IsZero() {
					return nil, fmt.Errorf("the rule %s/%s is %q with no lastEvaluation; Prometheus reports a rule it has not evaluated as %s", g.Name, r.Name, r.State, ruleUnknown)
				}
			default:
				return nil, fmt.Errorf("the rule %s/%s is %q, none of %s, %s, %s and %s", g.Name, r.Name, r.State, ruleUnknown, ruleInactive, rulePending, ruleFiring)
			}
			r.Group = g.Name
			rules = append(rules, r)
		}
	}
	return rules, nil
}

// parseTargetsAnswer is each active target of an /api/v1/targets answer.
func parseTargetsAnswer(body []byte) ([]promTarget, error) {
	var data struct {
		ActiveTargets []promTarget `json:"activeTargets"`
	}
	if err := decodePromAnswer(body, &data); err != nil {
		return nil, err
	}
	return data.ActiveTargets, nil
}
