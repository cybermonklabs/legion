package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// loadgen issue-reads-forms is the dry pass of P10 (dispatch://INFRA-7290, the architect's
// decision dispatch://INFRA-7290/comment/07a8867a-c014-4511-bdea-c13e1398d7e7), run on the seeded
// stack before the clock. The access line holds the path and not the query, so a line of a
// hidden-query variant can have been any form of its route, and a form's cost depends on its
// target: for each target of each such variant it reads each candidate form (the variant's
// forms, each cut filled for the target) 2 times to warm and 5 times measured, each measured read
// under a user agent of its own (loadgen-issue-reads/forms.<pass>.<n>), takes the median of the 5
// elapsed_ms of its access lines in the stack's dispatch.log, and chooses the form that measured
// slowest there, a tie going to the first in the variant's order. A form that answers other than
// 200 fails the pass and is never chosen; so does a form with fewer measured lines than reads. A
// recorded miss (a variant whose expected status is not 200) is no form: each of its targets is
// read once and must answer its status. It writes forms.json (the choices the driver sends, and
// every target's times) and prints each target's times and choice; its exit status is non-zero
// on a refused form or a miss that answered otherwise.
//
// A form's cut ({cut}) is half a second after a version was written, read from the stack's
// Postgres: for a version route, the version the target asks for, so the walk P9 bounds runs past
// every later version; for a document's other routes, the document's middle version; for an
// issue's routes, the middle version of its deepest document (of the most versions), or a second
// after the issue was created where it holds none; for a project's or a session's list, the
// middle version of the owner's deepest document, or the time of the pass where it holds none.

const (
	formsWarmReads     = 2
	formsMeasuredReads = 5
	formsAgentPrefix   = issueReadsAgentProduct + "/forms."
)

// formProbe is one candidate form of one target: the request sent and the measured reads' user
// agent.
type formProbe struct {
	Variant   string     `json:"variant"`
	Target    readTarget `json:"target"`
	Candidate string     `json:"candidate"`
	Query     string     `json:"query"`
	UserAgent string     `json:"user_agent"`
	path      string
	person    bool
	// statuses and code are what the measured reads answered, and the error code of a refusal.
	statuses []int
	code     string
}

// formMeasurement is one probe measured from its access lines.
type formMeasurement struct {
	Candidate string `json:"candidate"`
	Query     string `json:"query"`
	TimesMs   []int  `json:"times_ms"`
	MedianMs  int    `json:"median_ms"`
	Status    int    `json:"status"`
	Code      string `json:"code,omitempty"`
	Refused   string `json:"refused,omitempty"`
}

// formsTarget is one target's measured forms and its choice, as forms.json records it.
type formsTarget struct {
	Variant string            `json:"variant"`
	Target  readTarget        `json:"target"`
	Forms   []formMeasurement `json:"forms"`
	Chosen  string            `json:"chosen"`
}

// formsFile is forms.json: the choices the driver reads, and what the pass measured.
type formsFile struct {
	Choices []formChoice  `json:"choices"`
	Targets []formsTarget `json:"targets"`
	Misses  []missCheck   `json:"misses"`
	Refused []string      `json:"refused"`
}

// missCheck is one recorded miss's target read once, held to its expected status.
type missCheck struct {
	Variant  string     `json:"variant"`
	Target   readTarget `json:"target"`
	Expected int        `json:"expected_status"`
	Status   int        `json:"status"`
}

// planFormProbes is every probe of the hidden-query variants of w: each candidate form of each
// target, its cut filled by cutOf, each under its own user agent.
func planFormProbes(w issueReadsWorkload, targets issueReadsTargets, agentPrefix string, cutOf func(workloadVariant, readTarget) (string, error)) ([]formProbe, error) {
	var probes []formProbe
	for _, v := range w.Variants {
		if !v.HiddenQuery {
			continue
		}
		if len(v.Forms) == 0 {
			return nil, fmt.Errorf("variant %s: a hidden query and no form to measure", v.Name)
		}
		for _, tw := range v.Weights {
			path, _, err := fillPath(v.Path, v.TargetKind, tw.Target, targets)
			if err != nil {
				return nil, fmt.Errorf("variant %s: target %s: %w", v.Name, targetText(tw.Target), err)
			}
			cut := ""
			for _, form := range v.Forms {
				query := form
				if strings.Contains(form, cutPlaceholder) {
					if cut == "" {
						if cut, err = cutOf(v, tw.Target); err != nil {
							return nil, fmt.Errorf("variant %s: target %s: its cut: %w", v.Name, targetText(tw.Target), err)
						}
					}
					query = strings.ReplaceAll(form, cutPlaceholder, cut)
				}
				probes = append(probes, formProbe{Variant: v.Name, Target: tw.Target, Candidate: form, Query: query,
					UserAgent: agentPrefix + strconv.Itoa(len(probes)+1), path: path, person: v.Credential == credentialPerson})
			}
		}
	}
	return probes, nil
}

// chooseForms measures each probe from the access lines that carry its user agent and chooses,
// for each target, the slowest form by its median elapsed_ms (the first in the variant's order of
// those that tie). A probe refused - a status other than 200 on its line or in its client's
// answers, or fewer lines than its measured reads - is never chosen, and is named in refused; a
// target whose every form was refused has no choice.
func chooseForms(probes []formProbe, lines []accessLine) (out formsFile, err error) {
	byAgent := map[string][]accessLine{}
	for _, l := range lines {
		if ua := l.get("user_agent"); strings.HasPrefix(ua, formsAgentPrefix) {
			byAgent[ua] = append(byAgent[ua], l)
		}
	}
	out.Choices, out.Targets, out.Refused = []formChoice{}, []formsTarget{}, []string{}
	var current *formsTarget
	best := -1
	flush := func() {
		if current == nil {
			return
		}
		if best >= 0 {
			current.Chosen = current.Forms[best].Query
			out.Choices = append(out.Choices, formChoice{Variant: current.Variant, Target: current.Target, Query: current.Chosen})
		}
		out.Targets = append(out.Targets, *current)
	}
	for _, p := range probes {
		if current == nil || current.Variant != p.Variant || current.Target != p.Target {
			flush()
			current, best = &formsTarget{Variant: p.Variant, Target: p.Target}, -1
		}
		m := formMeasurement{Candidate: p.Candidate, Query: p.Query, Status: http.StatusOK, Code: p.code}
		for _, s := range p.statuses {
			if s != http.StatusOK {
				m.Status = s
			}
		}
		for _, l := range byAgent[p.UserAgent] {
			elapsed, err := l.intField("elapsed_ms")
			if err != nil {
				return out, fmt.Errorf("a line of %s: %w", p.UserAgent, err)
			}
			status, err := l.intField("status")
			if err != nil {
				return out, fmt.Errorf("a line of %s: %w", p.UserAgent, err)
			}
			if status != http.StatusOK {
				m.Status = status
			}
			m.TimesMs = append(m.TimesMs, elapsed)
		}
		switch {
		case m.Status != http.StatusOK:
			m.Refused = "answered " + strconv.Itoa(m.Status)
			if m.Code != "" {
				m.Refused += " " + m.Code
			}
		case len(m.TimesMs) < formsMeasuredReads:
			m.Refused = fmt.Sprintf("%d access lines of %d measured reads", len(m.TimesMs), formsMeasuredReads)
		}
		if m.TimesMs == nil {
			m.TimesMs = []int{}
		}
		sorted := slices.Clone(m.TimesMs)
		slices.Sort(sorted)
		if len(sorted) > 0 {
			m.MedianMs = sorted[len(sorted)/2]
		}
		current.Forms = append(current.Forms, m)
		if m.Refused != "" {
			out.Refused = append(out.Refused, fmt.Sprintf("%s %s ?%s: %s", p.Variant, targetText(p.Target), p.Query, m.Refused))
			continue
		}
		if best < 0 || m.MedianMs > current.Forms[best].MedianMs {
			best = len(current.Forms) - 1
		}
	}
	flush()
	return out, nil
}

// formsSender reads the stack for the pass.
type formsSender struct {
	base, token string
	client      *http.Client
}

// read sends one read under ua and reads its whole answer, answering its status and error code.
func (s *formsSender) read(ctx context.Context, path, query, ua string, person bool) (int, string, error) {
	if query != "" {
		path += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ua)
	if person {
		req.Header.Set("X-Dispatch-User", issueReadsPerson)
	} else {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", err
	}
	code := ""
	if resp.StatusCode != http.StatusOK {
		code = errorCode(body)
	}
	return resp.StatusCode, code, nil
}

// cutFinder fills a form's cut from the stack's Postgres.
type cutFinder struct {
	ctx     context.Context
	pool    *pgxpool.Pool
	targets issueReadsTargets
	now     time.Time
}

// versionCut is half a second after version number of artifact id was written.
func (c *cutFinder) versionCut(id string, number int) (string, error) {
	var at time.Time
	if err := c.pool.QueryRow(c.ctx, `select created_at from public.artifact_versions where artifact_id = $1 and number = $2`, id, number).Scan(&at); err != nil {
		return "", fmt.Errorf("version %d of %s: %w", number, id, err)
	}
	return formatCut(at.Add(500 * time.Millisecond)), nil
}

func formatCut(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z07:00") }

// deepest is the owner's document of the most versions in targets.json.
func (c *cutFinder) deepest(ownerKind, owner string) (seededArtifact, bool) {
	var best seededArtifact
	found := false
	for _, name := range slices.Sorted(maps.Keys(c.targets.Artifacts)) {
		a := c.targets.Artifacts[name]
		if a.OwnerKind == ownerKind && a.Owner == owner && a.Kind == "doc" && a.Newest > best.Newest {
			best, found = a, true
		}
	}
	return best, found
}

func (c *cutFinder) cut(v workloadVariant, t readTarget) (string, error) {
	var a seededArtifact
	held := false
	switch v.TargetKind {
	case targetArtifact:
		a, held = c.targets.Artifacts[t.Artifact]
	case targetOwnerRef:
		for name, x := range c.targets.Artifacts {
			if x.OwnerKind == t.OwnerKind && x.Owner == t.Owner && (name == t.Ref || x.Filename == t.Ref) {
				a, held = x, true
			}
		}
	case targetIssue:
		a, held = c.deepest("issue", t.Issue)
		if !held {
			var at time.Time
			if err := c.pool.QueryRow(c.ctx, `select created_at from public.issues where key = $1`, t.Issue).Scan(&at); err != nil {
				return "", fmt.Errorf("issue %s: %w", t.Issue, err)
			}
			return formatCut(at.Add(time.Second)), nil
		}
	case targetOwnerList:
		if a, held = c.deepest(t.OwnerKind, t.Owner); !held {
			if t.OwnerKind == "issue" {
				return c.cut(workloadVariant{TargetKind: targetIssue}, readTarget{Issue: t.Owner})
			}
			return formatCut(c.now), nil
		}
	}
	if !held || a.ID == "" {
		return "", errors.New("targets.json holds no artifact of it")
	}
	if t.Number != 0 {
		return c.versionCut(a.ID, t.Number)
	}
	return c.versionCut(a.ID, max((a.Newest+1)/2, 1))
}

// stackLogFile is the log the running Dispatch writes, as stack.json records it.
func stackLogFile(stackPath string) (string, error) {
	var st struct {
		DispatchLog string `json:"dispatch_log"`
	}
	if err := readJSONFile(stackPath, &st); err != nil {
		return "", err
	}
	if st.DispatchLog == "" {
		return "", fmt.Errorf("%s records no dispatch_log: give -log", stackPath)
	}
	return st.DispatchLog, nil
}

// runIssueReadsForms is loadgen issue-reads-forms.
func runIssueReadsForms(args []string) error {
	fs := flag.NewFlagSet("issue-reads-forms", flag.ExitOnError)
	var ep endpointFlags
	ep.register(fs)
	workloadFile := fs.String("workload", "", "the workload file (loadtest/issue-reads-workload.json)")
	targetsFile := fs.String("targets", "", "targets.json: each seeded issue and artifact (loadgen issue-reads-writes)")
	out := fs.String("out", "", "forms.json: each hidden-query target's chosen form, and every target's times")
	logFile := fs.String("log", "", "the running Dispatch's log (default stack.json's dispatch_log)")
	parallel := fs.Int("parallel", 1, "targets measured at once (each target's forms one after another)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *workloadFile == "" || *targetsFile == "" || *out == "" {
		return errors.New("-workload, -targets and -out are required")
	}
	if *parallel < 1 {
		return errors.New("-parallel is at least 1")
	}
	var w issueReadsWorkload
	var targets issueReadsTargets
	if err := readJSONFile(*workloadFile, &w); err != nil {
		return err
	}
	if err := readJSONFile(*targetsFile, &targets); err != nil {
		return err
	}
	ctx := context.Background()
	e, err := ep.resolve()
	if err != nil {
		return err
	}
	if err := checkStack(ctx, e); err != nil {
		return err
	}
	if *logFile == "" {
		if *logFile, err = stackLogFile(e.stack); err != nil {
			return err
		}
	}
	pool, err := pgxpool.New(ctx, e.pg)
	if err != nil {
		return err
	}
	defer pool.Close()
	finder := &cutFinder{ctx: ctx, pool: pool, targets: targets, now: time.Now()}
	// The pass's own prefix (forms.<start>.<n>), so the lines of an earlier pass on the same log
	// are no measurement of this one.
	probes, err := planFormProbes(w, targets, formsAgentPrefix+strconv.FormatInt(finder.now.Unix(), 10)+".", finder.cut)
	if err != nil {
		return err
	}
	s := &formsSender{base: strings.TrimRight(e.dispatch, "/"), token: e.token, client: &http.Client{Timeout: 120 * time.Second}}
	misses, err := checkMisses(ctx, s, w, targets)
	if err != nil {
		return err
	}
	started := time.Now()
	fmt.Printf("issue-reads-forms: %d forms of hidden-query targets, %d reads each\n", len(probes), formsWarmReads+formsMeasuredReads)
	// Each target's forms are read one after another, so a target's forms are measured alike;
	// -parallel targets at once.
	var groups [][]int
	for i := range probes {
		if i == 0 || probes[i].Variant != probes[i-1].Variant || probes[i].Target != probes[i-1].Target {
			groups = append(groups, nil)
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], i)
	}
	sem := make(chan struct{}, *parallel)
	var wg sync.WaitGroup
	var failed error
	var mu sync.Mutex
	for _, group := range groups {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			for _, i := range group {
				p := &probes[i]
				for range formsWarmReads {
					if _, _, err := s.read(ctx, p.path, p.Query, formsAgentPrefix+"warm", p.person); err != nil {
						mu.Lock()
						failed = cmp.Or(failed, fmt.Errorf("%s %s ?%s: %w", p.Variant, targetText(p.Target), p.Query, err))
						mu.Unlock()
						return
					}
				}
				for range formsMeasuredReads {
					status, code, err := s.read(ctx, p.path, p.Query, p.UserAgent, p.person)
					if err != nil {
						mu.Lock()
						failed = cmp.Or(failed, fmt.Errorf("%s %s ?%s: %w", p.Variant, targetText(p.Target), p.Query, err))
						mu.Unlock()
						return
					}
					p.statuses = append(p.statuses, status)
					if code != "" {
						p.code = code
					}
				}
			}
		})
	}
	wg.Wait()
	if failed != nil {
		return failed
	}
	// The server writes a request's line once its answer is sent.
	time.Sleep(2 * time.Second)
	lines, err := readAccessLinesWithPrefix(*logFile, formsAgentPrefix)
	if err != nil {
		return err
	}
	result, err := chooseForms(probes, lines)
	if err != nil {
		return err
	}
	result.Misses = misses
	for _, m := range misses {
		if m.Status != m.Expected {
			result.Refused = append(result.Refused, fmt.Sprintf("%s %s: a recorded miss answered %d, not its %d", m.Variant, targetText(m.Target), m.Status, m.Expected))
		}
	}
	if err := writeJSONOut(*out, result, false); err != nil {
		return err
	}
	if err := printForms(os.Stdout, result); err != nil {
		return err
	}
	fmt.Printf("issue-reads-forms: %d targets in %s, %d choices, %d recorded-miss targets checked, %d refused\n",
		len(result.Targets), time.Since(started).Round(time.Second), len(result.Choices), len(misses), len(result.Refused))
	if len(result.Refused) > 0 {
		return fmt.Errorf("%d forms or misses refused: the run stops before the clock", len(result.Refused))
	}
	return nil
}

// checkMisses reads each target of each recorded-miss variant once and records its status.
func checkMisses(ctx context.Context, s *formsSender, w issueReadsWorkload, targets issueReadsTargets) ([]missCheck, error) {
	misses := []missCheck{}
	for _, v := range w.Variants {
		if v.HiddenQuery || v.ExpectedStatus == http.StatusOK {
			continue
		}
		for _, tw := range v.Weights {
			path, _, err := fillPath(v.Path, v.TargetKind, tw.Target, targets)
			if err != nil {
				return nil, fmt.Errorf("variant %s: target %s: %w", v.Name, targetText(tw.Target), err)
			}
			status, _, err := s.read(ctx, path, v.Query, formsAgentPrefix+"miss", v.Credential == credentialPerson)
			if err != nil {
				return nil, fmt.Errorf("variant %s: target %s: %w", v.Name, targetText(tw.Target), err)
			}
			misses = append(misses, missCheck{Variant: v.Name, Target: tw.Target, Expected: v.ExpectedStatus, Status: status})
		}
	}
	return misses, nil
}

// readAccessLinesWithPrefix is every request line of file whose user agent starts with prefix;
// another line of the log is passed over.
func readAccessLinesWithPrefix(file, prefix string) ([]accessLine, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []accessLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		text := sc.Text()
		if !strings.Contains(text, "user_agent="+prefix) {
			continue
		}
		l, err := parseAccessLine(text)
		if err != nil || !l.isRequest() {
			continue
		}
		out = append(out, l)
	}
	return out, sc.Err()
}

// printForms prints each target's times and its choice, and answers the first write that fails.
func printForms(w io.Writer, f formsFile) error {
	for _, t := range f.Targets {
		if _, err := fmt.Fprintf(w, "%s %s: chosen %q\n", t.Variant, targetText(t.Target), t.Chosen); err != nil {
			return err
		}
		for _, m := range t.Forms {
			times, _ := json.Marshal(m.TimesMs)
			refused := ""
			if m.Refused != "" {
				refused = "  REFUSED " + m.Refused
			}
			if _, err := fmt.Fprintf(w, "  %-40q median %4d ms %s%s\n", m.Query, m.MedianMs, times, refused); err != nil {
				return err
			}
		}
	}
	for _, r := range f.Refused {
		if _, err := fmt.Fprintln(w, "REFUSED "+r); err != nil {
			return err
		}
	}
	return nil
}
