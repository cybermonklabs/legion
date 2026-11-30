package run

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"

	"github.com/nektos/act/pkg/exprparser"
	"github.com/nektos/act/pkg/model"
	"github.com/rhysd/actionlint"
)

// Contexts is every value a workflow expression can read in one place of a run: GitHub's
// contexts (https://docs.github.com/en/actions/reference/workflows-and-actions/contexts), as this
// command knows them. A value it does not know is not an empty value: an expression that reads
// one is refused with an *UnknownContextError, so a condition never decides on a guess.
type Contexts struct {
	// Github is the github context, its `event` the event payload.
	Github map[string]any
	// Absent are the lower-case dotted paths under github that this event does not carry, which
	// read as null: github.event.merge_group on a pull request, say.
	Absent map[string]bool
	Env    map[string]string
	// Vars are the repository's variables; VarsRead says they were read, so a missing one is
	// unset rather than unknown.
	Vars     map[string]string
	VarsRead bool
	// Secrets names the secrets this command can hand a step. A step that reads one runs with it;
	// a secret not named here is unknown.
	Secrets map[string]string
	Inputs  map[string]any
	// NoInputs is a workflow the event itself started, which has no inputs: every input reads
	// as null.
	NoInputs bool
	Needs    map[string]Need
	Steps    map[string]StepState
	// Unread names each step id whose outputs and outcome this command did not produce, and why:
	// a step outside its scope, which it never runs.
	Unread map[string]string
	// UnreadNeeds names each needed job, by its lower-case id, whose outputs this run did not
	// produce, and why: a select-only run's jobs outside the router.
	UnreadNeeds map[string]string
	// JobStatus is job.status, and what success(), failure() and cancelled() read.
	JobStatus string
	Runner    map[string]any
	Matrix    map[string]any
	Strategy  map[string]any
	// Workspace is the directory hashFiles reads.
	Workspace string
}

// Need is one entry of the needs context.
type Need struct {
	Outputs map[string]string
	Result  string
}

// StepState is one entry of the steps context.
type StepState struct {
	Outputs             map[string]string
	Outcome, Conclusion string
}

// The job and step statuses GitHub's contexts hold.
const (
	ResultSuccess   = "success"
	ResultFailure   = "failure"
	ResultCancelled = "cancelled"
	ResultSkipped   = "skipped"
)

// UnknownContextError is an expression that reads a value this command does not know.
type UnknownContextError struct {
	Expr, Path, Reason string
}

func (e *UnknownContextError) Error() string {
	return fmt.Sprintf("UNKNOWN: %q reads %s, which %s", e.Expr, e.Path, e.Reason)
}

// Condition evaluates an `if:` as GitHub does: with or without ${{ }}, and with an implicit
// success() when it calls no status function.
func Condition(expr string, c Contexts) (bool, error) {
	if strings.TrimSpace(expr) == "" {
		expr = "success()"
	}
	v, err := evaluate(expr, c, exprparser.DefaultStatusCheckSuccess)
	if err != nil {
		return false, err
	}
	return exprparser.IsTruthy(v), nil
}

// Value evaluates one expression, the text between ${{ and }}.
func Value(expr string, c Contexts) (any, error) {
	return evaluate("${{"+expr+"}}", c, exprparser.DefaultStatusCheckNone)
}

// Interpolate replaces each ${{ expression }} of s with its value as a string.
func Interpolate(s string, c Contexts) (string, error) {
	var out strings.Builder
	for {
		start := strings.Index(s, "${{")
		if start < 0 {
			out.WriteString(s)
			return out.String(), nil
		}
		end := exprEnd(s[start+3:])
		if end < 0 {
			return "", fmt.Errorf("%q: an expression opened with ${{ is never closed", s)
		}
		out.WriteString(s[:start])
		v, err := Value(s[start+3:start+3+end], c)
		if err != nil {
			return "", err
		}
		out.WriteString(String(v))
		s = s[start+3+end+2:]
	}
}

// exprEnd is the offset of the }} that closes an expression in s, outside its string literals,
// or -1.
func exprEnd(s string) int {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\'':
			if quoted && i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			quoted = !quoted
		case !quoted && strings.HasPrefix(s[i:], "}}"):
			return i
		}
	}
	return -1
}

// String is an expression value as GitHub writes it into text: null is empty, a boolean or a
// number its literal, an object or an array its JSON.
func String(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case int:
		return strconv.Itoa(t)
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(out)
}

func evaluate(input string, c Contexts, check exprparser.DefaultStatusCheck) (any, error) {
	body := strings.TrimSpace(input)
	if strings.HasPrefix(body, "${{") && strings.HasSuffix(body, "}}") && exprEnd(body[3:]) == len(body)-5 {
		body = body[3 : len(body)-2]
	}
	node, perr := actionlint.NewExprParser().Parse(actionlint.NewExprLexer(body + "}}"))
	if perr != nil {
		return nil, fmt.Errorf("%q does not parse: %s", input, perr.Message)
	}
	if err := c.known(input, node); err != nil {
		return nil, err
	}
	env, err := c.environment()
	if err != nil {
		return nil, err
	}
	interp := exprparser.NewInterpeter(env, exprparser.Config{WorkingDir: c.Workspace, Context: "step"})
	v, err := interp.Evaluate(body, check)
	if err != nil {
		return nil, fmt.Errorf("%q: %w", input, err)
	}
	return v, nil
}

// environment is c as act's interpreter reads it.
func (c Contexts) environment() (*exprparser.EvaluationEnvironment, error) {
	var github model.GithubContext
	raw, err := json.Marshal(c.Github)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &github); err != nil {
		return nil, fmt.Errorf("the github context does not fit act's: %w", err)
	}
	steps := make(map[string]*model.StepResult, len(c.Steps))
	for id, s := range c.Steps {
		r := &model.StepResult{Outputs: s.Outputs}
		setStepStatus(r, s.Outcome, s.Conclusion)
		steps[id] = r
	}
	needs := make(map[string]exprparser.Needs, len(c.Needs))
	for id, n := range c.Needs {
		needs[id] = exprparser.Needs{Outputs: n.Outputs, Result: n.Result}
	}
	status := c.JobStatus
	if status == "" {
		status = ResultSuccess
	}
	return &exprparser.EvaluationEnvironment{
		Github:   &github,
		Env:      orEmpty(c.Env),
		Job:      &model.JobContext{Status: status},
		Steps:    steps,
		Runner:   orEmptyAny(c.Runner),
		Secrets:  orEmpty(c.Secrets),
		Vars:     orEmpty(c.Vars),
		Strategy: orEmptyAny(c.Strategy),
		Matrix:   orEmptyAny(c.Matrix),
		Needs:    needs,
		Inputs:   orEmptyAny(c.Inputs),
	}, nil
}

// setStepStatus writes a step's outcome and conclusion into act's step result, whose status type
// act does not export; success is the zero value. act's status holds no cancelled, so a step
// that did not finish reads as a failure, never a success.
func setStepStatus(r *model.StepResult, outcome, conclusion string) {
	switch outcome {
	case ResultFailure, ResultCancelled:
		r.Outcome = model.StepStatusFailure
	case ResultSkipped:
		r.Outcome = model.StepStatusSkipped
	}
	switch conclusion {
	case ResultFailure, ResultCancelled:
		r.Conclusion = model.StepStatusFailure
	case ResultSkipped:
		r.Conclusion = model.StepStatusSkipped
	}
}

func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func orEmptyAny(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// segment is one step of a property path: a name, an index, a `*`, or an index computed at run
// time.
type segment struct {
	name    string
	star    bool
	dynamic bool
}

// known refuses an expression that reads any value c does not know.
func (c Contexts) known(expr string, node actionlint.ExprNode) error {
	var walk func(n actionlint.ExprNode) error
	walk = func(n actionlint.ExprNode) error {
		switch t := n.(type) {
		case *actionlint.VariableNode, *actionlint.ObjectDerefNode, *actionlint.ArrayDerefNode, *actionlint.IndexAccessNode:
			root, path, inner := chain(n)
			for _, in := range inner {
				if err := walk(in); err != nil {
					return err
				}
			}
			if root == "" {
				return nil
			}
			return c.resolve(expr, root, path)
		case *actionlint.NotOpNode:
			return walk(t.Operand)
		case *actionlint.CompareOpNode:
			if err := walk(t.Left); err != nil {
				return err
			}
			return walk(t.Right)
		case *actionlint.LogicalOpNode:
			if err := walk(t.Left); err != nil {
				return err
			}
			return walk(t.Right)
		case *actionlint.FuncCallNode:
			for _, a := range t.Args {
				if err := walk(a); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(node)
}

// chain is the context variable a property path starts at and the path's segments, and the
// expressions inside it (computed indexes, or a receiver that is no variable) to check apart.
func chain(n actionlint.ExprNode) (string, []segment, []actionlint.ExprNode) {
	switch t := n.(type) {
	case *actionlint.VariableNode:
		return strings.ToLower(t.Name), nil, nil
	case *actionlint.ObjectDerefNode:
		root, path, inner := chain(t.Receiver)
		return root, append(path, segment{name: strings.ToLower(t.Property)}), inner
	case *actionlint.ArrayDerefNode:
		root, path, inner := chain(t.Receiver)
		return root, append(path, segment{star: true}), inner
	case *actionlint.IndexAccessNode:
		root, path, inner := chain(t.Operand)
		switch idx := t.Index.(type) {
		case *actionlint.StringNode:
			return root, append(path, segment{name: strings.ToLower(idx.Value)}), inner
		case *actionlint.IntNode:
			return root, append(path, segment{name: strconv.Itoa(idx.Value)}), inner
		}
		return root, append(path, segment{dynamic: true}), append(inner, t.Index)
	}
	return "", nil, []actionlint.ExprNode{n}
}

func dotted(root string, path []segment) string {
	parts := []string{root}
	for _, s := range path {
		switch {
		case s.star:
			parts = append(parts, "*")
		case s.dynamic:
			parts = append(parts, "[…]")
		default:
			parts = append(parts, s.name)
		}
	}
	return strings.Join(parts, ".")
}

func (c Contexts) resolve(expr, root string, path []segment) error {
	unknown := func(n int, reason string) error {
		return &UnknownContextError{Expr: expr, Path: dotted(root, path[:n]), Reason: reason}
	}
	first := func() (string, bool) {
		if len(path) == 0 || path[0].star || path[0].dynamic {
			return "", false
		}
		return path[0].name, true
	}
	name, named := first()
	switch root {
	case "github":
		return c.resolveGithub(expr, path)
	case "env", "matrix", "strategy":
		return nil
	case "vars":
		if !c.VarsRead {
			return unknown(len(path), "this command could not read the repository's variables")
		}
		return nil
	case "secrets":
		// A secret reaches a step only as its env's whole value, handed by the broker to that
		// process (job.go's script); its value is never read into an expression, which CI
		// evaluates over the value.
		if !named {
			return unknown(len(path), "names every secret, and this command holds only the ones a step of it is handed")
		}
		return unknown(1, "is a secret, whose value this command never reads into an expression: only a step's env that names it whole is handed it")
	case "inputs":
		if !named {
			return nil
		}
		if _, ok := lookupFoldAny(c.Inputs, name); !ok && !c.NoInputs {
			return unknown(1, "is no input this workflow or action declares")
		}
		return nil
	case "needs":
		if !named {
			return nil
		}
		if _, ok := lookupFoldNeed(c.Needs, name); !ok {
			return unknown(1, "names a job this one does not need, or one this command did not run")
		}
		if why, ok := c.UnreadNeeds[strings.ToLower(name)]; ok && len(path) > 1 && path[1].name == "outputs" {
			return unknown(2, "is a job "+why)
		}
		return nil
	case "steps":
		if !named {
			return nil
		}
		for id, why := range c.Unread {
			if strings.EqualFold(id, name) {
				return unknown(1, "is a step this command does not run ("+why+")")
			}
		}
		return nil
	case "job":
		if named && name == "status" {
			return nil
		}
		return unknown(min(len(path), 1), "this command does not hold: it runs no service or job container and posts no check run")
	case "runner":
		if !named {
			return nil
		}
		if _, ok := lookupFoldAny(c.Runner, name); !ok {
			return unknown(1, "is no runner value this command sets")
		}
		return nil
	}
	return unknown(0, "is no context this command knows")
}

// resolveGithub walks path through the github context: a value it holds, a path this event
// does not carry (null), or an unknown.
func (c Contexts) resolveGithub(expr string, path []segment) error {
	var walk func(v any, i int) error
	walk = func(v any, i int) error {
		if i == len(path) {
			return nil
		}
		at := dotted("github", path[:i+1])
		if c.Absent[at] {
			return nil
		}
		s := path[i]
		if s.dynamic {
			return nil
		}
		switch t := v.(type) {
		case map[string]any:
			if s.star {
				for _, e := range t {
					if err := walk(e, i+1); err != nil {
						return err
					}
				}
				return nil
			}
			next, ok := lookupFoldAny(t, s.name)
			if !ok {
				return &UnknownContextError{Expr: expr, Path: at, Reason: "is no field of the github context or the event payload this command builds"}
			}
			return walk(next, i+1)
		case []any:
			if s.star {
				for _, e := range t {
					if err := walk(e, i+1); err != nil {
						return err
					}
				}
				return nil
			}
			n, err := strconv.Atoi(s.name)
			if err != nil || n < 0 || n >= len(t) {
				return nil
			}
			return walk(t[n], i+1)
		case nil:
			return nil
		}
		return &UnknownContextError{Expr: expr, Path: at, Reason: "reads into a value that has no fields"}
	}
	return walk(c.Github, 0)
}

func lookupFold(m map[string]string, key string) (string, bool) {
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return "", false
}

func lookupFoldAny(m map[string]any, key string) (any, bool) {
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return nil, false
}

func lookupFoldNeed(m map[string]Need, key string) (Need, bool) {
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return Need{}, false
}

// Clone is c with its maps copied, so a job or a step can add to its own view.
func (c Contexts) Clone() Contexts {
	c.Env = maps.Clone(c.Env)
	c.Inputs = maps.Clone(c.Inputs)
	c.Needs = maps.Clone(c.Needs)
	c.Steps = maps.Clone(c.Steps)
	c.Unread = maps.Clone(c.Unread)
	c.UnreadNeeds = maps.Clone(c.UnreadNeeds)
	c.Matrix = maps.Clone(c.Matrix)
	c.Strategy = maps.Clone(c.Strategy)
	return c
}
