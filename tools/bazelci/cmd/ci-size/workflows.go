package main

import (
	"encoding/json"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
	actionlint "github.com/sjawhar/legion/tools/bazelci/internal/actionlintexpr"
)

// The workflows' events and the values of their expressions, which the job count and the
// condition trace read.

const ciYAML = ".github/workflows/ci.yaml"

// val is an expression's value where the text fixes it; truth is its truthiness, which an
// unknown value can still fix (1 true, 0 false, -1 unknown). nonEmpty marks an unknown string
// that is not "".
type val struct {
	known    bool
	v        any
	truth    int
	nonEmpty bool
}

func known(v any) val { return val{known: true, v: v, truth: truthy(v)} }

var unknown = val{truth: -1}

// someString is a string input of a dispatch that holds some text other than "", which the files
// do not fix.
type someString struct{}

func truthy(v any) int {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		if x == 0 || math.IsNaN(x) {
			return 0
		}
	case string:
		if x == "" {
			return 0
		}
	}
	return 1
}

func number(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case string:
		if strings.TrimSpace(x) == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f
		}
	}
	return math.NaN()
}

func equal(a, b any) bool {
	sa, aok := a.(string)
	sb, bok := b.(string)
	if aok && bok {
		return strings.EqualFold(sa, sb)
	}
	ba, aok := a.(bool)
	bb, bok := b.(bool)
	if aok && bok {
		return ba == bb
	}
	if a == nil && b == nil {
		return true
	}
	return number(a) == number(b)
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// refKey holds a dispatch's ref among its inputs; no input's name holds a dot.
const refKey = "github.ref"

// eval reads an expression for one event and one combination of a dispatch's inputs and ref.
func eval(n actionlint.ExprNode, event string, inputs map[string]any) val {
	if root, props, ok := chain(n); ok && root != "" {
		switch {
		case root == "github" && len(props) == 1 && props[0] == "event_name":
			return known(event)
		case root == "github" && len(props) == 1 && (props[0] == "ref" || props[0] == "ref_name"):
			ref, has := inputs[refKey].(string)
			if event != "workflow_dispatch" || !has {
				return unknown
			}
			if props[0] == "ref_name" {
				return known(strings.TrimPrefix(ref, "refs/heads/"))
			}
			return known(ref)
		case root == "inputs" && len(props) == 1, root == "github" && len(props) == 3 && props[0] == "event" && props[1] == "inputs":
			name := props[len(props)-1]
			if event != "workflow_dispatch" {
				return known(nil)
			}
			if v, ok := inputs[name]; ok {
				if _, some := v.(someString); some {
					return val{truth: 1, nonEmpty: true}
				}
				if root == "github" {
					return known(str(v))
				}
				return known(v)
			}
			return unknown
		case root == "github" || root == "inputs" || root == "needs" || root == "steps" || root == "env" || root == "matrix" || root == "vars" || root == "secrets" || root == "job" || root == "runner" || root == "strategy":
			return unknown
		}
	}
	switch x := n.(type) {
	case *actionlint.NullNode:
		return known(nil)
	case *actionlint.BoolNode:
		return known(x.Value)
	case *actionlint.IntNode:
		return known(float64(x.Value))
	case *actionlint.FloatNode:
		return known(x.Value)
	case *actionlint.StringNode:
		return known(x.Value)
	case *actionlint.NotOpNode:
		v := eval(x.Operand, event, inputs)
		if v.truth < 0 {
			return unknown
		}
		return known(v.truth == 0)
	case *actionlint.LogicalOpNode:
		l := eval(x.Left, event, inputs)
		and := x.Kind == actionlint.LogicalOpNodeKindAnd
		switch {
		case and && l.truth == 0, !and && l.truth == 1:
			return l
		case l.truth >= 0:
			return eval(x.Right, event, inputs)
		}
		r := eval(x.Right, event, inputs)
		if and && r.truth == 0 || !and && r.truth == 1 {
			return val{truth: r.truth}
		}
		return unknown
	case *actionlint.CompareOpNode:
		l, r := eval(x.Left, event, inputs), eval(x.Right, event, inputs)
		if (x.Kind == actionlint.CompareOpNodeKindEq || x.Kind == actionlint.CompareOpNodeKindNotEq) &&
			(l.nonEmpty && r.known && r.v == "" || r.nonEmpty && l.known && l.v == "") {
			return known(x.Kind == actionlint.CompareOpNodeKindNotEq)
		}
		if !l.known || !r.known {
			return unknown
		}
		switch x.Kind {
		case actionlint.CompareOpNodeKindEq:
			return known(equal(l.v, r.v))
		case actionlint.CompareOpNodeKindNotEq:
			return known(!equal(l.v, r.v))
		case actionlint.CompareOpNodeKindLess:
			return known(number(l.v) < number(r.v))
		case actionlint.CompareOpNodeKindLessEq:
			return known(number(l.v) <= number(r.v))
		case actionlint.CompareOpNodeKindGreater:
			return known(number(l.v) > number(r.v))
		case actionlint.CompareOpNodeKindGreaterEq:
			return known(number(l.v) >= number(r.v))
		}
	case *actionlint.IndexAccessNode:
		o, i := eval(x.Operand, event, inputs), eval(x.Index, event, inputs)
		if !o.known || !i.known {
			return unknown
		}
		switch c := o.v.(type) {
		case map[string]any:
			for k, v := range c {
				if strings.EqualFold(k, str(i.v)) {
					return known(v)
				}
			}
			return known(nil)
		case []any:
			if k := int(number(i.v)); k >= 0 && k < len(c) {
				return known(c[k])
			}
			return known(nil)
		}
	case *actionlint.ObjectDerefNode:
		o := eval(x.Receiver, event, inputs)
		if !o.known {
			return unknown
		}
		if c, ok := o.v.(map[string]any); ok {
			for k, v := range c {
				if strings.EqualFold(k, x.Property) {
					return known(v)
				}
			}
		}
		return known(nil)
	case *actionlint.FuncCallNode:
		args := make([]val, len(x.Args))
		all := true
		for i, a := range x.Args {
			args[i] = eval(a, event, inputs)
			all = all && args[i].known
		}
		name := strings.ToLower(x.Callee)
		if name == "always" {
			return known(true)
		}
		if !all {
			return unknown
		}
		switch name {
		case "fromjson":
			if len(args) == 1 {
				var v any
				if json.Unmarshal([]byte(str(args[0].v)), &v) == nil {
					return known(v)
				}
			}
		case "tojson":
			if len(args) == 1 {
				return known(str(args[0].v))
			}
		case "contains":
			if len(args) == 2 {
				if list, ok := args[0].v.([]any); ok {
					for _, e := range list {
						if equal(e, args[1].v) {
							return known(true)
						}
					}
					return known(false)
				}
				return known(strings.Contains(strings.ToLower(str(args[0].v)), strings.ToLower(str(args[1].v))))
			}
		case "startswith":
			if len(args) == 2 {
				return known(strings.HasPrefix(strings.ToLower(str(args[0].v)), strings.ToLower(str(args[1].v))))
			}
		case "endswith":
			if len(args) == 2 {
				return known(strings.HasSuffix(strings.ToLower(str(args[0].v)), strings.ToLower(str(args[1].v))))
			}
		case "format":
			if len(args) >= 1 {
				out := str(args[0].v)
				for i, a := range args[1:] {
					out = strings.ReplaceAll(out, "{"+strconv.Itoa(i)+"}", str(a.v))
				}
				return known(out)
			}
		}
	}
	return unknown
}

// eventsOf gives ci.yaml's events, in its on:'s order.
func eventsOf(g *ciruns.Graph) []string {
	if !g.Tracked[ciYAML] {
		return nil
	}
	return g.Events(ciYAML)
}

// call is a job's call of a reusable workflow: the workflow; each input it reads, as the
// expression the calling job passes or else the input's declared default; and each passed input's
// reads of a matrix value whose expression the trace does not follow. ci.yaml's call has no
// inputs: it reads the event's.
type call struct {
	file     string
	inputs   map[string]string
	untraced map[string][]string
}

// calledFile is the workflow of the tree that job calls, or "".
func calledFile(job map[string]any) string {
	u := ciruns.Str(job["uses"])
	if !strings.HasPrefix(u, "./.github/workflows/") {
		return ""
	}
	return strings.SplitN(u[2:], "@", 2)[0]
}

// callOf reads the call that job makes, each passed input traced in scope sc; ok is false where
// job calls no workflow of the tree.
func callOf(g *ciruns.Graph, job map[string]any, sc scope) (cl call, ok bool) {
	cl.file = calledFile(job)
	if cl.file == "" {
		return call{}, false
	}
	cl.inputs, cl.untraced = map[string]string{}, map[string][]string{}
	for k, v := range ciruns.Map(ciruns.Map(ciruns.Map(g.Doc(cl.file)["on"])["workflow_call"])["inputs"]) {
		cl.inputs[strings.ToLower(k)] = bare(ciruns.Map(v)["default"])
	}
	for k, v := range ciruns.Map(job["with"]) {
		k = strings.ToLower(k)
		n, ps, err := sc.trace(bare(v))
		if err != nil {
			cl.inputs[k] = bare(v)
			continue
		}
		cl.inputs[k] = exprString(n)
		cl.untraced[k] = dedupe(ps.untraced)
	}
	return cl, true
}

// walkJobs visits the jobs ids of ci.yaml, then every job of each workflow of the tree that a
// visited job calls, once for each call. A job's place is its workflow's name and its id, after
// its caller's place and a > in a called workflow. visit gives the scope in which a job's call
// reads what it passes, and whether to follow that call; no workflow is followed into itself.
func walkJobs(g *ciruns.Graph, ids []string, visit func(cl call, id string, job map[string]any, where string) (scope, bool)) {
	var walk func(cl call, ids []string, place string, seen map[string]bool)
	walk = func(cl call, ids []string, place string, seen map[string]bool) {
		if seen[cl.file] || !g.Tracked[cl.file] {
			return
		}
		seen = copySet(seen, cl.file)
		jobs := ciruns.Map(g.Doc(cl.file)["jobs"])
		for _, id := range ids {
			job := ciruns.Map(jobs[id])
			if job == nil {
				continue
			}
			where := place + path.Base(cl.file) + ":" + id
			if sc, follow := visit(cl, id, job, where); follow {
				if next, ok := callOf(g, job, sc); ok {
					walk(next, sortedMap(ciruns.Map(g.Doc(next.file)["jobs"])), where+">", seen)
				}
			}
		}
	}
	walk(call{file: ciYAML}, ids, "", map[string]bool{})
}

func copySet(m map[string]bool, add string) map[string]bool {
	out := map[string]bool{add: true}
	for k := range m {
		out[k] = true
	}
	return out
}

func sortedMap[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
