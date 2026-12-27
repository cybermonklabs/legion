package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/build"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/fixtureregister"
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storeaudit/instrument"
	register "github.com/sjawhar/envoy/internal/storesites"
)

const modulePath = "github.com/sjawhar/envoy"

type declaredFile struct {
	Path string `json:"path"`
	File string `json:"file"`
}

type generationConfig struct {
	Roots        []audit.BuildRootInput `json:"roots"`
	Fixture      bool                   `json:"fixture"`
	Sources      []string               `json:"sources"`
	Packages     []string               `json:"packages"`
	SDK          []declaredFile         `json:"sdk"`
	Tools        []declaredFile         `json:"tools"`
	Dependencies []declaredFile         `json:"dependencies"`
	Native       []declaredFile         `json:"native"`
	Options      []string               `json:"options"`
}

func decodeFile(path string, into any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("%s: trailing JSON", path)
	}
	return nil
}

func encodeFile(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		return err
	}
	_, written := file.Write(append(data, '\n'))
	closed := file.Close()
	if written != nil {
		return written
	}
	return closed
}

func shaBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fromExecroot(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, filepath.FromSlash(path))
}

func declaredInputs(base string, files []declaredFile) ([]audit.BuildInput, error) {
	var inputs []audit.BuildInput
	for _, file := range files {
		if file.Path == "" || file.File == "" {
			return nil, fmt.Errorf("empty declared input %q", file.Path)
		}
		path := fromExecroot(base, file.File)
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			digest, err := audit.SHA256File(path)
			if err != nil {
				return nil, err
			}
			inputs = append(inputs, audit.BuildInput{Path: file.Path, SHA256: digest})
			continue
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return nil, err
		}
		if err := filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			relative, err := filepath.Rel(path, name)
			if err != nil {
				return err
			}
			digest, err := audit.SHA256File(name)
			if err != nil {
				return err
			}
			inputs = append(inputs, audit.BuildInput{Path: file.Path + "/" + filepath.ToSlash(relative), SHA256: digest})
			return nil
		}); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(inputs, func(a, b audit.BuildInput) int { return strings.Compare(a.Path, b.Path) })
	for i, input := range inputs {
		if i > 0 && input.Path == inputs[i-1].Path {
			return nil, fmt.Errorf("duplicate declared input %q", input.Path)
		}
	}
	return inputs, nil
}

func mapName(root string) string {
	return strings.TrimPrefix(root, modulePath+"/") + ".json"
}

func localSource(path string) bool {
	return filepath.IsLocal(filepath.FromSlash(path)) && filepath.ToSlash(filepath.Clean(filepath.FromSlash(path))) == path
}

func completeGeneratedSources(module string, config generationConfig, output *instrument.Output) error {
	packages := make(map[string]bool, len(config.Packages))
	for _, path := range config.Packages {
		if !localSource(path) || packages[path] || path == "internal/siterecord" {
			return fmt.Errorf("invalid or duplicate declared package %q", path)
		}
		packages[path] = true
	}
	written := make(map[string]bool, len(output.Files))
	transformed := map[string]bool{}
	for _, file := range output.Files {
		if !localSource(file.Path) || written[file.Path] {
			return fmt.Errorf("invalid or duplicate generated source %q", file.Path)
		}
		directory := filepath.ToSlash(filepath.Dir(file.Path))
		if !packages[directory] && file.Path != instrument.BindingFile {
			return fmt.Errorf("generated source %s has no declared Bazel package", file.Path)
		}
		written[file.Path] = true
		if filepath.Base(file.Path) == instrument.AdapterFile {
			transformed[directory] = true
		}
	}
	selection := build.Default
	selection.CgoEnabled = false
	selection.BuildTags = []string{"storeaudit"}
	declared := map[string]bool{}
	for _, path := range config.Sources {
		if !localSource(path) || !strings.HasSuffix(path, ".go") || declared[path] {
			return fmt.Errorf("invalid or duplicate declared source %q", path)
		}
		declared[path] = true
		directory, name := filepath.Split(filepath.FromSlash(path))
		packagePath := filepath.ToSlash(filepath.Clean(directory))
		if !packages[packagePath] && packagePath != "internal/siterecord" {
			return fmt.Errorf("declared source %s has no declared package", path)
		}
		if written[path] || packagePath == "internal/siterecord" {
			continue
		}
		selected, err := selection.MatchFile(filepath.Join(module, directory), name)
		if err != nil {
			return fmt.Errorf("select declared source %s: %w", path, err)
		}
		if selected && transformed[packagePath] {
			return fmt.Errorf("transform omitted selected source %s", path)
		}
		data, err := os.ReadFile(filepath.Join(module, filepath.FromSlash(path)))
		if err != nil {
			return err
		}
		output.Files = append(output.Files, instrument.File{Path: path, Data: data})
		written[path] = true
	}
	for _, path := range config.Packages {
		if transformed[path] {
			continue
		}
		output.Files = append(output.Files, instrument.File{Path: path + "/" + instrument.AdapterFile, Data: []byte("//go:build ignore\n\npackage ignore\n")})
	}
	slices.SortFunc(output.Files, func(a, b instrument.File) int { return strings.Compare(a.Path, b.Path) })
	return nil
}

func verifyTransformedInputs(index *register.Index, transformed []register.Input) error {
	inputs := make(map[string]string, len(index.Inputs))
	for _, input := range index.Inputs {
		inputs[input.Path] = input.SHA256
	}
	for _, input := range transformed {
		if inputs[input.Path] != input.SHA256 {
			return fmt.Errorf("transformed source %s differs from the original declared index", input.Path)
		}
	}
	return nil
}

func sourceInventory(inputs []register.Input) ([]audit.BuildInput, error) {
	directories := map[string][]string{}
	for _, input := range inputs {
		if strings.HasSuffix(input.Path, ".go") {
			directory := filepath.ToSlash(filepath.Dir(input.Path))
			directories[directory] = append(directories[directory], filepath.Base(input.Path))
		}
	}
	var inventory []audit.BuildInput
	for directory, names := range directories {
		slices.Sort(names)
		data, err := json.Marshal(names)
		if err != nil {
			return nil, err
		}
		inventory = append(inventory, audit.BuildInput{Path: directory, SHA256: shaBytes(data)})
	}
	slices.SortFunc(inventory, func(a, b audit.BuildInput) int { return strings.Compare(a.Path, b.Path) })
	return inventory, nil
}

func generate(output, configPath, execroot string) error {
	var config generationConfig
	if err := decodeFile(configPath, &config); err != nil {
		return err
	}
	if len(config.Roots) == 0 {
		return fmt.Errorf("generation has no declared roots")
	}
	slices.SortFunc(config.Roots, func(a, b audit.BuildRootInput) int { return strings.Compare(a.Root, b.Root) })
	roots := make([]string, len(config.Roots))
	for i, root := range config.Roots {
		if !strings.HasPrefix(root.Root, modulePath+"/") || !localSource(strings.TrimPrefix(root.Root, modulePath+"/")) || i > 0 && root.Root == roots[i-1] {
			return fmt.Errorf("invalid or duplicate generation root %q", root.Root)
		}
		if root.Original.GOOS != runtime.GOOS || root.Original.GOARCH != runtime.GOARCH || root.Tagged.GOOS != runtime.GOOS || root.Tagged.GOARCH != runtime.GOARCH {
			return fmt.Errorf("root %s differs from the declared producer SDK platform", root.Root)
		}
		roots[i] = root.Root
	}
	list, err := register.Load()
	if err != nil {
		return err
	}
	if config.Fixture {
		list = fixtureregister.Extend(list)
	}
	module, err := filepath.Abs(".")
	if err != nil {
		return err
	}
	index, err := produceRoots(module, list, register.AuditSelection(), roots, config.Sources)
	if err != nil {
		return err
	}
	env := append(os.Environ(), "GOPACKAGESDRIVER=off")
	prepared, err := instrument.Transform(instrument.Config{ModuleDir: module, ModulePath: modulePath, Roots: roots, Index: index, Env: env})
	if err != nil {
		return err
	}
	if err := verifyTransformedInputs(index, prepared.Inputs); err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	indexPath := filepath.Join(output, "index.json")
	if err := register.WriteIndex(indexPath, index); err != nil {
		return err
	}
	inputs := audit.BuildInputs{Roots: config.Roots, TransformOptions: config.Options, SDK: audit.BuildSDK{Version: runtime.Version()}}
	inputs.IndexSHA256, err = audit.SHA256File(indexPath)
	if err != nil {
		return err
	}
	for _, input := range index.Inputs {
		inputs.Sources = append(inputs.Sources, audit.BuildInput{Path: input.Path, SHA256: input.SHA256})
	}
	for _, input := range index.Workspace {
		inputs.Workspace = append(inputs.Workspace, audit.BuildInput{Path: input.Path, SHA256: input.SHA256})
	}
	slices.SortFunc(inputs.Workspace, func(a, b audit.BuildInput) int { return strings.Compare(a.Path, b.Path) })
	inputs.Inventory, err = sourceInventory(index.Inputs)
	if err != nil {
		return err
	}
	inputs.SDK.Files, err = declaredInputs(execroot, config.SDK)
	if err != nil {
		return err
	}
	inputs.Tools, err = declaredInputs(execroot, config.Tools)
	if err != nil {
		return err
	}
	inputs.Dependencies, err = declaredInputs(execroot, config.Dependencies)
	if err != nil {
		return err
	}
	inputs.Native, err = declaredInputs(execroot, config.Native)
	if err != nil {
		return err
	}
	if len(prepared.Maps) != len(inputs.Roots) {
		return fmt.Errorf("transform map population differs from declared roots")
	}
	for i := range inputs.Roots {
		found := false
		for _, mapping := range prepared.Maps {
			if mapping.Root != inputs.Roots[i].Root {
				continue
			}
			if mapping.Prelink != "" || found {
				return fmt.Errorf("transform map for %s is bound or duplicated", mapping.Root)
			}
			data, err := json.Marshal(mapping)
			if err != nil {
				return err
			}
			inputs.Roots[i].MapInputSHA256 = shaBytes(data)
			found = true
		}
		if !found {
			return fmt.Errorf("transform omitted map for %s", inputs.Roots[i].Root)
		}
	}
	prelink, err := audit.PrelinkIdentity(inputs)
	if err != nil {
		return err
	}
	if err := prepared.Bind(prelink); err != nil {
		return err
	}
	if err := completeGeneratedSources(module, config, prepared); err != nil {
		return err
	}
	for i := range prepared.Files {
		if prepared.Files[i].Path == "internal/lint/storesites/testdata/callables/storeaudit_generated.go" {
			prepared.Files[i].Data = append(prepared.Files[i].Data, []byte("\nfunc storeauditVetMainControl(value bool) bool {\n\treturn value || value\n}\n")...)
		}
	}
	if err := instrument.WriteOutput(filepath.Join(output, "generated"), prepared); err != nil {
		return err
	}
	for _, mapping := range prepared.Maps {
		path := filepath.Join(output, "maps", filepath.FromSlash(mapName(mapping.Root)))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := encodeFile(path, mapping); err != nil {
			return err
		}
	}
	if err := encodeFile(filepath.Join(output, "inputs.json"), inputs); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(output, "prelink"), []byte(prelink+"\n"), 0o444)
}

type manifestConfig struct {
	Generation string         `json:"generation"`
	Roots      []manifestRoot `json:"roots"`
}

type manifestRoot struct {
	Root             string            `json:"root"`
	Original         string            `json:"original"`
	Tagged           string            `json:"tagged"`
	OriginalOptions  audit.LinkOptions `json:"original_options"`
	TaggedOptions    audit.LinkOptions `json:"tagged_options"`
	OriginalArchives []manifestArchive `json:"original_archives"`
	TaggedArchives   []manifestArchive `json:"tagged_archives"`
}

func verifyBinary(path, root, sdk string, options audit.LinkOptions) error {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return fmt.Errorf("finished binary %s: %w", path, err)
	}
	if info.Path != root || info.GoVersion != sdk {
		return fmt.Errorf("finished binary %s has root/SDK %s/%s, need %s/%s", path, info.Path, info.GoVersion, root, sdk)
	}
	settings := map[string]string{}
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	cgo := "1"
	if options.Pure == "on" {
		cgo = "0"
	}
	if settings["GOOS"] != options.GOOS || settings["GOARCH"] != options.GOARCH || settings["CGO_ENABLED"] != cgo || (settings["-race"] == "true") != options.Race || settings["-tags"] != strings.Join(options.GoTags, ",") {
		return fmt.Errorf("finished binary %s build metadata differs from declared link inputs", path)
	}
	return nil
}

func finishManifest(output, configPath, execroot string) error {
	var config manifestConfig
	if err := decodeFile(configPath, &config); err != nil {
		return err
	}
	generation := fromExecroot(execroot, config.Generation)
	var inputs audit.BuildInputs
	if err := decodeFile(filepath.Join(generation, "inputs.json"), &inputs); err != nil {
		return err
	}
	prelink, err := audit.PrelinkIdentity(inputs)
	if err != nil {
		return err
	}
	indexPath := filepath.Join(generation, "index.json")
	indexSHA, err := audit.SHA256File(indexPath)
	if err != nil {
		return err
	}
	if indexSHA != inputs.IndexSHA256 {
		return fmt.Errorf("finished generation index differs from declared inputs")
	}
	binding, err := os.ReadFile(filepath.Join(generation, "prelink"))
	if err != nil {
		return err
	}
	if string(binding) != prelink+"\n" {
		return fmt.Errorf("finished generation pre-link identity differs from declared inputs")
	}
	manifest := &audit.BuildManifest{Version: audit.BuildManifestVersion, Prelink: prelink, Inputs: inputs}
	slices.SortFunc(config.Roots, func(a, b manifestRoot) int { return strings.Compare(a.Root, b.Root) })
	if len(config.Roots) != len(inputs.Roots) {
		return fmt.Errorf("finished binary roots differ from generated inputs")
	}
	for i, root := range config.Roots {
		declared := inputs.Roots[i]
		if root.Root != declared.Root || !reflect.DeepEqual(root.OriginalOptions, declared.Original) || !reflect.DeepEqual(root.TaggedOptions, declared.Tagged) {
			return fmt.Errorf("finished binary link inputs differ for %s", root.Root)
		}
		path := filepath.Join(generation, "maps", filepath.FromSlash(mapName(root.Root)))
		var mapping register.GeneratedMap
		if err := decodeFile(path, &mapping); err != nil {
			return err
		}
		if mapping.Version != register.GeneratedMapVersion || mapping.Root != root.Root || mapping.Prelink != prelink {
			return fmt.Errorf("finished generated map differs from root/pre-link identity %s", root.Root)
		}
		mapping.Prelink = ""
		unbound, err := json.Marshal(mapping)
		if err != nil {
			return err
		}
		if shaBytes(unbound) != declared.MapInputSHA256 {
			return fmt.Errorf("finished generated map differs from declared map input for %s", root.Root)
		}
		original := fromExecroot(execroot, root.Original)
		tagged := fromExecroot(execroot, root.Tagged)
		if err := verifyBinary(original, root.Root, inputs.SDK.Version, declared.Original); err != nil {
			return err
		}
		if err := verifyBinary(tagged, root.Root, inputs.SDK.Version, declared.Tagged); err != nil {
			return err
		}
		bound := audit.BuildRoot{Root: root.Root}
		bound.OriginalArchives, err = finishArchives(execroot, root.OriginalArchives)
		if err != nil {
			return err
		}
		bound.TaggedArchives, err = finishArchives(execroot, root.TaggedArchives)
		if err != nil {
			return err
		}
		bound.MapSHA256, err = audit.SHA256File(path)
		if err != nil {
			return err
		}
		bound.OriginalSHA256, err = audit.SHA256File(original)
		if err != nil {
			return err
		}
		bound.TaggedSHA256, err = audit.SHA256File(tagged)
		if err != nil {
			return err
		}
		for _, origin := range mapping.Origins {
			bound.Origins = append(bound.Origins, audit.RelayDecision{Origin: origin.ID, Relay: origin.Relay, Reason: origin.Reason})
			bound.HasRelay = bound.HasRelay || origin.Relay
		}
		slices.SortFunc(bound.Origins, func(a, b audit.RelayDecision) int { return strings.Compare(a.Origin, b.Origin) })
		manifest.Roots = append(manifest.Roots, bound)
	}
	return audit.WriteBuildManifest(output, manifest)
}
