package prompts

// c-stalled-work of INFRA-6331's Verification v112, run at the candidate head.
//
// Run: "At the candidate head, compose the prompts of the root architect, child architect, planner,
// implementer, tester, and reviewer as the daemon does. Include both reviewer text variants. Read
// each composed prompt for the three-round repair procedure. Trace the procedure in each prompt to
// the single paragraph in packages/daemon/internal/prompts/roles/pod.md. Use no daemon setting or
// notice to supply the rule."
//
// Threshold, one clause per reading below: every tested prompt receives the same repair procedure
// from pod.md (same-procedure); a tester fail and a reviewer request for changes each count when
// they return work (count-both); after the third return, no fourth round starts (no-fourth-round);
// the planner, tester and reviewer find the cause on Envoy (diagnose); the architect takes the
// planner's place if there is no planner step (architect-substitutes); they write one repair plan
// that answers every finding (one-plan); the implementer, tester and reviewer resolve findings
// together on Envoy in one pass (joint-pass); the pass ends with the tester's pass, the reviewer's
// approval and passing required checks at the same head (same-head).
//
// Scratch test: the check driver copies it into packages/daemon/internal/prompts of the checkout
// under test. TestInfra6331StalledWorkControls proves the reading can fail (both negative
// controls); TestInfra6331StalledWork is the check itself and passes or fails as observed.

import (
	"bytes"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const infra6331RepairHeading = "#### Three rounds, then a step back"

type infra6331Prompt struct {
	name   string
	role   claim.Role
	isRoot bool
	review Review
}

var infra6331Prompts = []infra6331Prompt{
	{"root architect", claim.RoleArchitect, true, ReviewApprove},
	{"child architect", claim.RoleArchitect, false, ReviewApprove},
	{"planner", claim.RolePlanner, false, ReviewApprove},
	{"implementer", claim.RoleImplementer, false, ReviewApprove},
	{"tester", claim.RoleTester, false, ReviewApprove},
	{"reviewer approve", claim.RoleReviewer, false, ReviewApprove},
	{"reviewer comment", claim.RoleReviewer, false, ReviewComment},
}

var infra6331Clauses = []string{
	"same-procedure", "count-both", "no-fourth-round", "diagnose", "architect-substitutes", "one-plan", "joint-pass", "same-head",
}

func infra6331Source(t *testing.T) map[string][]byte {
	t.Helper()
	source := map[string][]byte{}
	if err := eachPart(func(name string, body []byte) error {
		source[name] = bytes.Clone(body)
		return nil
	}); err != nil {
		t.Fatalf("read the embedded parts: %v", err)
	}
	return source
}

// infra6331Section returns the repair section of text: its heading line through the line before
// the next heading, and where it starts; "" and -1 when the heading is absent.
func infra6331Section(text string) (string, int) {
	at := strings.Index(text, infra6331RepairHeading+"\n")
	if at < 0 {
		return "", -1
	}
	rest := text[at+len(infra6331RepairHeading)+1:]
	end := len(rest)
	if m := regexp.MustCompile(`(?m)^#{1,6} `).FindStringIndex(rest); m != nil {
		end = m[0]
	}
	return text[at : at+len(infra6331RepairHeading)+1+end], at
}

var infra6331Space = regexp.MustCompile(`\s+`)

func infra6331Sentences(section string) []string {
	flat := infra6331Space.ReplaceAllString(section, " ")
	return regexp.MustCompile(`\.\s+`).Split(flat, -1)
}

func infra6331Any(sentences []string, all ...string) bool {
	for _, s := range sentences {
		ok := true
		for _, want := range all {
			if !strings.Contains(s, want) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// infra6331Read reads one composed prompt against pod.md's paragraph and returns the failed
// clauses.
func infra6331Read(composed string, podSection string, podStart, podEnd int) []string {
	var failed []string
	section, at := infra6331Section(composed)
	sentences := infra6331Sentences(section)
	flat := infra6331Space.ReplaceAllString(section, " ")
	// same-procedure: one repair section, byte-identical to pod.md's paragraph, inside the span the
	// pod.md part takes in the composed prompt.
	if section == "" || section != podSection || strings.Count(composed, infra6331RepairHeading) != 1 || at < podStart || at >= podEnd {
		failed = append(failed, "same-procedure")
	}
	// count-both: the counting sentence counts a tester failure and a reviewer request for changes.
	if !infra6331Any(sentences, "Count", "tester fail", "reviewer request for changes") {
		failed = append(failed, "count-both")
	}
	// no-fourth-round: after the third return no fourth round starts, and no sentence lifts the limit.
	if !(infra6331Any(sentences, "third return", "no fourth round") && !strings.Contains(flat, "no limit on further")) {
		failed = append(failed, "no-fourth-round")
	}
	if !infra6331Any(sentences, "planner, tester and reviewer", "find the cause on Envoy") {
		failed = append(failed, "diagnose")
	}
	if !(infra6331Any(sentences, "architect fills in", "no planner") || infra6331Any(sentences, "architect takes the planner")) {
		failed = append(failed, "architect-substitutes")
	}
	if !infra6331Any(sentences, "one repair plan", "every finding") {
		failed = append(failed, "one-plan")
	}
	if !infra6331Any(sentences, "implementer, tester and reviewer", "together on Envoy in one pass") {
		failed = append(failed, "joint-pass")
	}
	if !infra6331Any(sentences, "The pass ends", "same commit", "tester's pass", "reviewer's approval", "passing required checks") {
		failed = append(failed, "same-head")
	}
	return failed
}

// infra6331ReadAll composes the tested prompts from source (substitute, when given, replaces the
// named prompt with the prompt of the same role composed from the substitute source) and reads each.
func infra6331ReadAll(t *testing.T, label string, source map[string][]byte, substitute map[string]map[string][]byte) map[string][]string {
	t.Helper()
	results := map[string][]string{}
	for _, p := range infra6331Prompts {
		// The paragraph as the deployment keeps pod.md (marker lines resolved) in the tested source.
		podSection, _ := infra6331Section(string(keepLines(source[podPart], Options{Review: p.review}.lines())))
		src := source
		if sub, ok := substitute[p.name]; ok {
			src = sub
		}
		c, err := newComposer(t.TempDir(), src, Options{Review: p.review})
		if err != nil {
			t.Fatalf("%s: compose from source: %v", label, err)
		}
		parts, err := c.Compose(p.role, p.isRoot)
		if err != nil {
			t.Fatalf("%s: Compose(%s): %v", label, p.name, err)
		}
		body, err := os.ReadFile(parts.RolePromptPaths[0])
		if err != nil {
			t.Fatalf("%s: read %s: %v", label, p.name, err)
		}
		// The span of pod.md in the composed prompt: parts are joined whole with "\n".
		names := composeParts(p.role, p.isRoot)
		start := 0
		var podStart, podEnd int
		for _, name := range names {
			part := keepLines(src[name], Options{Review: p.review}.lines())
			if name == podPart {
				podStart, podEnd = start, start+len(part)
			}
			start += len(part) + 1
		}
		failed := infra6331Read(string(body), podSection, podStart, podEnd)
		section, _ := infra6331Section(string(body))
		t.Logf("%s %s: parts %s, repair bytes %d, failed clauses %v", label, p.name, strings.Join(names, " + "), len(section), failed)
		results[p.name] = failed
	}
	return results
}

func TestInfra6331StalledWork(t *testing.T) {
	source := infra6331Source(t)
	podSection, _ := infra6331Section(string(source[podPart]))
	if podSection == "" {
		t.Fatalf("pod.md holds no %q paragraph", infra6331RepairHeading)
	}
	t.Logf("the repair paragraph in roles/pod.md (%d bytes):\n%s", len(podSection), podSection)
	// Trace: the paragraph's text is in pod.md alone; every other part that names the procedure
	// names pod.md's section.
	for _, name := range slices.Sorted(maps.Keys(source)) {
		body := string(source[name])
		if name != podPart && strings.Contains(body, strings.TrimSpace(strings.SplitN(podSection, "\n", 4)[2])) {
			t.Errorf("FAIL same-procedure: roles/%s repeats the first step of pod.md's repair paragraph", name)
		}
		for i, line := range strings.Split(body, "\n") {
			if strings.Contains(line, "Three rounds, then a step back") || strings.Contains(line, "third return") ||
				strings.Contains(strings.ToLower(line), "after three") || strings.Contains(strings.ToLower(line), "round three") {
				t.Logf("reference roles/%s:%d: %s", name, i+1, line)
			}
		}
	}
	results := infra6331ReadAll(t, "candidate", source, nil)
	perClause := map[string][]string{}
	for _, p := range infra6331Prompts {
		for _, clause := range results[p.name] {
			perClause[clause] = append(perClause[clause], p.name)
		}
	}
	for _, clause := range infra6331Clauses {
		if who := perClause[clause]; len(who) > 0 {
			t.Errorf("FAIL %s: %d of %d prompts: %s", clause, len(who), len(infra6331Prompts), strings.Join(who, ", "))
		} else {
			t.Logf("ok %s: all %d prompts", clause, len(infra6331Prompts))
		}
	}
}

func TestInfra6331StalledWorkControls(t *testing.T) {
	source := infra6331Source(t)
	podBody := string(source[podPart])
	podSection, _ := infra6331Section(podBody)
	if podSection == "" {
		t.Fatalf("pod.md holds no %q paragraph", infra6331RepairHeading)
	}
	candidate := infra6331ReadAll(t, "candidate", source, nil)

	// Control 1: a scratch pod.md without the repair paragraph; only the tester is composed from it
	// and substituted. Only the tester's reading changes, and it fails every clause.
	without := maps.Clone(source)
	without[podPart] = []byte(strings.Replace(podBody, podSection, "", 1))
	first := infra6331ReadAll(t, "control-1 remove and substitute only the tester", source, map[string]map[string][]byte{"tester": without})
	for _, p := range infra6331Prompts {
		if p.name == "tester" {
			if len(first[p.name]) != len(infra6331Clauses) {
				t.Errorf("control 1: the substituted tester failed %v, not every clause", first[p.name])
			}
			continue
		}
		if !slices.Equal(first[p.name], candidate[p.name]) {
			t.Errorf("control 1: %s changed from %v to %v", p.name, candidate[p.name], first[p.name])
		}
	}

	// Control 2: the shared paragraph counts only reviewer returns and leaves the reviewer out of
	// writing the repair plan; every tested role is composed from that copy. Each prompt fails
	// count-both and diagnose.
	wrong := podSection
	for _, edit := range [][2]string{
		{"a tester failure, a reviewer request for changes, or a CI fix that commits a change", "a reviewer request for changes"},
		{"Count each pull-request return for a tester failure or reviewer request for changes once", "Count each pull-request return for a reviewer request for changes once"},
		{"The planner, tester and reviewer use", "The planner and tester use"},
	} {
		wrong = strings.Replace(wrong, edit[0], edit[1], 1)
	}
	if wrong == podSection {
		t.Fatalf("control 2: no edit applied to the paragraph")
	}
	changed := maps.Clone(source)
	changed[podPart] = []byte(strings.Replace(podBody, podSection, wrong, 1))
	second := infra6331ReadAll(t, "control-2 count only reviewer returns and leave the reviewer out", changed, nil)
	for _, p := range infra6331Prompts {
		if !slices.Contains(second[p.name], "count-both") || !slices.Contains(second[p.name], "diagnose") {
			t.Errorf("control 2: %s failed %v; the wrong count and the missing reviewer must each fail", p.name, second[p.name])
		}
	}
}
