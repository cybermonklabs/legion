package manifest

import (
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	shards, err := number(in, "shards").Int64()
	if err != nil || shards < 1 || int64(int(shards)) != shards {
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
	generate := make([]string, len(args))
	shardTokens := 0
	for i, arg := range args {
		text, ok := arg.(string)
		if !ok || strings.ContainsRune(text, 0) {
			return v.error(fmt.Sprintf("%s.generate[%d]", field, i), "expected a string without NUL")
		}
		generate[i] = text
		shardTokens += strings.Count(text, ShardToken)
	}
	program := generate[0]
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
			if i := goRunPackage(v.root, generate, int(shards), func(name string) { v.recordPath(filepath.Join(v.root, name)) }); i >= 0 {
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

func goRunPackage(root string, args []string, shards int, visit func(string)) int {
	for i, file := range GoRunFiles(args, 0, shards) {
		if file == "" {
			return i
		}
		visit(file)
		if !RegularFile(filepath.Join(root, file)) {
			return i
		}
	}
	if _, operand, ok := goRunOperands(args); ok && operand < len(args) && !strings.HasSuffix(args[operand], ".go") {
		return operand
	}
	return -1
}

// GoRunFiles yields each .go file operand of the go run command args by its index, with the file it names
// at each shard from first to end-1: {shard} replaced in the operand and in the command's -C directory,
// and the operand resolved against that directory, or "" where either is not a relative path. It yields an
// operand without {shard}, under a directory without one, once, and nothing for any other command.
func GoRunFiles(args []string, first, end int) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		dir, operand, ok := goRunOperands(args)
		if !ok {
			return
		}
		for i := operand; i < len(args) && strings.HasSuffix(args[i], ".go"); i++ {
			last := end
			if !strings.Contains(dir, ShardToken) && !strings.Contains(args[i], ShardToken) {
				last = first + 1
			}
			for shard := first; shard < last; shard++ {
				text := strconv.Itoa(shard)
				in, name := strings.ReplaceAll(dir, ShardToken, text), strings.ReplaceAll(args[i], ShardToken, text)
				file := ""
				if relative(in) && relative(name) {
					file = filepath.Join(in, name)
				}
				if !yield(i, file) {
					return
				}
			}
		}
	}
}

func goRunOperands(args []string) (dir string, operand int, ok bool) {
	if len(args) < 2 || args[0] != "go" {
		return "", 0, false
	}
	dir, operand, chdir := goChdirFlag(args, 1)
	if operand >= len(args) || args[operand] != "run" {
		return "", 0, false
	}
	operand++
	if !chdir {
		dir, operand, _ = goChdirFlag(args, operand)
	}
	for operand < len(args) {
		arg := args[operand]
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
	return dir, operand, true
}

func goChdirFlag(args []string, i int) (dir string, next int, ok bool) {
	if i < len(args) {
		switch arg := args[i]; {
		case (arg == "-C" || arg == "--C") && i+1 < len(args):
			return args[i+1], i + 2, true
		case strings.HasPrefix(arg, "-C=") || strings.HasPrefix(arg, "--C="):
			_, dir, _ = strings.Cut(arg, "=")
			return dir, i + 1, true
		}
	}
	return ".", i, false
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
