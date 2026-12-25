package contractsource

import (
	"crypto/sha256"
	"encoding/hex"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const primitiveModelVersion = "go1.27.3-linux-amd64-effects-v1"

// PrimitiveFunction is the compiler's identity of a declaration, with its receiver for a method.
type PrimitiveFunction struct {
	Package  string `json:"package"`
	Receiver string `json:"receiver,omitempty"`
	Name     string `json:"name"`
}

// EffectSource is the source lines that establish an effect, bound to the whole file's digest.
type EffectSource struct {
	File   string `json:"file"`
	First  int    `json:"first"`
	Last   int    `json:"last"`
	SHA256 string `json:"sha256"`
}

// SchemaEffects are the direct dependencies of a boundary. A callback's dependencies are the
// sites of its own analysis. Known false says an effect may exist that is not listed.
type SchemaEffects struct {
	Known        bool         `json:"known"`
	Dependencies []Dependency `json:"dependencies,omitempty"`
	Unknown      []string     `json:"unknown,omitempty"`
}

// PrimitiveCallback is one function a boundary runs or keeps, with the state it captures.
type PrimitiveCallback struct {
	Argument int      `json:"argument"`
	Target   string   `json:"target"`
	Action   string   `json:"action"`
	Timing   string   `json:"timing"`
	Slot     string   `json:"slot,omitempty"`
	Captured []string `json:"captured,omitempty"`
}

// CallbackEffects holds both immediate invocation and registration for later execution.
type CallbackEffects struct {
	Known   bool                `json:"known"`
	Targets []PrimitiveCallback `json:"targets,omitempty"`
	Unknown []string            `json:"unknown,omitempty"`
}

// MemoryEffects are the regions a boundary reads and writes, the references that escape through it
// and the aliases it returns. Havoc says a write has no bound.
type MemoryEffects struct {
	Known   bool     `json:"known"`
	Reads   []string `json:"reads,omitempty"`
	Writes  []string `json:"writes,omitempty"`
	Escapes []string `json:"escapes,omitempty"`
	Returns []string `json:"returns,omitempty"`
	Havoc   bool     `json:"havoc"`
}

// ControlEffects lists the possible outcomes. None of them prunes later or deferred execution.
type ControlEffects struct {
	Known           bool `json:"known"`
	NormalReturn    bool `json:"normal_return"`
	Panic           bool `json:"panic"`
	NonReturn       bool `json:"non_return"`
	CallbackFailure bool `json:"callback_failure"`
}

// PrimitiveEffect is what the model established about one call of a function with no body. It is
// evidence only: whatever it leaves unresolved also stands as an unknown of a Site.
type PrimitiveEffect struct {
	Location  Location          `json:"location"`
	Function  PrimitiveFunction `json:"function"`
	Model     string            `json:"model"`
	Sources   []EffectSource    `json:"sources"`
	Schema    SchemaEffects     `json:"schema"`
	Callbacks CallbackEffects   `json:"callbacks"`
	Memory    MemoryEffects     `json:"memory"`
	Control   ControlEffects    `json:"control"`
}

type callbackRule struct {
	argument int
	action   string
	timing   string
	slot     string
}

type primitiveEntry struct {
	declaration string
	sources     []EffectSource
	memory      MemoryEffects
	control     ControlEffects
	callbacks   []callbackRule
	callees     []PrimitiveFunction
}

func primitiveSource(file, digest string, first, last int) EffectSource {
	return EffectSource{File: file, First: first, Last: last, SHA256: digest}
}

const (
	runtimeStubsDigest = "49564c42276b7a0ab86f48bfbb2c9be8fa27c6976bcb2836d38e476cb2254998"
	runtimeAsmDigest   = "71da1bf81ac9a5972ab4ddaccb0f2bab4c9272a888991a34721e520513f458bd"
)

// primitiveEntries are the boundaries the model covers. Every other function with no body stays
// unresolved.
var primitiveEntries = map[PrimitiveFunction]primitiveEntry{
	{Package: "runtime", Name: "getg"}: {
		declaration: "src/runtime/stubs.go",
		sources: []EffectSource{
			primitiveSource("src/runtime/stubs.go", runtimeStubsDigest, 28, 31),
			primitiveSource("src/cmd/compile/internal/typecheck/func.go", "0e28cf2bff691dc146240eb144e00cf693831e342b2c144a3b5c75b8a80d9257", 266, 274),
		},
		memory: MemoryEffects{Known: true,
			Reads:   []string{"current goroutine register"},
			Returns: []string{"alias of the current runtime.g"},
		},
		control: ControlEffects{Known: true, NormalReturn: true},
	},
	{Package: "runtime", Name: "systemstack"}: {
		declaration: "src/runtime/stubs.go",
		sources: []EffectSource{
			primitiveSource("src/runtime/stubs.go", runtimeStubsDigest, 49, 67),
			primitiveSource("src/runtime/asm_amd64.s", runtimeAsmDigest, 488, 560),
			primitiveSource("src/runtime/asm_amd64.s", runtimeAsmDigest, 849, 870),
			primitiveSource("src/runtime/go_tls.h", "253985b0412d66fd6657b0fcfa54eef45d036c66a7cd00b0ac37a3da2166a4e1", 9, 12),
			primitiveSource("src/cmd/compile/internal/ssagen/nowb.go", "e200a5499c5d48631a5bcce8b082607562393f2a2a13737232691dfb777d7689", 54, 101),
		},
		memory: MemoryEffects{Known: true,
			Reads:  []string{"current g and m", "argument 0 closure and its captured state"},
			Writes: []string{"g.sched", "current goroutine register, stack pointer and frame pointer"},
		},
		control:   ControlEffects{Known: true, NormalReturn: true, Panic: true, NonReturn: true, CallbackFailure: true},
		callbacks: []callbackRule{{argument: 0, action: "invoke", timing: "immediate"}},
		callees:   []PrimitiveFunction{{Package: "runtime", Name: "badsystemstack"}},
	},
	{Package: "sync", Name: "runtime_registerPoolCleanup"}: {
		declaration: "src/sync/pool.go",
		sources: []EffectSource{
			primitiveSource("src/sync/pool.go", "288ad32bc150faf519eecf277f79ce5b91de7f2bd3839273068b86e40cc07992", 258, 307),
			primitiveSource("src/runtime/mgc.go", "b1cb75ff1b5da577a1af442d5c52da2a08328510e4e70f66cb88d92e02a5b33e", 2153, 2178),
		},
		memory: MemoryEffects{Known: true,
			Writes:  []string{"runtime.poolcleanup"},
			Escapes: []string{"argument 0 and its captured state into runtime.poolcleanup"},
		},
		control:   ControlEffects{Known: true, NormalReturn: true},
		callbacks: []callbackRule{{argument: 0, action: "store", timing: "later", slot: "runtime.poolcleanup"}},
	},
}

// primitiveTools are the toolchain files, outside any package, that the entries were read against.
var primitiveTools = []struct{ file, digest string }{
	{"bin/go", "5f5eb6d0b2fb6aa0bb5d5f8c5f1c944e0de955c925f0111af92a9d8f79680b5b"},
	{"pkg/tool/linux_amd64/compile", "c331d8fc6c4ae9dbe20e8198435db0455f2a5ca55d2d02fc6d7337c906be8283"},
	{"pkg/tool/linux_amd64/asm", "fdcf20e7e2d9a602979b96ced85e6ba6529551ae23a38edcd80181df4566b7a9"},
	{"pkg/include/textflag.h", "a9d761d03aecdcc117691b6a55eacd43eb7d47d9ad9ca7510b8669ac403b380e"},
	{"pkg/include/funcdata.h", "bd73b7c27a4d3f8560a5a9dd1a5da54e0e48572311a744cf7843e709b7f2a015"},
	{"pkg/include/asm_amd64.h", "85fc2d5bb80e6db36cef4da5e5c02278d0dcaa6103e5660629b4b713cff15d54"},
}

// primitiveSettings are the go env values of the one build configuration the entries describe.
var primitiveSettings = []struct{ key, value string }{
	{"GOVERSION", "go1.27.3"}, {"GOOS", "linux"}, {"GOARCH", "amd64"}, {"CGO_ENABLED", "0"}, {"GOAMD64", "v1"},
	{"GOEXPERIMENT", ""}, {"GOFLAGS", ""}, {"GOWORK", "off"}, {"GOTOOLCHAIN", "local"},
}

// primitiveModel answers for one loaded program. uncovered says why no entry applies to it.
type primitiveModel struct {
	program   *Program
	uncovered string
	sources   map[string]bool
}

func newPrimitiveModel(program *Program) primitiveModel {
	return primitiveModel{program: program, uncovered: uncoveredBuild(program), sources: make(map[string]bool)}
}

func uncoveredBuild(program *Program) string {
	inputs := program.Inputs
	if inputs.GoVersion != "go1.27.3" || inputs.Analyzer != AnalyzerVersion ||
		inputs.Build.GOOS != "linux" || inputs.Build.GOARCH != "amd64" || inputs.Build.CGO || len(inputs.Build.Tags) != 0 ||
		inputs.ToolchainDigest == "" || inputs.ClosureDigest == "" || program.ToolchainRoot == "" ||
		program.ToolchainRoot != inputs.ToolchainEnv["GOROOT"] ||
		filepath.Join(program.ToolchainRoot, "pkg", "tool", "linux_amd64") != inputs.ToolchainEnv["GOTOOLDIR"] {
		return "primitive effect model does not cover the build identities"
	}
	for _, setting := range primitiveSettings {
		if value, present := inputs.ToolchainEnv[setting.key]; !present || value != setting.value {
			return "primitive effect model does not cover build setting " + setting.key
		}
	}
	for _, tool := range primitiveTools {
		if !fileHasDigest(program.ToolchainRoot, tool.file, tool.digest) {
			return "primitive effect model does not cover toolchain file " + tool.file
		}
	}
	return ""
}

func fileHasDigest(root, file, digest string) bool {
	source, err := os.Open(filepath.Join(root, filepath.FromSlash(file)))
	if err != nil {
		return false
	}
	defer source.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, source); err != nil {
		return false
	}
	return hex.EncodeToString(hash.Sum(nil)) == digest
}

func primitiveIdentity(fn *ssa.Function) PrimitiveFunction {
	obj, ok := fn.Object().(*types.Func)
	if !ok || obj.Pkg() == nil {
		return PrimitiveFunction{}
	}
	id := PrimitiveFunction{Package: obj.Pkg().Path(), Name: obj.Name()}
	if receiver := obj.Signature().Recv(); receiver != nil {
		id.Receiver = types.TypeString(receiver.Type(), nil)
	}
	return id
}

// lookup returns the entry of fn only where the loaded declaration and every cited source are the
// ones the entry was read from. Otherwise it returns why the model does not answer.
func (m primitiveModel) lookup(fn *ssa.Function) (PrimitiveFunction, primitiveEntry, string) {
	id := primitiveIdentity(fn)
	entry, exists := primitiveEntries[id]
	if !exists {
		return id, entry, "primitive effect model has no entry for " + fn.String()
	}
	if m.uncovered != "" {
		return id, entry, m.uncovered
	}
	declared, err := filepath.Rel(m.program.ToolchainRoot, m.program.SSA.Fset.PositionFor(fn.Pos(), false).Filename)
	if err != nil || filepath.ToSlash(declared) != entry.declaration {
		return id, entry, "primitive effect model declaration does not match " + fn.String()
	}
	for _, source := range entry.sources {
		if matched, checked := m.sources[source.File]; checked {
			if !matched {
				return id, entry, "primitive effect model source mismatch: " + source.File
			}
			continue
		}
		// The compiler's own sources are no input of the build, so only their bytes identify them.
		selected := !strings.HasPrefix(source.File, "src/cmd/")
		matched := (!selected || m.program.SourceFiles["goroot/"+source.File] == source.SHA256) &&
			fileHasDigest(m.program.ToolchainRoot, source.File, source.SHA256)
		m.sources[source.File] = matched
		if !matched {
			return id, entry, "primitive effect model source mismatch: " + source.File
		}
	}
	return id, entry, ""
}

// boundary composes the effects of a call whose callee has no body.
func (a *analyzer) boundary(fn *ssa.Function, pos token.Pos, common *ssa.CallCommon, callee *ssa.Function) {
	id, entry, uncovered := a.model.lookup(callee)
	if uncovered != "" {
		if !pos.IsValid() {
			a.manifest.Unknown = append(a.manifest.Unknown, fn.String()+": dependency initializer body is unavailable: "+callee.String()+"; "+uncovered)
			return
		}
		a.unknown(fn, pos, "callee body is unavailable to analysis: "+callee.String()+"; "+uncovered)
		return
	}
	effect := PrimitiveEffect{
		Location:  a.location(fn, pos),
		Function:  id,
		Model:     primitiveModelVersion,
		Sources:   entry.sources,
		Schema:    SchemaEffects{Known: true},
		Callbacks: CallbackEffects{Known: true},
		Memory:    entry.memory,
		Control:   entry.control,
	}
	for _, target := range entry.callees {
		var body *ssa.Function
		for _, pkg := range a.program.SSA.AllPackages() {
			if pkg.Pkg.Path() == target.Package {
				body = pkg.Func(target.Name)
				break
			}
		}
		if body == nil || len(body.Blocks) == 0 {
			effect.Schema.Known = false
			reason := "primitive effect implementation is unavailable: " + target.Package + "." + target.Name
			effect.Schema.Unknown = append(effect.Schema.Unknown, reason)
			a.unknown(fn, pos, reason)
		} else {
			a.function(body)
		}
	}
	for _, rule := range entry.callbacks {
		if rule.argument < 0 || rule.argument >= len(common.Args) {
			reason := "callback argument of " + callee.String() + " does not match its signature"
			effect.Schema.Known, effect.Callbacks.Known = false, false
			effect.Callbacks.Unknown = append(effect.Callbacks.Unknown, reason)
			a.unknown(fn, pos, reason)
			continue
		}
		argument := common.Args[rule.argument]
		target, captured, resolved := callbackTarget(argument)
		if !resolved {
			reason := "callback of " + callee.String() + " is unresolved: " + argument.String()
			effect.Schema.Known, effect.Callbacks.Known = false, false
			effect.Callbacks.Unknown = append(effect.Callbacks.Unknown, reason)
			a.unknown(fn, pos, reason)
			continue
		}
		a.function(target)
		effect.Callbacks.Targets = append(effect.Callbacks.Targets, PrimitiveCallback{
			Argument: rule.argument,
			Target:   target.String(),
			Action:   rule.action,
			Timing:   rule.timing,
			Slot:     rule.slot,
			Captured: captured,
		})
	}
	a.manifest.Effects = append(a.manifest.Effects, effect)
}

// callbackTarget resolves a callback argument that names its function at the call.
func callbackTarget(value ssa.Value) (*ssa.Function, []string, bool) {
	switch value := value.(type) {
	case *ssa.Function:
		return value, nil, true
	case *ssa.MakeClosure:
		target, ok := value.Fn.(*ssa.Function)
		if !ok {
			return nil, nil, false
		}
		captured := make([]string, len(value.Bindings))
		for i, binding := range value.Bindings {
			captured[i] = target.FreeVars[i].Name() + " = " + binding.String()
		}
		return target, captured, true
	}
	return nil, nil, false
}
