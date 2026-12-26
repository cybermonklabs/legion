package program

import (
	"fmt"
	"go/ast"
	"go/types"
	"path/filepath"
	"slices"
)

// RootCapture names storage in a function literal's lexical environment.
const RootCapture StorageRootKind = RootUnknown + 1

// CollectionCallbackValue binds a function value and its lexical storage environment.
type CollectionCallbackValue struct {
	Path          StoragePath
	Function      Ref
	Captures      []StorageBinding
	Complete, Nil bool
}

func (b *builder) collectionFunctionRef(function *types.Func) Ref {
	if function == nil || function.Pkg() == nil {
		return Ref{}
	}
	if function.Name() == "init" && function.Signature().Recv() == nil {
		for _, file := range b.sources {
			for _, declaration := range file.Decls {
				if fn, ok := declaration.(*ast.FuncDecl); ok && b.pass.TypesInfo.Defs[fn.Name] == function {
					return b.collectionDeclarationRef(file, fn)
				}
			}
		}
		return Ref{}
	}
	return Ref{Path: function.Pkg().Path(), Name: functionName(function)}
}

func (b *builder) collectionLiteralRef(literal *ast.FuncLit) Ref {
	n := b.literals[literal]
	if n == nil || n.sig == nil || n.ordinal < 1 {
		return Ref{}
	}
	owner := filepath.Base(b.pass.Fset.Position(n.at).Filename)
	if n.declaring != nil {
		owner = b.collectionFunctionRef(n.declaring.object).Name
		if owner == "" {
			return Ref{}
		}
	}
	return Ref{Path: b.pkg.Path, Name: fmt.Sprintf("%s$literal%d", owner, n.ordinal)}
}

func (r *collectionReader) collectionCallbackCaptureRoot(variable *types.Var) StoragePath {
	if variable == nil || r.builder == nil {
		return StoragePath{Root: StorageRoot{Kind: RootUnknown, Name: "a callback capture without its declaring package"}}
	}
	return StoragePath{Root: StorageRoot{Kind: RootCapture, Name: r.builder.varKey(variable)}}
}

func (r *collectionReader) collectionLiteralValue(literal *ast.FuncLit) CollectionCallbackValue {
	value := CollectionCallbackValue{Path: StoragePath{Root: StorageRoot{Kind: RootFresh, Site: r.sites[literal], Name: "callback"}}}
	if r.builder == nil {
		return value
	}
	value.Function = r.builder.collectionLiteralRef(literal)
	value.Complete = value.Function.Path != ""
	seen := map[*types.Var]bool{}
	ast.Inspect(literal.Body, func(node ast.Node) bool {
		ident, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		variable, ok := r.sink.info.Uses[ident].(*types.Var)
		if !ok || seen[variable] || !collectionStorage(variable.Type()) || variable.Pos() >= literal.Pos() && variable.Pos() < literal.End() {
			return true
		}
		seen[variable] = true
		from, to := r.root(variable), r.collectionCallbackCaptureRoot(variable)
		if packageLevel(variable) {
			to = from
		}
		value.Captures = append(value.Captures, StorageBinding{From: from, To: to})
		return true
	})
	return value
}

func (r *collectionReader) recordCollectionCallbackLiteral(literal *ast.FuncLit) bool {
	value := r.collectionLiteralValue(literal)
	if r.effect == nil {
		return false
	}
	r.effect.CallbackValues = append(r.effect.CallbackValues, value)
	for _, capture := range value.Captures {
		target := storageStep(value.Path, "capture", storagePathKey(capture.To))
		r.action(StorageRetain, capture.From, target, literal, "")
	}
	if !value.Complete {
		r.effect.Unknown = append(r.effect.Unknown, EffectUnknown{Path: value.Path, Site: r.sites[literal], Reason: "a callback literal without a complete declaration identity"})
	}
	return value.Complete
}

func (r *collectionReader) recordCollectionCallbackValue(source ast.Expr, targets []StoragePath) {
	if source == nil || r.effect == nil {
		return
	}
	t := r.sink.info.TypeOf(source)
	if t == nil {
		return
	}
	nilValue := false
	if ident, ok := ast.Unparen(source).(*ast.Ident); ok {
		nilValue = r.sink.info.Uses[ident] == types.Universe.Lookup("nil")
	}
	if _, ok := t.Underlying().(*types.Signature); !ok && !nilValue {
		return
	}
	var values []CollectionCallbackValue
	var read func(Origin)
	read = func(origin Origin) {
		switch origin.Kind {
		case ReadEither:
			for _, child := range origin.Of {
				read(child)
			}
		case ReadNil:
			values = append(values, CollectionCallbackValue{Complete: true, Nil: true})
		case ReadFunc, ReadInert:
			if literal, ok := ast.Unparen(origin.Expr).(*ast.FuncLit); ok {
				values = append(values, r.collectionLiteralValue(literal))
			} else if origin.Expr != nil {
				if _, fn := r.sink.FuncValue(origin.Expr); fn != nil && fn.Pkg() != nil {
					values = append(values, CollectionCallbackValue{Function: Ref{Path: fn.Pkg().Path(), Name: functionName(fn)}, Complete: true})
				} else {
					values = append(values, CollectionCallbackValue{})
				}
			} else {
				values = append(values, CollectionCallbackValue{})
			}
		case ReadParam, ReadCapture, ReadStored, ReadResult, ReadOutside, ReadFuncCall:
		default:
			values = append(values, CollectionCallbackValue{})
		}
	}
	for _, origin := range r.sink.FuncOrigins(source) {
		read(origin)
	}
	for _, target := range targets {
		for _, value := range values {
			value.Path = target
			r.effect.CallbackValues = append(r.effect.CallbackValues, value)
		}
	}
}

func (s *Sink) literalSink(literal *ast.FuncLit) *Sink {
	signature, _ := s.info.TypeOf(literal).(*types.Signature)
	nested := NewSink(s.info, literal.Body, signature)
	nested.ReadBodies(s.bodies)
	nested.ReadCollectionEffects(s.collectionEffects)
	nested.collectionLiteralRef = s.collectionLiteralRef
	if s.collectionLiteralRef != nil {
		nested.collectionOwner = s.collectionLiteralRef(literal)
	}
	return nested
}

func (b *builder) collectionSink(body *ast.BlockStmt, signature *types.Signature, owner Ref, effects func(*types.Func) *CollectionEffect) *Sink {
	sink := NewSink(b.pass.TypesInfo, body, signature)
	sink.ReadBodies(b.bodyOf)
	sink.ReadCollectionEffects(effects)
	sink.collectionLiteralRef = b.collectionLiteralRef
	sink.collectionOwner = owner
	return sink
}

func (b *builder) recordCollectionCallbackEffects() {
	for _, n := range b.nodes {
		if n.lit == nil {
			continue
		}
		ref := b.collectionLiteralRef(n.lit)
		if ref.Path == "" {
			continue
		}
		effect := CollectionEffect{Function: ref, Code: LiteralCode(b.pass.Fset, n.lit), At: b.pos(n.at), Complete: true}
		sink := b.collectionSink(n.body, n.sig, ref, nil)
		reader := &collectionReader{sink: sink, effect: &effect, sites: map[ast.Node]int{}, pathsByNode: map[ast.Node]string{}, left: 1 << 14, builder: b, sourceFile: filepath.Base(b.pass.Fset.Position(n.at).Filename)}
		reader.index(n.body)
		reader.parameterValues(n.sig)
		reader.read(n.body)
		for _, call := range effect.Calls {
			if !call.Dynamic {
				effect.Dependencies = append(effect.Dependencies, ProofDependency{Declaration: call.Callee, Kind: "call"})
			}
		}
		for _, hook := range reader.hooks {
			hook.Function, hook.Code = ref, effect.Code
			if n.declaring != nil {
				declaring := b.collectionFunctionRef(n.declaring.object)
				for _, declared := range b.pkg.CollectionEffects {
					if declared.Function == declaring {
						hook.Function, hook.Code = declared.Function, declared.Code
						break
					}
				}
			}
			for syntax, site := range reader.sites {
				if site == hook.Site {
					hook.At = b.pos(syntax.Pos())
					break
				}
			}
			b.pkg.CollectionHooks = append(b.pkg.CollectionHooks, hook)
		}
		b.pkg.CollectionEffects = append(b.pkg.CollectionEffects, effect)
	}
	for index := range b.pkg.CollectionEffects {
		effect := &b.pkg.CollectionEffects[index]
		for _, value := range effect.CallbackValues {
			if value.Function.Path != "" && !slices.ContainsFunc(effect.Dependencies, func(dependency ProofDependency) bool { return dependency.Declaration == value.Function }) {
				effect.Dependencies = append(effect.Dependencies, ProofDependency{Declaration: value.Function, Kind: "callback"})
			}
		}
	}
}

func (b *builder) recordCollectionCallbackObligations() {
	for _, n := range b.nodes {
		if n.object == nil || n.lit != nil || n.body == nil {
			continue
		}
		ref := b.collectionFunctionRef(n.object)
		var effect *CollectionEffect
		for index := range b.pkg.CollectionEffects {
			if b.pkg.CollectionEffects[index].Function == ref {
				effect = &b.pkg.CollectionEffects[index]
				break
			}
		}
		if effect == nil {
			continue
		}
		sink := b.collectionSink(n.body, n.sig, ref, nil)
		reader := &collectionReader{sink: sink, effect: effect, builder: b, sites: map[ast.Node]int{}, left: 1 << 14}
		reader.index(n.body)
		paths := map[string]StoragePath{}
		add := func(path StoragePath) { paths[storagePathKey(path)] = path }
		ast.Inspect(n.body, func(node ast.Node) bool {
			switch syntax := node.(type) {
			case *ast.FuncLit:
				ast.Inspect(syntax.Body, func(captured ast.Node) bool {
					ident, ok := captured.(*ast.Ident)
					if !ok {
						return true
					}
					variable, ok := b.pass.TypesInfo.Uses[ident].(*types.Var)
					if ok && stringCollection(variable.Type()) && (variable.Pos() < syntax.Pos() || variable.Pos() >= syntax.End()) {
						add(reader.root(variable))
					}
					return true
				})
				return false
			case *ast.CallExpr:
				for _, call := range effect.Calls {
					if call.Site != reader.sites[syntax] {
						continue
					}
					queued := call.Callee.Path == "github.com/jackc/pgx/v5" &&
						slices.Contains([]string{"QueuedQuery.Query", "QueuedQuery.QueryRow", "QueuedQuery.Exec"}, call.Callee.Name)
					callback := false
					for _, argument := range syntax.Args {
						if held := sink.info.TypeOf(argument); held != nil {
							if _, ok := held.Underlying().(*types.Signature); ok {
								callback = true
								if queued {
									for _, path := range reader.paths(argument) {
										add(path)
									}
								}
							}
						}
					}
					if callback || call.Dynamic && call.Interface == 0 {
						for _, argument := range syntax.Args {
							if held := sink.info.TypeOf(argument); held != nil && stringCollection(held) {
								for _, path := range reader.paths(argument) {
									add(path)
								}
							}
						}
					}
					if queued {
						for _, binding := range call.Bindings {
							if binding.To.Root.Kind == RootReceiver {
								add(binding.From)
							}
						}
					}
				}
			}
			return true
		})
		if len(paths) == 0 {
			continue
		}
		ordered := make([]string, 0, len(paths))
		for key := range paths {
			ordered = append(ordered, key)
		}
		slices.Sort(ordered)
		text := Text{Kind: TextDeps}
		for _, key := range ordered {
			text.Obligations = append(text.Obligations, CollectionObligation{Function: ref, Storage: paths[key], Role: "callback storage"})
		}
		name := TextName(n.object)
		recorded := false
		for index := range b.pkg.Texts {
			if b.pkg.Texts[index].Name == name {
				b.pkg.Texts[index].PinSent = append(b.pkg.Texts[index].PinSent, text)
				recorded = true
				break
			}
		}
		if recorded {
			continue
		}
		for index, hash := range b.pkg.Hashes {
			if hash.Name == name {
				b.pkg.Texts = append(b.pkg.Texts, TextFunc{Name: hash.Name, Code: hash.Code, Names: hash.Names, Pieces: Pieces(n.body), PinSent: []Text{text}})
				b.pkg.Hashes = slices.Delete(b.pkg.Hashes, index, index+1)
				break
			}
		}
	}
}
