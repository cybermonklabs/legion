package sourcetest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// This file belongs to the append-plan first-loss diagnostic alone and is never delivered. It
// reads what the interpreter produced and changes none of it, so no result it reports becomes an
// accepted one.

// SQLRuntimeEvent is one call the executing source interpreter made (runtimeCall): entered,
// failed, bound as the capture target, or left with its continuation states.
type SQLRuntimeEvent struct {
	Phase   string
	Call    *ast.CallExpr
	Body    *ast.BlockStmt
	Closure *ast.FuncLit
	Depth   int
	Err     error
	Binding string
	states  []sqlFlowState
}

// SQLRuntimeTrace sees every SQLRuntimeEvent while it is set. An event carries the interpreter's
// own states, which the interpreter keeps changing, so a hook describes an event before it returns.
var SQLRuntimeTrace func(SQLRuntimeEvent)

func traceSQLRuntimeCall(phase string, e *sqlStringEvaluator, call *ast.CallExpr, builder StringBuilder, function sqlFlowValue, states []sqlFlowState, err error, binding *SQLInputs) {
	if SQLRuntimeTrace == nil {
		return
	}
	event := SQLRuntimeEvent{Phase: phase, Call: call, Body: builder.body, Closure: function.closure, Depth: len(e.lineage), Err: err, states: states}
	if binding != nil {
		event.Binding = SQLInputsIdentity(*binding)
	}
	SQLRuntimeTrace(event)
}

// Describe renders an exit's or a failure's states whole: each state's inherited error and the
// call's own result, with every heap cell the result reaches.
func (event SQLRuntimeEvent) Describe(position func(token.Pos) string, seen map[string]bool) string {
	var out strings.Builder
	out.WriteString(event.Phase + " depth=" + strconv.Itoa(event.Depth))
	if event.Err != nil {
		out.WriteString(" err=" + sqlTraceText(event.Err.Error(), seen))
	}
	if event.Binding != "" {
		out.WriteString(" binding=" + event.Binding)
	}
	if event.Phase != "exit" && event.Phase != "fail" {
		return out.String()
	}
	for index, state := range event.states {
		out.WriteString("\n  state " + strconv.Itoa(index+1) + "/" + strconv.Itoa(len(event.states)) +
			" ended=" + strconv.FormatBool(state.ended) + " control=" + state.control.String())
		selected := map[string]sqlFlowValue{}
		if inherited, present := state.values["\x00error"]; present {
			selected["\x00error"] = inherited
		}
		if event.Call != nil {
			if result, present := state.values[sqlFlowCallKey(event.Call)]; present {
				selected["\x00result"] = result
			}
		}
		describeSQLTraceValues(&out, state.values, selected, position, seen)
	}
	return out.String()
}

// ResultProblems names each state whose call result carries an error or is neither a proved nil
// nor an allocated instance: a store or ledger lookup the source does not resolve.
func (event SQLRuntimeEvent) ResultProblems(seen map[string]bool) []string {
	var problems []string
	if event.Err != nil {
		problems = append(problems, "["+sqlTraceClass(event.Err.Error())+"] call failed: "+sqlTraceText(event.Err.Error(), seen))
	}
	if event.Phase != "exit" || event.Call == nil {
		return problems
	}
	for index, state := range event.states {
		where := "state " + strconv.Itoa(index+1) + "/" + strconv.Itoa(len(event.states)) + " result"
		result, present := state.values[sqlFlowCallKey(event.Call)]
		switch {
		case !present:
			problems = append(problems, "[unresolved] "+where+": no result")
		case result.err != nil:
			problems = append(problems, "["+sqlTraceClass(result.err.Error())+"] "+where+": "+sqlTraceText(result.err.Error(), seen))
		case result.reference == "" && result.nilness >= 0:
			problems = append(problems, "[unresolved] "+where+": neither a proved nil nor an allocated instance")
		}
	}
	return problems
}

// SQLInputsIdentity is the SHA-256 of the key sqlInputsWithFlow deduplicates a binding by, so an
// output tuple can be matched to the invocation that bound it.
func SQLInputsIdentity(inputs SQLInputs) string {
	return sqlTraceHash(sqlInputsKey(inputs))
}

// DescribeSQLInputs renders a bound tuple whole: its origin, each named value, the inherited
// error and callback registry, and every heap cell those reach. Cells nothing named reaches are
// counted, and the full state key is given by its SHA-256.
func DescribeSQLInputs(inputs SQLInputs, position func(token.Pos) string, seen map[string]bool) string {
	var out strings.Builder
	out.WriteString("identity=" + SQLInputsIdentity(inputs))
	describeSQLTraceOrigin(&out, inputs.origin, position, seen)
	if inputs.absence != nil {
		out.WriteString(" absent=" + strconv.FormatBool(SQLInputsIsAbsent(inputs)) + " inventory=" + strconv.Itoa(len(inputs.inventory)))
	}
	selected := map[string]sqlFlowValue{}
	for name, value := range inputs.values {
		if !strings.HasPrefix(name, sqlHeapPrefix) {
			selected[name] = value
		}
	}
	describeSQLTraceValues(&out, inputs.values, selected, position, seen)
	out.WriteString("\n  state key sha256=" + sqlTraceHash(sqlFlowStateKey(sqlFlowState{values: inputs.values})))
	return out.String()
}

// SQLInputsPlan reads the append plan bound as name: the length of its statements, whether that
// length and every statement's SQL are source-proved, and each problem on the way, including the
// tuple's inherited error and its origin's guard.
func SQLInputsPlan(inputs SQLInputs, name string, seen map[string]bool) (int, bool, []string) {
	var problems []string
	add := func(where string, err error) {
		if err != nil {
			problems = append(problems, "["+sqlTraceClass(err.Error())+"] "+where+": "+sqlTraceText(err.Error(), seen))
		}
	}
	missing := func(where, why string) {
		problems = append(problems, "[unresolved] "+where+": "+why)
	}
	add("inherited error", inputs.values["\x00error"].err)
	if inputs.origin != nil {
		add("origin guard", inputs.origin.guard)
	}
	plan, present := inputs.values[name]
	if !present {
		missing(name, "no bound value")
		return 0, false, problems
	}
	if plan.reference != "" {
		plan = sqlDereference(plan, inputs.values)
	}
	add(name, plan.err)
	add(name+" proof", plan.proofErr)
	if len(plan.choices) > 0 {
		missing(name, strconv.Itoa(len(plan.choices))+" alternative values in one tuple")
	}
	statements, present := plan.fields["statements"]
	if !present {
		missing(name+".statements", "no source-proved field")
		return 0, false, problems
	}
	if statements.reference != "" || statements.backing != "" {
		statements = sqlDereference(statements, inputs.values)
	}
	add(name+".statements", statements.err)
	if !statements.sequence {
		missing(name+".statements", "length is not source-proved")
	} else if len(statements.elements) != statements.length {
		missing(name+".statements", fmt.Sprintf("%d elements for length %d", len(statements.elements), statements.length))
	}
	for index, statement := range statements.elements {
		sqlTraceStatementProblems(name+".statements["+strconv.Itoa(index)+"]", statement, inputs.values, add, missing)
	}
	return statements.length, len(problems) == 0 && statements.sequence, problems
}

// SQLInputsStatementProblems lists each problem on the SQL of the statement bound as name, with
// the tuple's inherited error and its origin's guard.
func SQLInputsStatementProblems(inputs SQLInputs, name string, seen map[string]bool) []string {
	var problems []string
	add := func(where string, err error) {
		if err != nil {
			problems = append(problems, "["+sqlTraceClass(err.Error())+"] "+where+": "+sqlTraceText(err.Error(), seen))
		}
	}
	missing := func(where, why string) {
		problems = append(problems, "[unresolved] "+where+": "+why)
	}
	add("inherited error", inputs.values["\x00error"].err)
	if inputs.origin != nil {
		add("origin guard", inputs.origin.guard)
	}
	statement, present := inputs.values[name]
	if !present {
		missing(name, "no bound value")
		return problems
	}
	sqlTraceStatementProblems(name, statement, inputs.values, add, missing)
	return problems
}

func sqlTraceStatementProblems(where string, statement sqlFlowValue, values map[string]sqlFlowValue, add func(string, error), missing func(string, string)) {
	if statement.reference != "" || statement.backing != "" {
		statement = sqlDereference(statement, values)
	}
	add(where, statement.err)
	add(where+" proof", statement.proofErr)
	sql, present := statement.fields["sql"]
	if !present {
		missing(where+".sql", "no source-proved field")
		return
	}
	for index, choice := range sqlFlowChoices(sql) {
		at := where + ".sql"
		if len(sql.choices) > 0 {
			at += " alternative " + strconv.Itoa(index)
		}
		add(at, choice.err)
		if choice.err == nil && !choice.known && choice.family == nil {
			missing(at, "not source-proved text")
		}
	}
}

// sqlTraceClass names the kinds of loss an error's text reports.
func sqlTraceClass(text string) string {
	var classes []string
	if strings.Contains(text, "alternatives for SQL value") {
		classes = append(classes, "width")
	}
	if strings.Contains(text, "escape") {
		classes = append(classes, "escape")
	}
	for _, word := range []string{"unresolved", "unknown", "missing", "unsupported", "unmodelled", "unprepared", "no resolved"} {
		if strings.Contains(text, word) {
			classes = append(classes, "unresolved")
			break
		}
	}
	if len(classes) == 0 {
		return "error"
	}
	return strings.Join(classes, ",")
}

// sqlTraceText quotes text whole. A long text already given in the same record set is named by
// its SHA-256 and length instead, since the interpreter joins one inherited error into many values.
func sqlTraceText(text string, seen map[string]bool) string {
	if len(text) < 256 || seen == nil {
		return strconv.Quote(text)
	}
	hash := sqlTraceHash(text)
	if seen[hash] {
		return "sha256:" + hash + "/" + strconv.Itoa(len(text)) + "B(given above)"
	}
	seen[hash] = true
	return "sha256:" + hash + "=" + strconv.Quote(text)
}

func sqlTraceHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func describeSQLTraceOrigin(out *strings.Builder, origin *sqlFlowOrigin, position func(token.Pos) string, seen map[string]bool) {
	if origin == nil {
		out.WriteString(" origin=none")
		return
	}
	out.WriteString(" origin{pkg=" + origin.pkg + " executed=" + strconv.FormatBool(origin.executed) +
		" initial=" + strconv.Itoa(len(origin.values)) + " initial-key-sha256=" + sqlTraceHash(sqlFlowStateKey(sqlFlowState{values: origin.values})))
	if origin.body != nil {
		out.WriteString(" body@" + position(origin.body.Pos()))
	}
	out.WriteString(" path=[")
	describeSQLTraceNodes(out, origin.path, position)
	out.WriteString(" ]")
	if origin.checkpoint != "" {
		out.WriteString(" checkpoint-sha256=" + sqlTraceHash(origin.checkpoint))
	}
	if origin.guard != nil {
		out.WriteString(" guard=" + sqlTraceText(origin.guard.Error(), seen))
	}
	out.WriteString(" }")
}

func describeSQLTraceValues(out *strings.Builder, values, selected map[string]sqlFlowValue, position func(token.Pos) string, seen map[string]bool) {
	references := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(selected)) {
		value := selected[name]
		out.WriteString("\n  " + strconv.Quote(name) + "=")
		describeSQLTraceValue(out, value, position, seen)
		sqlReachableReferences(value, values, references)
	}
	heap := 0
	for name := range values {
		if strings.HasPrefix(name, sqlHeapPrefix) {
			heap++
		}
	}
	for _, reference := range slices.Sorted(maps.Keys(references)) {
		out.WriteString("\n  heap " + strconv.Quote(reference) + "=")
		if value, found := values[reference]; found {
			describeSQLTraceValue(out, value, position, seen)
		} else {
			out.WriteString("{ missing }")
		}
	}
	out.WriteString("\n  heap cells reached " + strconv.Itoa(len(references)) + " of " + strconv.Itoa(heap))
}

func describeSQLTraceValue(out *strings.Builder, value sqlFlowValue, position func(token.Pos) string, seen map[string]bool) {
	out.WriteByte('{')
	if value.known {
		out.WriteString(" known")
	}
	if value.known || value.text != "" {
		out.WriteString(" text=" + sqlTraceText(value.text, seen))
	}
	if value.kind != token.ILLEGAL {
		out.WriteString(" kind=" + value.kind.String())
	}
	if value.truth != 0 {
		out.WriteString(" truth=" + strconv.Itoa(int(value.truth)))
	}
	if value.nilness != 0 {
		out.WriteString(" nilness=" + strconv.Itoa(int(value.nilness)))
	}
	if value.err != nil {
		out.WriteString(" err=" + sqlTraceText(value.err.Error(), seen))
	}
	if value.proofErr != nil {
		out.WriteString(" proofErr=" + sqlTraceText(value.proofErr.Error(), seen))
	}
	if value.object != nil {
		out.WriteString(" object=" + value.object.Name() + "@" + position(value.object.Pos()))
	}
	if value.consumer != "" {
		out.WriteString(" consumer=" + strconv.Quote(value.consumer))
	}
	if value.forwarded {
		out.WriteString(" forwarded")
	}
	if value.stable {
		out.WriteString(" stable")
	}
	if value.reference != "" {
		out.WriteString(" reference=" + strconv.Quote(value.reference))
	}
	if value.cell {
		out.WriteString(" cell")
	}
	if len(value.fieldPath) > 0 {
		out.WriteString(" fieldPath=" + strconv.Quote(strings.Join(value.fieldPath, ".")))
	}
	if value.backing != "" || value.capacity != 0 {
		out.WriteString(" backing=" + strconv.Quote(value.backing) + " capacity=" + strconv.Itoa(value.capacity))
	}
	if value.identity != "" {
		out.WriteString(" identity=" + strconv.Quote(value.identity))
	}
	if value.closure != nil {
		out.WriteString(" closure@" + position(value.closure.Pos()))
	}
	if value.invocation != nil {
		out.WriteString(" function=" + strconv.Quote(types.ExprString(value.invocation)) + "@" + position(value.invocation.Pos()))
	}
	if value.callable != nil && value.callable.body != nil {
		out.WriteString(" callable@" + position(value.callable.body.Pos()))
	}
	if value.dynamicType != nil {
		out.WriteString(" dynamicType=" + types.TypeString(value.dynamicType, nil))
	}
	if value.unknownType != nil {
		out.WriteString(" unknownType=" + types.TypeString(value.unknownType, nil))
	}
	if value.unknownExpr != nil {
		out.WriteString(" unknownExpr=" + strconv.Quote(types.ExprString(value.unknownExpr)) + "@" + position(value.unknownExpr.Pos()))
	}
	if len(value.lineage) > 0 {
		out.WriteString(" lineage=[")
		describeSQLTraceNodes(out, value.lineage, position)
		out.WriteString(" ]")
	}
	if value.integer != nil {
		out.WriteString(" integer=[" + strconv.FormatInt(value.integer.low, 10) + "," + strconv.FormatInt(value.integer.high, 10) + "]")
		describeSQLTraceOrigins(out, value.integer.origins, position)
	}
	if value.family != nil {
		out.WriteString(" family=[")
		for _, segment := range value.family.Segments {
			if segment.Hole == nil {
				out.WriteString(" literal=" + sqlTraceText(segment.Literal, seen))
				continue
			}
			hole := segment.Hole
			out.WriteString(" hole=" + strconv.Quote(hole.Domain) + "/" + strconv.Quote(hole.Template) +
				"/" + strconv.Itoa(hole.TemplateStart) + "-" + strconv.Itoa(hole.TemplateEnd))
			describeSQLTraceOrigins(out, hole.Origins, position)
		}
		out.WriteString(" ]")
	}
	if value.sequence {
		out.WriteString(" sequence length=" + strconv.Itoa(value.length))
	}
	describeSQLTraceList(out, "elements", value.elements, position, seen)
	describeSQLTraceMap(out, "fields", value.fields, position, seen)
	describeSQLTraceMap(out, "entries", value.entries, position, seen)
	describeSQLTraceMap(out, "captures", value.captures, position, seen)
	describeSQLTraceMap(out, "contextValues", value.contextValues, position, seen)
	describeSQLTraceList(out, "choices", value.choices, position, seen)
	describeSQLTraceList(out, "tuple", value.tuple, position, seen)
	out.WriteString(" }")
}

func describeSQLTraceList(out *strings.Builder, label string, values []sqlFlowValue, position func(token.Pos) string, seen map[string]bool) {
	if values == nil {
		return
	}
	out.WriteString(" " + label + "=" + strconv.Itoa(len(values)) + "[")
	for index, value := range values {
		out.WriteString(" " + strconv.Itoa(index) + ":")
		describeSQLTraceValue(out, value, position, seen)
	}
	out.WriteString(" ]")
}

func describeSQLTraceMap(out *strings.Builder, label string, values map[string]sqlFlowValue, position func(token.Pos) string, seen map[string]bool) {
	if values == nil {
		return
	}
	out.WriteString(" " + label + "{")
	for _, name := range slices.Sorted(maps.Keys(values)) {
		out.WriteString(" " + strconv.Quote(name) + ":")
		describeSQLTraceValue(out, values[name], position, seen)
	}
	out.WriteString(" }")
}

func describeSQLTraceOrigins(out *strings.Builder, origins []SQLScalarOrigin, position func(token.Pos) string) {
	for _, origin := range origins {
		out.WriteString(" origin=" + strconv.Quote(origin.Expression) + "@" + position(origin.Position) +
			"<" + origin.Producer + "," + origin.Type + ">")
	}
}

func describeSQLTraceNodes(out *strings.Builder, nodes []ast.Node, position func(token.Pos) string) {
	for _, node := range nodes {
		if call, ok := node.(*ast.CallExpr); ok {
			out.WriteString(" call " + strconv.Quote(types.ExprString(call.Fun)) + "@" + position(call.Pos()))
			continue
		}
		out.WriteString(" " + fmt.Sprintf("%T", node) + "@" + position(node.Pos()))
	}
}

// InspectSQLInputsClass classifies one SQLInputs tuple for Plan v272 stage-by-stage telemetry.
func InspectSQLInputsClass(in SQLInputs) string {
	if SQLInputsIsAbsent(in) {
		return "absent"
	}
	if in.origin != nil && in.origin.executed {
		if in.origin.guard != nil || in.values["\x00error"].err != nil {
			return "refused_executed"
		}
		return "clean_executed"
	}
	if in.origin != nil && !in.origin.executed && in.origin.guard != nil {
		return "refused_not_executed"
	}
	if in.values["\x00error"].err != nil {
		return "refused_other"
	}
	return "clean_direct"
}

func SQLInputsHasWidthError(in SQLInputs) bool {
	if in.values[sqlFlowWidthKey].err != nil {
		return true
	}
	if in.values["\x00error"].err != nil && strings.Contains(in.values["\x00error"].err.Error(), "exceeded 64 alternatives") {
		return true
	}
	return in.origin != nil && in.origin.guard != nil && strings.Contains(in.origin.guard.Error(), "exceeded 64 alternatives")
}
