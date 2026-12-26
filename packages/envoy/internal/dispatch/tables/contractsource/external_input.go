package contractsource

import (
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"

	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/ssa"
)

const (
	externalInputWork  = 1 << 16
	externalInputDepth = 256
	externalPathLimit  = 32
)

type externalProjection struct {
	kind  uint8
	field int
}

const (
	externalDeref uint8 = iota
	externalField
	externalElement
)

type externalInputKey struct {
	value ssa.Value
	path  string
}

type externalInputResult struct {
	known    bool
	external bool
}

type externalInputAlias struct {
	value ssa.Value
	path  []externalProjection
}

type externalInputProof struct {
	analyzer *analyzer
	index    *externalInputIndex
	work     int
	depth    int
	active   map[externalInputKey]bool
	results  map[externalInputKey]externalInputResult
	aliases  []externalInputAlias
	decoders map[*ssa.Call]bool
}

func (a *analyzer) externalWholeStatement(value ssa.Value) bool {
	proof := &externalInputProof{
		analyzer: a, index: a.externalIndex(), work: externalInputWork,
		active: map[externalInputKey]bool{}, results: map[externalInputKey]externalInputResult{},
		decoders: map[*ssa.Call]bool{},
	}
	result := proof.project(value, nil)
	return result.known && result.external && proof.contained() && proof.work >= 0
}

func (proof *externalInputProof) step() bool {
	proof.work--
	return proof.work >= 0
}

func (proof *externalInputProof) enter() bool {
	proof.depth++
	return proof.step() && proof.depth <= externalInputDepth
}

func (proof *externalInputProof) leave() {
	proof.depth--
}

func (proof *externalInputProof) reach(value ssa.Value, path []externalProjection) {
	proof.aliases = append(proof.aliases, externalInputAlias{value: value, path: path})
}

func externalKey(value ssa.Value, path []externalProjection) externalInputKey {
	var text strings.Builder
	for _, part := range path {
		text.WriteByte('a' + part.kind)
		if part.kind == externalField {
			text.WriteString(strconv.Itoa(part.field))
		}
	}
	return externalInputKey{value: value, path: text.String()}
}

func externalPrepend(path []externalProjection, parts ...externalProjection) []externalProjection {
	result := make([]externalProjection, 0, len(parts)+len(path))
	result = append(result, parts...)
	return append(result, path...)
}

func externalMerge(left, right externalInputResult) externalInputResult {
	return externalInputResult{known: left.known && right.known, external: left.external || right.external}
}

func externalPointer(value ssa.Value) bool {
	_, pointer := value.Type().Underlying().(*types.Pointer)
	return pointer
}

func externalParent(value ssa.Value, path []externalProjection) (ssa.Value, []externalProjection, bool) {
	deref := externalProjection{kind: externalDeref}
	element := externalProjection{kind: externalElement}
	switch value := value.(type) {
	case *ssa.Field:
		return value.X, externalPrepend(path, externalProjection{kind: externalField, field: value.Field}), true
	case *ssa.Index:
		return value.X, externalPrepend(path, element), true
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return value.X, externalPrepend(path, deref), true
		}
	case *ssa.FieldAddr:
		if len(path) != 0 && path[0].kind == externalDeref {
			return value.X, externalPrepend(path[1:], deref, externalProjection{kind: externalField, field: value.Field}), true
		}
	case *ssa.IndexAddr:
		if len(path) != 0 && path[0].kind == externalDeref {
			if externalPointer(value.X) {
				return value.X, externalPrepend(path[1:], deref, element), true
			}
			return value.X, externalPrepend(path[1:], element), true
		}
	case *ssa.Slice:
		if len(path) != 0 && path[0].kind == externalElement {
			if externalPointer(value.X) {
				return value.X, externalPrepend(path, deref), true
			}
			return value.X, path, true
		}
	}
	return nil, nil, false
}

func externalAppend(value ssa.Value) ([]ssa.Value, bool) {
	call, ok := value.(*ssa.Call)
	if !ok {
		return nil, false
	}
	builtin, ok := call.Common().Value.(*ssa.Builtin)
	return call.Common().Args, ok && builtin.Name() == "append"
}

func (proof *externalInputProof) project(value ssa.Value, path []externalProjection) externalInputResult {
	defer proof.leave()
	if !proof.enter() || value == nil || len(path) > externalPathLimit {
		return externalInputResult{}
	}
	key := externalKey(value, path)
	if result, ok := proof.results[key]; ok {
		return result
	}
	if proof.active[key] {
		_, phi := value.(*ssa.Phi)
		return externalInputResult{known: phi}
	}
	proof.active[key] = true
	defer delete(proof.active, key)
	result := proof.projected(value, path)
	proof.results[key] = result
	return result
}

func (proof *externalInputProof) projected(value ssa.Value, path []externalProjection) externalInputResult {
	if parent, rest, ok := externalParent(value, path); ok {
		return proof.project(parent, rest)
	}
	sources, known := []ssa.Value(nil), false
	switch value := value.(type) {
	case *ssa.Const:
		return externalInputResult{known: value.Value == nil && len(path) != 0}
	case *ssa.Convert:
		return externalInputResult{}
	case *ssa.Alloc:
		if len(path) == 0 || path[0].kind != externalDeref {
			return externalInputResult{}
		}
		proof.reach(value, path)
		return externalMerge(externalInputResult{known: true, external: proof.decoded(value, path)}, proof.stored(value, path[1:]))
	case *ssa.MakeSlice:
		if len(path) == 0 || path[0].kind != externalElement {
			return externalInputResult{}
		}
		proof.reach(value, path)
		return proof.stored(value, path)
	case *ssa.BinOp:
		if prefix, constant := constantSQL(value.X); constant && value.Op == token.ADD && externalExplains(prefix) {
			return proof.project(value.Y, path)
		}
		return externalInputResult{}
	default:
		if sources, known = externalAppend(value); !known {
			sources, known = proof.analyzer.flow.sources(value)
		}
	}
	result := externalInputResult{known: known && len(sources) != 0}
	for _, source := range sources {
		result = externalMerge(result, proof.project(source, path))
	}
	return result
}

func externalExplains(prefix string) bool {
	parsed, err := pgquery.Parse(prefix + "select 1")
	if err != nil || len(parsed.Stmts) != 1 {
		return false
	}
	explain := parsed.Stmts[0].Stmt.GetExplainStmt()
	if explain == nil {
		return false
	}
	parsed.Stmts[0].Stmt = explain.Query
	statement, err := pgquery.Deparse(parsed)
	return err == nil && statement == "SELECT 1"
}

func (proof *externalInputProof) stored(address ssa.Value, path []externalProjection) externalInputResult {
	defer proof.leave()
	if !proof.enter() {
		return externalInputResult{}
	}
	result := externalInputResult{known: true}
	for _, reference := range *address.Referrers() {
		if !proof.step() {
			return externalInputResult{}
		}
		switch reference := reference.(type) {
		case *ssa.Store:
			if reference.Addr == address {
				result = externalMerge(result, proof.project(reference.Val, path))
			}
		case *ssa.FieldAddr:
			if len(path) != 0 && path[0].kind == externalField && path[0].field == reference.Field {
				result = externalMerge(result, proof.stored(reference, path[1:]))
			}
		case *ssa.IndexAddr:
			if len(path) != 0 && path[0].kind == externalElement {
				result = externalMerge(result, proof.stored(reference, path[1:]))
			}
		}
	}
	return result
}

func (proof *externalInputProof) standard(common *ssa.CallCommon, pkg, receiver, name string) bool {
	function, ok := common.Value.(*ssa.Function)
	if !ok {
		return false
	}
	object, ok := function.Object().(*types.Func)
	if !ok || object.Name() != name || object.Pkg() == nil || object.Pkg().Path() != pkg || !proof.toolchain(object) {
		return false
	}
	recv := object.Signature().Recv()
	if recv == nil {
		return receiver == ""
	}
	_, typ := typeIdentity(recv.Type())
	return receiver != "" && typ == receiver
}

func (proof *externalInputProof) toolchain(object types.Object) bool {
	program := proof.analyzer.program
	relative, err := filepath.Rel(program.ToolchainRoot, program.SSA.Fset.PositionFor(object.Pos(), false).Filename)
	return err == nil && program.SourceFiles["goroot/"+filepath.ToSlash(relative)] != ""
}

func (proof *externalInputProof) decodes(boxed *ssa.MakeInterface, use ssa.Instruction) bool {
	call, ok := use.(*ssa.Call)
	return ok && proof.standard(call.Common(), "encoding/json", "Decoder", "Decode") &&
		len(call.Common().Args) == 2 && call.Common().Args[1] == boxed && call.Common().Args[0] != boxed &&
		proof.decoder(call.Common().Args[0], map[ssa.Value]bool{})
}

func (proof *externalInputProof) decoded(address *ssa.Alloc, path []externalProjection) bool {
	if !externalStringAt(address.Type(), path) || !proof.plainJSON(address.Type(), map[types.Type]bool{}) {
		return false
	}
	for _, reference := range *address.Referrers() {
		if !proof.step() {
			return false
		}
		boxed, ok := reference.(*ssa.MakeInterface)
		if !ok {
			continue
		}
		for _, use := range *boxed.Referrers() {
			if !proof.step() {
				return false
			}
			if proof.decodes(boxed, use) {
				return true
			}
		}
	}
	return false
}

func externalStringAt(typ types.Type, path []externalProjection) bool {
	for _, part := range path {
		switch part.kind {
		case externalDeref:
			pointer, ok := typ.Underlying().(*types.Pointer)
			if !ok {
				return false
			}
			typ = pointer.Elem()
		case externalField:
			structure, ok := typ.Underlying().(*types.Struct)
			if !ok || part.field >= structure.NumFields() {
				return false
			}
			typ = structure.Field(part.field).Type()
		default:
			return false
		}
	}
	return types.Identical(typ, types.Typ[types.String])
}

func (proof *externalInputProof) plainJSON(typ types.Type, active map[types.Type]bool) bool {
	defer proof.leave()
	if !proof.enter() {
		return false
	}
	typ = types.Unalias(typ)
	if active[typ] {
		return false
	}
	active[typ] = true
	defer delete(active, typ)
	for _, candidate := range []types.Type{typ, types.NewPointer(typ)} {
		methods := types.NewMethodSet(candidate)
		for _, name := range []string{"UnmarshalJSON", "UnmarshalJSONFrom", "UnmarshalText"} {
			if methods.Lookup(nil, name) != nil {
				return false
			}
		}
	}
	switch typ := typ.Underlying().(type) {
	case *types.Basic:
		return typ.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsString) != 0
	case *types.Pointer:
		return proof.plainJSON(typ.Elem(), active)
	case *types.Slice:
		return proof.plainJSON(typ.Elem(), active)
	case *types.Struct:
		for index := range typ.NumFields() {
			field := typ.Field(index)
			if field.Anonymous() || !field.Exported() || !proof.plainJSON(field.Type(), active) {
				return false
			}
		}
		return true
	}
	return false
}

func (proof *externalInputProof) decoder(value ssa.Value, active map[ssa.Value]bool) bool {
	if active[value] || len(active) >= externalInputDepth || !proof.step() {
		return false
	}
	active[value] = true
	defer delete(active, value)
	if call, ok := value.(*ssa.Call); ok && proof.standard(call.Common(), "encoding/json", "", "NewDecoder") {
		known, judged := proof.decoders[call]
		if !judged {
			file := &externalFileProof{proof: proof, seen: map[ssa.Value]bool{}}
			known = proof.decoderUses(call) && file.visit(call.Common().Args[0]) && file.opened
			proof.decoders[call] = known
		}
		return known
	}
	sources, known := proof.analyzer.flow.sources(value)
	if !known || len(sources) == 0 {
		return false
	}
	for _, source := range sources {
		if !proof.decoder(source, active) {
			return false
		}
	}
	return true
}

func (proof *externalInputProof) decoderUses(decoder *ssa.Call) bool {
	for _, use := range *decoder.Referrers() {
		if _, debug := use.(*ssa.DebugRef); debug {
			continue
		}
		call, ok := use.(ssa.CallInstruction)
		if !ok || !proof.step() {
			return false
		}
		if proof.standard(call.Common(), "encoding/json", "Decoder", "DisallowUnknownFields") {
			continue
		}
		if !proof.standard(call.Common(), "encoding/json", "Decoder", "Decode") || len(call.Common().Args) != 2 {
			return false
		}
		boxed, ok := call.Common().Args[1].(*ssa.MakeInterface)
		if !ok || !proof.plainJSON(boxed.X.Type(), map[types.Type]bool{}) {
			return false
		}
	}
	return true
}
