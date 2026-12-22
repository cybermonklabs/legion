package main

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
	actionlint "github.com/sjawhar/legion/tools/bazelci/internal/actionlintexpr"
)

// advisorySteps are the steps of the jobs ci-ok needs that set continue-on-error although no
// later step fails the job on their outcome: their failure decides nothing, so each prints as
// REVIEW. Each names its workflow, job and step (a step with no name by its id). An entry that
// names no such step of a job that ci-ok reaches fails, so a stale entry shows.
var advisorySteps = []struct{ workflow, job, step, reason string }{
	{"ci.yaml", "pr-title", "Fetch HEAD's and main's history, without their files", "on a pull request a failed history fetch loses the quality report alone, which decides nothing"},
	{"ci.yaml", "pr-title", "Find the commit the quality report measures the change against", qualityReport},
	{"ci.yaml", "pr-title", "setup-go", qualityReport},
	{"ci.yaml", "pr-title", "Restore the quality report's native Go cache", qualityReport},
	{"ci.yaml", "pr-title", "Setup Bun", qualityReport},
	{"ci.yaml", "pr-title", "Install the dependencies the quality report's tools read", qualityReport},
	{"ci.yaml", "pr-title", "Start the quality report on the base and the head", qualityReport},
	{"ci.yaml", "pr-title", "Wait for the quality report and judge it", qualityReport},
	{"ci.yaml", "pr-title", "Record the run, attempt and head the quality report is of", qualityReport},
	{"ci.yaml", "pr-title", "Keep the quality report for its publisher", qualityReport},
	{"ci.yaml", "targets", "Warn about added changelog fragments", "a warning about added changelog fragments, which decides nothing"},
	{"ci.yaml", "test-arm64", "Keep this leg's evidence", legEvidence},
	{"ci.yaml", "test-x86_64", "Keep this leg's evidence", legEvidence},
	{"ci-job-daily-report.yaml", "daily-report", "Download every leg's evidence", "the daily report names a leg whose evidence is missing, so a failed download fails nothing"},
}

const (
	qualityReport = "a step of the quality report, which decides nothing: quality-report-post.yaml posts its check, which no ruleset requires"
	legEvidence   = "the leg's evidence upload, whose one reader warns and fails nothing"
)

// continueOnErrorReads reads continue-on-error in the jobs that ci-ok needs and in the workflows
// they call. A job-level one fails, since ci-ok would read the job's failure as a success. A
// step's passes where a later step of its job fails the job on its outcome, prints as REVIEW
// where an advisorySteps entry names it, and fails otherwise. An entry fails where its job is
// none that the read reaches, and where that job holds no such step.
func continueOnErrorReads(g *ciruns.Graph) []traced {
	ciOK := ciruns.Map(ciruns.Map(g.Doc(ciYAML)["jobs"])["ci-ok"])
	if ciOK == nil {
		return nil
	}
	var out []traced
	matched := map[int]bool{}
	reached := map[string]string{}
	needed := needsOf(ciOK)
	sort.Strings(needed)
	walkJobs(g, needed, func(cl call, id string, job map[string]any, where string) (scope, bool) {
		if v := job["continue-on-error"]; setsContinueOnError(v) {
			out = append(out, traced{"FAIL", where, "continue-on-error: " + ciruns.Str(v), "ci-ok needs this job, and continue-on-error passes its failure"})
		}
		if calledFile(job) != "" {
			return scope{}, true
		}
		file := path.Base(cl.file)
		reached[file+"\x00"+id] = where
		steps := ciruns.List(job["steps"])
		for i, s := range steps {
			step := ciruns.Map(s)
			v := step["continue-on-error"]
			if !setsContinueOnError(v) {
				continue
			}
			name := stepName(step, i)
			t := traced{place: where + "/" + name, text: "continue-on-error: " + ciruns.Str(v)}
			if reader := failingReader(steps[i+1:], i+1, ciruns.Str(step["id"])); reader != "" {
				t.tag, t.reason = "PASS", "the later step "+reader+" fails the job on its outcome"
			} else if k := advisoryEntry(file, id, name); k >= 0 {
				matched[k] = true
				t.tag, t.reason = "REVIEW", "advisory: "+advisorySteps[k].reason
			} else {
				t.tag, t.reason = "FAIL", "no later step fails the job on its outcome, and no advisorySteps entry names it"
			}
			out = append(out, t)
		}
		return scope{}, false
	})
	unreached := map[string]bool{}
	for k, e := range advisorySteps {
		job := e.workflow + "\x00" + e.job
		where, ok := reached[job]
		switch {
		case !ok && !unreached[job]:
			unreached[job] = true
			out = append(out, traced{"FAIL", e.workflow + ":" + e.job, "-", "advisorySteps entries name steps of this job, and ci-ok does not reach it"})
		case ok && !matched[k]:
			out = append(out, traced{"FAIL", where + "/" + e.step, "-", "an advisorySteps entry names this step, and no step of the job by that name sets continue-on-error"})
		}
	}
	return out
}

// setsContinueOnError says whether a continue-on-error value can be true: true, or an expression.
func setsContinueOnError(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != "" && x != "false"
	}
	return false
}

func advisoryEntry(workflow, job, step string) int {
	for k, e := range advisorySteps {
		if e.workflow == workflow && e.job == job && e.step == step {
			return k
		}
	}
	return -1
}

// failingReader names the first of later, which start at step index from, that fails the job
// exactly where the step whose id is id fails under continue-on-error: it runs once that step has
// failed, and exits with a literal status other than 0 where that step's outcome is failure and
// not where it is success, by its if: or by a shell test around the exit.
func failingReader(later []any, from int, id string) string {
	if id == "" {
		return ""
	}
	for j, s := range later {
		if step := ciruns.Map(s); failsOnOutcome(step, id) {
			return stepName(step, from+j)
		}
	}
	return ""
}

// outcomeMark stands in a run's text for the outcome that failsOnOutcome puts in.
const outcomeMark = "__OUTCOME__"

func failsOnOutcome(step map[string]any, id string) bool {
	raw := "success()"
	if v, has := step["if"]; has {
		raw = condition(v)
	}
	n, err := parseExpr(raw)
	if err != nil {
		return false
	}
	runs := func(outcome string) int { return eval(afterStep(n, id, outcome), "", nil).truth }
	if runs("failure") != 1 {
		return false
	}
	outcome := regexp.MustCompile(`(?i)^steps\.` + regexp.QuoteMeta(id) + `\.outcome$`)
	src := someExpr.ReplaceAllStringFunc(ciruns.Str(step["run"]), func(e string) string {
		if outcome.MatchString(someExpr.FindStringSubmatch(e)[1]) {
			return outcomeMark
		}
		return ciruns.Hole
	})
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(src), "")
	if err != nil {
		return false
	}
	if runs("success") == 0 {
		// The step runs only where the outcome is failure, so an exit of its own fails the job.
		return exits(file.Stmts)
	}
	vars := map[string]bool{}
	for k, v := range ciruns.Map(step["env"]) {
		if m := wholeExpr.FindStringSubmatch(ciruns.Str(v)); m != nil && outcome.MatchString(m[1]) {
			vars[k] = true
		}
	}
	return guardedExit(file.Stmts, vars)
}

// guardedExit says whether a list of statements holds, at its own level or in a { } group there,
// an if or an && or || list whose test of the outcome runs an exit with a literal status other
// than 0 where the outcome is failure and not where it is success. A test nested in another
// construct is not read: what guards that construct can keep the exit from running.
func guardedExit(stmts []*syntax.Stmt, vars map[string]bool) bool {
	for _, st := range stmts {
		switch x := st.Cmd.(type) {
		case *syntax.Block:
			if guardedExit(x.Stmts, vars) {
				return true
			}
		case *syntax.IfClause:
			onFailure, okF := testTruth(x.Cond, vars, "failure")
			onSuccess, okS := testTruth(x.Cond, vars, "success")
			if !okF || !okS || onFailure == onSuccess {
				continue
			}
			if onFailure && exits(x.Then) || !onFailure && x.Else != nil && len(x.Else.Cond) == 0 && exits(x.Else.Then) {
				return true
			}
		case *syntax.BinaryCmd:
			if x.Op != syntax.AndStmt && x.Op != syntax.OrStmt {
				continue
			}
			onFailure, okF := testTruth([]*syntax.Stmt{x.X}, vars, "failure")
			onSuccess, okS := testTruth([]*syntax.Stmt{x.X}, vars, "success")
			// && runs its right side where its left is true, || where its left is false.
			if okF && okS && onFailure != onSuccess && onFailure == (x.Op == syntax.AndStmt) && exits([]*syntax.Stmt{x.Y}) {
				return true
			}
		}
	}
	return false
}

// afterStep is n as it reads once the step whose id is id has ended with outcome under
// continue-on-error: that step's outcome is outcome and its conclusion success, and the job's
// status is still success.
func afterStep(n actionlint.ExprNode, id, outcome string) actionlint.ExprNode {
	if root, props, ok := chain(n); ok && root == "steps" && len(props) == 2 && strings.EqualFold(props[0], id) {
		switch strings.ToLower(props[1]) {
		case "outcome":
			return &actionlint.StringNode{Value: outcome}
		case "conclusion":
			return &actionlint.StringNode{Value: "success"}
		}
	}
	switch x := n.(type) {
	case *actionlint.FuncCallNode:
		switch strings.ToLower(x.Callee) {
		case "success":
			return &actionlint.BoolNode{Value: true}
		case "failure", "cancelled":
			return &actionlint.BoolNode{Value: false}
		}
		args := make([]actionlint.ExprNode, len(x.Args))
		for i, a := range x.Args {
			args[i] = afterStep(a, id, outcome)
		}
		return &actionlint.FuncCallNode{Callee: x.Callee, Args: args}
	case *actionlint.NotOpNode:
		return &actionlint.NotOpNode{Operand: afterStep(x.Operand, id, outcome)}
	case *actionlint.CompareOpNode:
		return &actionlint.CompareOpNode{Kind: x.Kind, Left: afterStep(x.Left, id, outcome), Right: afterStep(x.Right, id, outcome)}
	case *actionlint.LogicalOpNode:
		return &actionlint.LogicalOpNode{Kind: x.Kind, Left: afterStep(x.Left, id, outcome), Right: afterStep(x.Right, id, outcome)}
	}
	return n
}

// exits says whether a list of statements holds, at its own level or in a { } group there, an
// exit with a literal status other than 0.
func exits(stmts []*syntax.Stmt) bool {
	for _, st := range stmts {
		switch x := st.Cmd.(type) {
		case *syntax.CallExpr:
			if len(x.Args) == 2 && x.Args[0].Lit() == "exit" {
				if code, err := strconv.Atoi(x.Args[1].Lit()); err == nil && code != 0 {
					return true
				}
			}
		case *syntax.Block:
			if exits(x.Stmts) {
				return true
			}
		}
	}
	return false
}

// testTruth reads a condition of one test, [ a op b ], test a op b or [[ a op b ]] with op =, ==
// or !=, with the outcome put in for the step's outcome; ok is false for any other condition and
// for a word it cannot read.
func testTruth(stmts []*syntax.Stmt, vars map[string]bool, outcome string) (truth, ok bool) {
	if len(stmts) != 1 {
		return false, false
	}
	st := stmts[0]
	var x, op, y *syntax.Word
	opText := ""
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		args := c.Args
		switch {
		case len(args) == 5 && args[0].Lit() == "[" && args[4].Lit() == "]":
			x, op, y = args[1], args[2], args[3]
		case len(args) == 4 && args[0].Lit() == "test":
			x, op, y = args[1], args[2], args[3]
		default:
			return false, false
		}
		opText = op.Lit()
	case *syntax.TestClause:
		b, isBinary := c.X.(*syntax.BinaryTest)
		if !isBinary {
			return false, false
		}
		var isWord bool
		if x, isWord = b.X.(*syntax.Word); !isWord {
			return false, false
		}
		if y, isWord = b.Y.(*syntax.Word); !isWord {
			return false, false
		}
		switch b.Op {
		case syntax.TsMatchShort:
			opText = "="
		case syntax.TsMatch:
			opText = "=="
		case syntax.TsNoMatch:
			opText = "!="
		}
	default:
		return false, false
	}
	a, okA := testWord(x, vars, outcome)
	b, okB := testWord(y, vars, outcome)
	if !okA || !okB {
		return false, false
	}
	switch opText {
	case "=", "==":
		truth = a == b
	case "!=":
		truth = a != b
	default:
		return false, false
	}
	return truth != st.Negated, true
}

// testWord reads a test's word, with the outcome put in for the step's outcome, whether the run's
// text holds it or a variable whose env value is it; ok is false where the word holds anything
// else that is not fixed.
func testWord(w *syntax.Word, vars map[string]bool, outcome string) (string, bool) {
	var b strings.Builder
	var part func(p syntax.WordPart) bool
	part = func(p syntax.WordPart) bool {
		switch x := p.(type) {
		case *syntax.Lit:
			b.WriteString(x.Value)
		case *syntax.SglQuoted:
			b.WriteString(x.Value)
		case *syntax.DblQuoted:
			for _, q := range x.Parts {
				if !part(q) {
					return false
				}
			}
		case *syntax.ParamExp:
			if x.Param == nil || !vars[x.Param.Value] || x.Exp != nil || x.Index != nil || x.Repl != nil || x.Slice != nil || x.Length || x.Excl {
				return false
			}
			b.WriteString(outcomeMark)
		default:
			return false
		}
		return true
	}
	for _, p := range w.Parts {
		if !part(p) {
			return "", false
		}
	}
	text := b.String()
	if strings.Contains(text, ciruns.Hole) {
		return "", false
	}
	return strings.ReplaceAll(text, outcomeMark, outcome), true
}
