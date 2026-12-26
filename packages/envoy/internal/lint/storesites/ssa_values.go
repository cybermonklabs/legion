package storesites

import (
	"encoding/json"
	"fmt"
	"go/constant"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

type executionValue struct {
	Kind     string
	Bits     int
	Unsigned bool
	Known    bool
	Number   int64
	Text     string
	Symbol   string
	Origins  []register.Source
	Boolean  register.Boolean
	Callable *executionCallable
	Address  []executionAddress
	Regions  []executionAddress
	View     *executionView
	Default  bool
	Elements []executionValue
	Fields   map[string]executionValue
	Unknown  bool
	Nil      bool
}

type executionCallable struct {
	Function string
	Origin   register.Source
	Bindings []executionValue
}

type executionAddress struct {
	Cell   string
	Path   string
	Shared bool
}

type executionView struct {
	Offset      int64
	Length      int64
	OffsetKnown bool
	LengthKnown bool
}

type executionState struct {
	Values          map[int]executionValue
	Memory          map[string]executionValue
	Guards          []register.Guard
	Deferred        []executionDeferred
	Async           map[string]bool
	Writes          map[string]bool
	Observation     *executionObservation
	Adoption        *register.Invocation
	DeferredUnknown bool
	Escaping        bool
	Resuming        bool
	Uncertain       bool
	Exit            register.Invocation
	Panicking       bool
	Recovered       bool
}

type executionDeferred struct {
	Callable  executionValue
	Arguments []executionValue
	Call      executionCall
}

type executionObservation struct {
	At      register.Invocation
	Context string
	Subject executionValue
}

type executionEvent struct {
	Origins   []register.Source
	Binding   register.Source
	Target    register.Source
	At        register.Invocation
	Edges     []register.Call
	Guards    []register.Guard
	Uncertain bool
}

type executionExit struct {
	Results     []executionValue
	Memory      map[string]executionValue
	Guards      []register.Guard
	Async       map[string]bool
	Observation *executionObservation
	Writes      map[string]bool
	Uncertain   bool
	Panicking   bool
	Exceptional bool
	Recovered   bool
}

type executionContext struct {
	Key         string
	Identity    string
	Function    *executionFunction
	Arguments   []executionValue
	Bindings    []executionValue
	Memory      map[string]executionValue
	Async       map[string]bool
	Observation *executionObservation
	Adoption    *register.Invocation
	Deferred    bool
	Panicking   bool
	Repeated    bool
	Exits       []executionExit
	Slot        int
	Events      []executionEvent
	Calls       []register.Call
	Root        bool
	Widened     bool
}

func executionUnknown(kind string) executionValue {
	return executionValue{Kind: kind, Unknown: true, Boolean: register.Boolean{Parameter: -1}}
}

func executionContextValue(value executionValue, depth int) executionValue {
	if value.Unknown || depth >= 2 {
		out := executionHavoc(value)
		out.Boolean = value.Boolean
		return out
	}
	value.Elements = slices.Clone(value.Elements)
	for i, child := range value.Elements {
		value.Elements[i] = executionContextValue(child, depth+1)
	}
	value.Fields = maps.Clone(value.Fields)
	for key, child := range value.Fields {
		value.Fields[key] = executionContextValue(child, depth+1)
	}
	return value
}

func executionConstant(kind string, number int64) executionValue {
	return executionValue{Kind: kind, Known: true, Number: number, Boolean: register.Boolean{Known: true, Value: number != 0, Parameter: -1}}
}

func executionZero(kind string) executionValue {
	value := executionConstant(kind, 0)
	value.Default = true
	value.Nil = kind == "func" || kind == "ptr" || kind == "slice" || kind == "map" || kind == "chan" || kind == "interface"
	return value
}

func executionCopy(state executionState) executionState {
	state.Values = maps.Clone(state.Values)
	state.Memory = maps.Clone(state.Memory)
	state.Guards = slices.Clone(state.Guards)
	state.Deferred = slices.Clone(state.Deferred)
	state.Async = maps.Clone(state.Async)
	state.Writes = maps.Clone(state.Writes)
	return state
}

func executionKey(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func executionEqual(a, b any) bool { return reflect.DeepEqual(a, b) }

func executionJoinValue(a, b executionValue) executionValue {
	if executionEqual(a, b) {
		return a
	}
	out := executionUnknown(a.Kind)
	if out.Kind == "" {
		out.Kind = b.Kind
	}
	out.Origins = executionUnique(append(executionValueOrigins(a), executionValueOrigins(b)...))
	for _, address := range append(slices.Clone(a.Address), b.Address...) {
		if !slices.Contains(out.Address, address) {
			out.Address = append(out.Address, address)
		}
	}
	out.Regions = executionUnique(append(executionValueRegions(a), executionValueRegions(b)...))
	if len(a.Elements) == len(b.Elements) && len(a.Elements) > 0 {
		out.Elements = make([]executionValue, len(a.Elements))
		for i := range a.Elements {
			out.Elements[i] = executionJoinValue(a.Elements[i], b.Elements[i])
		}
	}
	if a.Fields != nil || b.Fields != nil {
		out.Fields = map[string]executionValue{}
		for key, value := range a.Fields {
			if other, ok := b.Fields[key]; ok {
				out.Fields[key] = executionJoinValue(value, other)
			} else {
				out.Fields[key] = executionHavoc(value)
			}
		}
		for key, value := range b.Fields {
			if _, ok := out.Fields[key]; !ok {
				out.Fields[key] = executionHavoc(value)
			}
		}
	}
	return out
}

func executionJoinMemory(a, b map[string]executionValue) map[string]executionValue {
	out := maps.Clone(a)
	if out == nil {
		out = map[string]executionValue{}
	}
	for key, value := range b {
		if previous, ok := out[key]; ok {
			out[key] = executionJoinValue(previous, value)
		} else {
			out[key] = executionHavoc(value)
		}
	}
	for key, value := range a {
		if _, ok := b[key]; !ok {
			out[key] = executionHavoc(value)
		}
	}
	return out
}

func executionValueOrigins(value executionValue) []register.Source {
	out := slices.Clone(value.Origins)
	if value.Callable != nil {
		if value.Callable.Origin.Package != "" {
			out = append(out, value.Callable.Origin)
		}
		for _, binding := range value.Callable.Bindings {
			out = append(out, executionValueOrigins(binding)...)
		}
	}
	for _, child := range value.Elements {
		out = append(out, executionValueOrigins(child)...)
	}
	for _, key := range slices.Sorted(maps.Keys(value.Fields)) {
		out = append(out, executionValueOrigins(value.Fields[key])...)
	}
	return executionUnique(out)
}

func executionValueRegions(value executionValue) []executionAddress {
	out := append(slices.Clone(value.Regions), value.Address...)
	if value.Callable != nil {
		for _, binding := range value.Callable.Bindings {
			out = append(out, executionValueRegions(binding)...)
		}
	}
	for _, child := range value.Elements {
		out = append(out, executionValueRegions(child)...)
	}
	for _, child := range value.Fields {
		out = append(out, executionValueRegions(child)...)
	}
	return executionUnique(out)
}

func executionHavoc(value executionValue) executionValue {
	out := executionUnknown(value.Kind)
	out.Origins = executionValueOrigins(value)
	out.Symbol = value.Symbol
	out.Address = value.Address
	out.Regions = executionValueRegions(value)
	out.Bits, out.Unsigned = value.Bits, value.Unsigned
	return out
}

func executionField(value executionValue, path string, kind string) executionValue {
	if path == "" {
		if value.Kind == "" {
			return executionUnknown(kind)
		}
		return value
	}
	first, rest, _ := strings.Cut(path, "/")
	if first == "*" {
		var out executionValue
		found := false
		for _, key := range slices.Sorted(maps.Keys(value.Fields)) {
			if key == "length" {
				continue
			}
			item := executionField(value.Fields[key], rest, kind)
			if !found {
				out = item
				found = true
			} else {
				out = executionJoinValue(out, item)
			}
		}
		if found && !value.Unknown {
			return out
		}
	}
	if child, ok := value.Fields[first]; ok {
		return executionField(child, rest, kind)
	}
	if child, ok := value.Fields["*"]; ok {
		return executionField(child, rest, kind)
	}
	if value.Unknown || !value.Default {
		out := executionUnknown(kind)
		out.Origins = executionValueOrigins(value)
		out.Regions = executionValueRegions(value)
		if value.Symbol != "" {
			out.Symbol = value.Symbol + "/" + path
		}
		return out
	}
	return executionZero(kind)
}

func executionSetField(value executionValue, path string, with executionValue) executionValue {
	if path == "" {
		return with
	}
	first, rest, _ := strings.Cut(path, "/")
	value.Fields = maps.Clone(value.Fields)
	if value.Fields == nil {
		value.Fields = map[string]executionValue{}
	}
	value.Fields[first] = executionSetField(value.Fields[first], rest, with)
	return value
}

func executionLoad(state executionState, value executionValue, kind string) executionValue {
	if value.Nil {
		return executionUnknown(kind)
	}
	var out executionValue
	found := false
	for _, address := range value.Address {
		memory, present := state.Memory[address.Cell]
		item := executionUnknown(kind)
		if present {
			item = executionField(memory, address.Path, kind)
		}
		if state.Async[address.Cell] {
			item = executionHavoc(item)
		}
		if !found {
			out = item
			found = true
		} else {
			out = executionJoinValue(out, item)
		}
	}
	if !found {
		return executionHavoc(executionValue{Kind: kind, Origins: executionValueOrigins(value), Regions: executionValueRegions(value)})
	}
	if value.Unknown {
		out = executionHavoc(out)
	}
	return out
}

func executionStore(state *executionState, address, value executionValue) {
	if len(address.Address) == 0 || address.Unknown {
		footprint := executionFootprint([]executionValue{address}, state.Memory)
		for cell, known := range state.Memory {
			if len(address.Regions) == 0 || footprint[cell] {
				next := executionHavocKind(known, value.Kind)
				if !executionEqual(known, next) {
					state.Memory[cell] = next
					executionWrite(state, cell)
				}
			}
		}
		return
	}
	strong := len(address.Address) == 1 && !address.Address[0].Shared
	for _, target := range address.Address {
		old := state.Memory[target.Cell]
		next := value
		if !strong || state.Async[target.Cell] || strings.Contains(target.Path, "*") {
			next = executionJoinValue(executionField(old, target.Path, value.Kind), value)
		}
		if strings.Contains(target.Path, "*") {
			old = executionHavoc(old)
		}
		state.Memory[target.Cell] = executionSetField(old, target.Path, next)
		executionWrite(state, target.Cell)
	}
}

func executionWrite(state *executionState, cell string) {
	if state.Writes == nil {
		state.Writes = map[string]bool{}
	}
	state.Writes[cell] = true
}

func executionHavocKind(value executionValue, kind string) executionValue {
	if kind == "" || kind == "other" || value.Kind == kind || value.Kind == "other" {
		return executionHavoc(value)
	}
	value.Fields = maps.Clone(value.Fields)
	for path, child := range value.Fields {
		value.Fields[path] = executionHavocKind(child, kind)
	}
	value.Elements = slices.Clone(value.Elements)
	for i, child := range value.Elements {
		value.Elements[i] = executionHavocKind(child, kind)
	}
	return value
}

func executionPath(base executionValue, path string) executionValue {
	out := base
	out.Address = slices.Clone(base.Address)
	for i := range out.Address {
		if out.Address[i].Path != "" {
			out.Address[i].Path += "/"
		}
		out.Address[i].Path += path
	}
	return out
}

func executionBoolean(value executionValue) register.Boolean {
	if value.Known {
		return register.Boolean{Known: true, Value: value.Number != 0, Parameter: -1}
	}
	result := value.Boolean
	if result.Parameter == 0 && result.Package == "" {
		result.Parameter = -1
	}
	return result
}

func addGuard(guards []register.Guard, value register.Boolean, want bool) ([]register.Guard, bool) {
	if value.Negated {
		value.Negated = false
		want = !want
	}
	if value.Known {
		return guards, value.Value == want
	}
	if value.Package == "" {
		return guards, true
	}
	for _, guard := range guards {
		if guard.Boolean == value {
			return guards, guard.Value == want
		}
	}
	return append(slices.Clone(guards), register.Guard{Boolean: value, Value: want}), true
}

func mergeBindingGuards(first, second []register.Guard) ([]register.Guard, bool) {
	out := slices.Clone(first)
	for _, guard := range second {
		var ok bool
		out, ok = addGuard(out, guard.Boolean, guard.Value)
		if !ok {
			return nil, false
		}
	}
	return out, true
}

func executionTest(value executionValue, state executionState) (bool, bool) {
	boolean := executionBoolean(value)
	if boolean.Known {
		return boolean.Value, true
	}
	for _, guard := range state.Guards {
		if guard.Boolean == boolean {
			return guard.Value != boolean.Negated, true
		}
	}
	return false, false
}

func executionUnary(op string, value executionValue) executionValue {
	if op == "!" {
		if value.Known {
			return executionConstant("bool", 1-value.Number)
		}
		value.Kind = "bool"
		value.Boolean = executionBoolean(value)
		value.Boolean.Negated = !value.Boolean.Negated
		return value
	}
	if value.Known {
		switch op {
		case "-":
			value.Number = -value.Number
			return value
		case "+":
			return value
		case "^":
			value.Number = ^value.Number
			return value
		}
	}
	return executionUnknown(value.Kind)
}

func executionBinary(op string, a, b executionValue, kind string) executionValue {
	if (op == "==" || op == "!=") && (a.Nil || b.Nil) && (a.Known || a.Callable != nil || len(a.Address) > 0) && (b.Known || b.Callable != nil || len(b.Address) > 0) {
		equal := a.Nil && b.Nil
		if op == "!=" {
			equal = !equal
		}
		if equal {
			return executionConstant("bool", 1)
		}
		return executionConstant("bool", 0)
	}
	if (op == "==" || op == "!=") && a.Kind == "bool" && b.Kind == "bool" {
		if a.Known {
			a, b = b, a
		}
		if b.Known {
			if (b.Number == 0) == (op == "==") {
				return executionUnary("!", a)
			}
			return a
		}
	}
	if !a.Known || !b.Known {
		return executionUnknown(kind)
	}
	var left, right constant.Value
	if a.Kind == "string" {
		left = constant.MakeString(a.Text)
		right = constant.MakeString(b.Text)
	} else {
		left = constant.MakeInt64(a.Number)
		right = constant.MakeInt64(b.Number)
	}
	operator := token.ILLEGAL
	switch op {
	case "+":
		operator = token.ADD
	case "-":
		operator = token.SUB
	case "*":
		operator = token.MUL
	case "/":
		operator = token.QUO_ASSIGN
	case "%":
		operator = token.REM
	case "&":
		operator = token.AND
	case "|":
		operator = token.OR
	case "^":
		operator = token.XOR
	case "==":
		operator = token.EQL
	case "!=":
		operator = token.NEQ
	case "<":
		operator = token.LSS
	case "<=":
		operator = token.LEQ
	case ">":
		operator = token.GTR
	case ">=":
		operator = token.GEQ
	default:
		return executionUnknown(kind)
	}
	if operator == token.EQL || operator == token.NEQ || operator == token.LSS || operator == token.LEQ || operator == token.GTR || operator == token.GEQ {
		if constant.Compare(left, operator, right) {
			return executionConstant("bool", 1)
		}
		return executionConstant("bool", 0)
	}
	if (operator == token.QUO_ASSIGN || operator == token.REM) && b.Number == 0 {
		return executionUnknown(kind)
	}
	result := constant.BinaryOp(left, operator, right)
	if result.Kind() == constant.String {
		return executionValue{Kind: "string", Known: true, Text: constant.StringVal(result)}
	}
	if result.Kind() == constant.Int {
		return executionIntegerConstant(result, kind, a.Bits, a.Unsigned)
	}
	return executionUnknown(kind)
}

func executionInteger(value executionValue, bits int, unsigned bool) executionValue {
	value.Bits, value.Unsigned = bits, unsigned
	if !value.Known || value.Kind != "int" || bits == 0 {
		return value
	}
	if bits < 64 {
		mask := uint64(1)<<bits - 1
		number := uint64(value.Number) & mask
		if !unsigned && number&(uint64(1)<<(bits-1)) != 0 {
			number |= ^mask
		}
		value.Number = int64(number)
	} else if unsigned && value.Number < 0 {
		return executionUnknown("int")
	}
	return value
}

func executionIntegerConstant(number constant.Value, kind string, bits int, unsigned bool) executionValue {
	if bits > 0 && bits <= 64 {
		modulus := constant.Shift(constant.MakeInt64(1), token.SHL, uint(bits))
		number = constant.BinaryOp(number, token.REM, modulus)
		if constant.Sign(number) < 0 {
			number = constant.BinaryOp(number, token.ADD, modulus)
		}
		if !unsigned {
			sign := constant.Shift(constant.MakeInt64(1), token.SHL, uint(bits-1))
			if constant.Compare(number, token.GEQ, sign) {
				number = constant.BinaryOp(number, token.SUB, modulus)
			}
		}
	}
	if value, exact := constant.Int64Val(number); exact {
		return executionInteger(executionConstant(kind, value), bits, unsigned)
	}
	return executionUnknown(kind)
}

func executionIndexPath(value executionValue, index executionValue) executionValue {
	if value.View != nil {
		if !value.View.OffsetKnown || !index.Known {
			return executionPath(value, "*")
		}
		index.Number += value.View.Offset
	}
	return executionPath(value, executionIndex(index))
}

func executionLength(state executionState, value executionValue) executionValue {
	if value.View != nil {
		if value.View.LengthKnown {
			return executionConstant("int", value.View.Length)
		}
		return executionUnknown("int")
	}
	return executionLoad(state, executionPath(value, "length"), "int")
}

func executionSliceView(state executionState, value, low, high executionValue, hasLow, hasHigh bool) executionValue {
	view := executionView{OffsetKnown: true}
	if value.View != nil {
		view = *value.View
	}
	length := executionLength(state, value)
	if !hasLow {
		low = executionConstant("int", 0)
	}
	if !hasHigh {
		high = length
	}
	if low.Known && view.OffsetKnown {
		view.Offset += low.Number
	} else {
		view.OffsetKnown = false
	}
	view.LengthKnown = low.Known && high.Known
	if view.LengthKnown {
		view.Length = high.Number - low.Number
		view.LengthKnown = view.Length >= 0
	}
	value.Kind, value.View = "slice", &view
	return value
}

func executionIntegerBinary(op string, a, b executionValue, kind string) executionValue {
	result := executionBinary(op, a, b, kind)
	if kind == "int" {
		result = executionInteger(result, a.Bits, a.Unsigned)
	}
	return result
}

func executionIndex(value executionValue) string {
	if value.Known {
		if value.Kind == "string" {
			return "k" + strconv.Quote(value.Text)
		}
		return "i" + strconv.FormatInt(value.Number, 10)
	}
	return "*"
}

func executionFootprint(values []executionValue, memory map[string]executionValue) map[string]bool {
	out := map[string]bool{}
	var visit func(executionValue)
	visit = func(value executionValue) {
		for _, address := range append(slices.Clone(value.Address), value.Regions...) {
			if !out[address.Cell] {
				out[address.Cell] = true
				visit(memory[address.Cell])
			}
		}
		if value.Callable != nil {
			for _, binding := range value.Callable.Bindings {
				visit(binding)
			}
		}
		for _, child := range value.Elements {
			visit(child)
		}
		for _, child := range value.Fields {
			visit(child)
		}
	}
	for _, value := range values {
		visit(value)
	}
	for cell := range memory {
		if strings.HasPrefix(cell, "global:") {
			visit(executionValue{Address: []executionAddress{{Cell: cell}}})
		}
	}
	return out
}

func executionAppendEdge(event executionEvent, edge register.Call) executionEvent {
	if slices.ContainsFunc(event.Edges, func(known register.Call) bool {
		return known.At == edge.At && known.Package == edge.Package && known.Function == edge.Function
	}) {
		event.Uncertain = true
		event.Guards = nil
		return event
	}
	event.Edges = append(slices.Clone(event.Edges), edge)
	return event
}

func executionOriginFunction(source register.Source) register.Source {
	name := source.Function
	for i := range name {
		if name[i] == '.' && i+1 < len(name) && name[i+1] >= '0' && name[i+1] <= '9' {
			name = name[:i]
			break
		}
	}
	source.Function = name
	return source
}

func executionParameterBoolean(function *executionFunction, parameter executionParameter) register.Boolean {
	return register.Boolean{Package: function.Source.Package, Function: function.Source.Function, Origin: parameter.Source.Origin, Parameter: parameter.Index, Evaluation: "parameter:" + strconv.Itoa(parameter.Index)}
}

func executionFreshBoolean(context *executionContext, op executionInstruction) register.Boolean {
	function := context.Function
	return register.Boolean{Package: function.Source.Package, Function: function.Source.Function, Origin: op.Source.Origin, Parameter: -1, Evaluation: fmt.Sprintf("%s:%d:%d", function.ID, context.Slot, op.Value)}
}
