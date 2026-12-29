package manifest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func PatchPaths(path string) (map[string]bool, error) {
	data, err := ReadSource(path)
	if err != nil {
		return nil, err
	}
	lines := slices.Collect(Lines(string(data)))
	paths := make(map[string]bool)
	for i := 0; i+2 < len(lines); i++ {
		old, new := lines[i], lines[i+1]
		if !strings.HasPrefix(old, "--- ") || !strings.HasPrefix(new, "+++ ") || !strings.HasPrefix(lines[i+2], "@@ ") {
			continue
		}
		old, _, _ = strings.Cut(old[4:], "\t")
		new, _, _ = strings.Cut(new[4:], "\t")
		for j, name := range []string{old, new} {
			if name == "/dev/null" {
				continue
			}
			trimmed, ok := strings.CutPrefix(name, []string{"a/", "b/"}[j])
			if !ok || !relative(trimmed) {
				return nil, errors.New("diff paths must use a/<path> and b/<path>")
			}
			paths[trimmed] = paths[trimmed] || old == "/dev/null"
		}
	}
	if len(paths) == 0 {
		return nil, errors.New("expected a unified diff with a/<path> and b/<path> headers")
	}
	return paths, nil
}

func AbsoluteLinkRefusal(root string, paths map[string]bool) string {
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		path := filepath.Clean(name)
		full := filepath.Join(root, path)
		info, err := os.Lstat(full)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, err := os.Readlink(full)
		if err != nil || !filepath.IsAbs(target) {
			continue
		}
		return fmt.Sprintf("retargets %s, a symlink whose target %s is absolute; a fault may retarget only a relative link", path, target)
	}
	return ""
}

type ReadPath struct {
	Path string `json:"path"`
	Role string `json:"role"`
}

const goModuleDirectory = "Go module directory"

func nearestExistingParent(root, path string) string {
	for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
		if parent == "." || fileKind(filepath.Join(root, parent), "directory") {
			return parent
		}
	}
}

func faultPatchPaths(model object) ([]ReadPath, error) {
	var paths []ReadPath
	faults, ok := model.get("faults").([]any)
	if !ok {
		return nil, errors.New("expected an array of faults")
	}
	for _, item := range faults {
		f, ok := item.(object)
		if !ok || !relative(f.get("patch")) {
			return nil, errors.New("expected a fault with a relative patch path")
		}
		paths = append(paths, ReadPath{filepath.Clean(f.text("patch")), "fault patch"})
	}
	return paths, nil
}

func validationPaths(ctx context.Context, m object, root string) ([]ReadPath, error) {
	var paths []ReadPath
	add := func(value any, role string) error {
		if !relative(value) {
			return fmt.Errorf("bad %s", role)
		}
		paths = append(paths, ReadPath{filepath.Clean(value.(string)), role})
		return nil
	}
	if err := add(m.get("dir"), "model directory"); err != nil {
		return nil, err
	}
	code, ok := m.get("code").([]any)
	if !ok {
		return nil, errors.New("expected an array of code paths")
	}
	for _, p := range code {
		if err := add(p, "modelled code path"); err != nil {
			return nil, err
		}
	}
	patches, err := faultPatchPaths(m)
	if err != nil {
		return nil, err
	}
	for _, p := range patches {
		paths = append(paths, p)
		full := filepath.Join(root, p.Path)
		if !fileKind(full, "file") {
			continue
		}
		resolved, err := filepath.EvalSymlinks(full)
		if err != nil || !Within(root, resolved) {
			return nil, errors.New("fault patch leaves the repository")
		}
		targets, err := PatchPaths(full)
		if err != nil {
			return nil, err
		}
		for _, name := range slices.Sorted(maps.Keys(targets)) {
			path := filepath.Clean(name)
			if targets[name] && !fileKind(filepath.Join(root, path), "path") {
				path = nearestExistingParent(root, path)
			}
			paths = append(paths, ReadPath{path, "fault patch target"})
		}
	}
	inputs, ok := m.get("inputs").([]any)
	if !ok {
		return nil, errors.New("expected an array of inputs")
	}
	for _, item := range inputs {
		in, ok := item.(object)
		if !ok {
			return nil, errors.New("expected an input object")
		}
		if !in.has("family") {
			if err := add(in.get("path"), "input path"); err != nil {
				return nil, err
			}
			continue
		}
		if !relative(in.get("path")) {
			return nil, errors.New("bad input path")
		}
		if args, _ := in.get("generate").([]any); len(args) != 0 {
			program, _ := args[0].(string)
			if pin, ok := generatorPinFor(root, program); ok {
				paths = append(paths, ReadPath{pin.path, "generator tool pin"})
				generate := make([]string, 0, len(args))
				for _, arg := range args {
					if text, ok := arg.(string); ok {
						generate = append(generate, text)
					}
				}
				shards, err := number(in, "shards").Int64()
				if len(generate) == len(args) && err == nil && shards > 0 && pin.valid(root) {
					goRunPackage(root, generate, int(shards), func(name string) {
						paths = append(paths, ReadPath{name, "generator Go file"})
					})
				}
			}
			if relative(program) && !GeneratorIsTool(root, program) {
				paths = append(paths, ReadPath{filepath.Clean(program), "generator program"})
			}
		}
	}
	if !m.has("kind") {
		return nil, errors.New("missing model kind")
	}
	if m.text("kind") == "lean" {
		c := m.obj("lean")
		if !relative(c.get("proofs")) {
			return nil, errors.New("bad Lean proofs file")
		}
		paths = append(paths, ReadPath{filepath.Join(m.text("dir"), c.text("proofs")), "Lean proofs file"})
		if err := add(c.get("axioms_script"), "Lean axioms script path"); err != nil {
			return nil, err
		}
	}
	tests, err := (validator{}).optionalArray(m, "go_tests", "go_tests")
	if err != nil {
		return nil, err
	}
	for _, item := range tests {
		test, ok := item.(object)
		if !ok || !relative(test.get("module")) || !relative(test.get("package")) {
			return nil, errors.New("bad Go test path")
		}
		directory := filepath.Clean(test.text("module"))
		owner, ownerErr := ModuleDirectory(root, directory)
		if ownerErr != nil {
			owner = directory
		}
		paths = append(paths, ReadPath{directory, goModuleDirectory},
			ReadPath{filepath.Join(owner, "go.mod"), "Go module file"},
			ReadPath{filepath.Join(directory, test.text("package")), "Go package directory"})
		if ownerErr != nil {
			continue
		}
		workspace, err := Workspace(ctx, root, directory)
		if err != nil {
			return nil, err
		}
		for _, local := range workspace.Directories[1:] {
			if local == "." {
				paths = append(paths, ReadPath{"go.mod", "Go module file"}, ReadPath{"go.sum", "Go module file"})
			} else {
				paths = append(paths, ReadPath{local, "Go workspace module"})
			}
		}
		for _, local := range workspace.Directories {
			pin := filepath.Join(local, "go.mod")
			read, err := workspace.Resolve(pin)
			if err != nil {
				return nil, err
			}
			if read != pin {
				paths = append(paths, ReadPath{read, "Go module file"})
			}
		}
		for _, input := range workspace.Inputs {
			read, err := workspace.Resolve(input)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			if err != nil || read != "." {
				paths = append(paths, ReadPath{input, "Go replacement path"})
			}
		}
		for _, missing := range workspace.Missing {
			paths = append(paths, ReadPath{missing, "Go replacement target"})
		}
	}
	return paths, nil
}

type ModelInputs struct {
	Model string
	Paths []ReadPath
}

func ValidationInputsByModel(ctx context.Context, root string) ([]ModelInputs, error) {
	m, err := read(root)
	if err != nil {
		return nil, err
	}
	var byModel []ModelInputs
	for _, item := range m.models {
		model, ok := item.(object)
		if !ok {
			return nil, errors.New("expected a model object")
		}
		paths, err := validationPaths(ctx, model, root)
		if err != nil {
			return nil, err
		}
		inputs := ModelInputs{Model: model.text("id"), Paths: make([]ReadPath, 0, len(paths))}
		for _, path := range paths {
			if path.Role != goModuleDirectory && !(path.Role == "fault patch target" && path.Path == ".") {
				inputs.Paths = append(inputs.Paths, path)
			}
		}
		byModel = append(byModel, inputs)
	}
	return byModel, nil
}

func ValidationInputs(ctx context.Context, root string) ([]string, error) {
	byModel, err := ValidationInputsByModel(ctx, root)
	if err != nil {
		return nil, err
	}
	var inputs []string
	for _, model := range byModel {
		for _, path := range model.Paths {
			inputs = append(inputs, path.Path)
		}
	}
	return inputs, nil
}
