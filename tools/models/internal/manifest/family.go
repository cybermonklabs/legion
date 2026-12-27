package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const ShardToken = "{shard}"

func (v validator) family(in object, kind, field string, names set) error {
	if _, err := v.fields(in, field, "family path shards depth use timeout", "generate"); err != nil {
		return err
	}
	if err := v.unique(in.get("family"), names, field+".family", pattern{}); err != nil {
		return err
	}
	if in.text("use") != "tlc-main" {
		return v.error(field+".use", "expected tlc-main for a family")
	}
	if kind != "quint" {
		return v.error(field+".use", "tlc-main needs a Quint model")
	}
	if in.text("depth") != "deep" {
		return v.error(field+".depth", "a family needs deep")
	}
	if shards, err := number(in, "shards").Int64(); err != nil || shards < 1 || int64(int(shards)) != shards {
		return v.error(field+".shards", "expected a positive integer")
	}
	if !relative(in.get("path")) {
		return v.error(field+".path", "expected a relative path without ..")
	}
	if strings.Count(in.text("path"), ShardToken) != 1 {
		return v.error(field+".path", "expected exactly one {shard}")
	}
	if duration(in.get("timeout")) <= 0 {
		return v.error(field+".timeout", "expected a positive Go duration")
	}
	if !in.has("generate") {
		return nil
	}
	args, err := v.array(in, "generate", field+".generate")
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return v.error(field+".generate", "expected a non-empty array of strings")
	}
	shardTokens := 0
	for i, arg := range args {
		text, ok := arg.(string)
		if !ok || strings.ContainsRune(text, 0) {
			return v.error(fmt.Sprintf("%s.generate[%d]", field, i), "expected a string without NUL")
		}
		shardTokens += strings.Count(text, ShardToken)
	}
	program := args[0].(string)
	if strings.Contains(program, ShardToken) {
		return v.error(field+".generate[0]", "{shard} is not allowed in the generator program")
	}
	if shardTokens != 1 {
		return v.error(field+".generate", "expected exactly one {shard} in the generator arguments")
	}
	if program == "quint" {
		if !quintGeneratorPinned() {
			return v.error(field+".generate[0]", "QUINT_ROW does not name a declared Quint pin; run the Bazel formal-model target")
		}
		return nil
	}
	if pin, ok := generatorPinFor(v.root, program); ok {
		v.recordPath(filepath.Join(v.root, pin.path))
		if pin.valid(v.root) {
			if i := goRunPackage(v.root, args); i >= 0 {
				return v.error(fmt.Sprintf("%s.generate[%d]", field, i), "a family's scratch tree holds the model directory and the regular repository files its generator arguments name, and no Go module, so go run cannot build this package there; name the generator's Go files")
			}
			return nil
		}
	}
	if _, err := v.path(program, field+".generate[0]", "", "file"); err == nil {
		return nil
	}
	return v.error(field+".generate[0]", "expected a regular repository file or a pinned tool (bun, go or quint)")
}

type generatorPin struct {
	path    string
	pattern *regexp.Regexp
}

var (
	bunPin       = generatorPin{".bun-version", regexp.MustCompile(`^\s*[0-9]+\.[0-9]+\.[0-9]+\S*\s*$`)}
	goModVersion = regexp.MustCompile(`(?m)^go[ \t]+[0-9]+\.[0-9]+(?:\.[0-9]+)?[ \t]*$`)
)

func generatorPinFor(root, program string) (generatorPin, bool) {
	switch program {
	case "bun":
		return bunPin, true
	case "go":
		tools, err := ToolsModule(root)
		if err != nil || tools == "" {
			return generatorPin{}, false
		}
		return generatorPin{filepath.Join(tools, "go.mod"), goModVersion}, true
	}
	return generatorPin{}, false
}

var goRunValueFlags = strings.Fields("C asmflags buildmode compiler covermode coverpkg debug-actiongraph debug-runtime-trace debug-trace exec gccgoflags gcflags installsuffix ldflags mod modfile overlay p pgo pkgdir tags toolexec")

func goRunPackage(root string, args []any) int {
	if len(args) < 2 || args[0] != "go" || args[1] != "run" {
		return -1
	}
	operand := 2
	for operand < len(args) {
		arg := args[operand].(string)
		if arg == "--" {
			operand++
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			break
		}
		if name := strings.TrimPrefix(arg[1:], "-"); !strings.Contains(name, "=") && slices.Contains(goRunValueFlags, name) {
			operand++
		}
		operand++
	}
	files := operand
	for ; files < len(args) && strings.HasSuffix(args[files].(string), ".go"); files++ {
		if name := args[files].(string); !relative(name) || !RegularFile(filepath.Join(root, name)) {
			return files
		}
	}
	if files == operand && operand < len(args) {
		return operand
	}
	return -1
}

func (p generatorPin) valid(root string) bool {
	data, err := ReadSource(filepath.Join(root, p.path))
	return err == nil && p.pattern.Match(data)
}

var quintRowPattern = regexp.MustCompile(`^quint(-aarch64)?[ \t]+[0-9]+\.[0-9]+\.[0-9]+[ \t]+[a-f0-9]{64}[ \t\n\r]*$`)

func quintGeneratorPinned() bool {
	row, err := ReadSource(os.Getenv("QUINT_ROW"))
	return err == nil && quintRowPattern.Match(row)
}

func GeneratorIsTool(root, program string) bool {
	if program == "quint" {
		return quintGeneratorPinned()
	}
	pin, ok := generatorPinFor(root, program)
	return ok && pin.valid(root)
}

func RelativePath(path string) bool { return relative(path) }

func CheckShardModule(path, module string, holds []Property) error {
	source, err := ReadSource(path)
	if err != nil {
		return err
	}
	defs := quintDefinitions(source, module)
	if defs == nil {
		return fmt.Errorf("%s is not declared in %s", module, filepath.Base(path))
	}
	var missing []string
	for _, hold := range holds {
		if defs[hold.Name] == "" || defs[hold.Name] == "temporal" {
			missing = append(missing, hold.Name)
		}
	}
	if len(missing) != 0 {
		return fmt.Errorf("shard module %s is missing hold definitions: %s", module, strings.Join(missing, ", "))
	}
	return nil
}
