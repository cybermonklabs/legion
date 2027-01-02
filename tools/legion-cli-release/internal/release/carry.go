package release

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

type asset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type carryStamp struct {
	Version string           `json:"version"`
	Assets  map[string]asset `json:"assets"`
}

func releaseAsset(version, repo string, platform target, sum string) asset {
	return asset{"https://github.com/" + repo + "/releases/download/legion-cli-v" + version + "/" + platform.archive(), sum}
}
func (a *application) carryCommand() *cobra.Command {
	var version, sums string
	var cmd *cobra.Command
	cmd = a.command("carry PLUGIN DIR", "Add the listed launchers to a plugin", "carry: ", 2, func(_ context.Context, args []string) error {
		flags := cmd.Flags()
		if args[0] == "" || args[1] == "" || (flags.Changed("sums") && (version == "" || sums == "")) || (flags.Changed("version") && version == "") {
			return usage("usage: legion-cli-release carry PLUGIN DIR [--version V [--sums FILE]]")
		}
		list, err := a.loadList()
		if err != nil {
			return err
		}
		names, held := list.pluginBinaries(args[0])
		var pin *string
		if cmd.Flags().Changed("version") {
			pin = &version
		}
		return a.carry(args[1], pin, sums, names, held, list, nil)
	})
	cmd.Flags().StringVar(&version, "version", "", "Legion CLI version to pin")
	cmd.Flags().StringVar(&sums, "sums", "", "release SHA256SUMS file")
	return cmd
}

type manifest map[string]any

func loadManifest(data []byte) (manifest, error) {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var m manifest
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if !json.Valid(data) || m == nil {
		return nil, fmt.Errorf("invalid package.json object")
	}
	return m, nil
}

func object(value any) map[string]any {
	fields, _ := value.(map[string]any)
	return fields
}

func (m manifest) object(name string) map[string]any {
	fields := object(m[name])
	if fields == nil {
		fields = make(map[string]any)
		m[name] = fields
	}
	return fields
}

func (a *application) npmPackages() ([]string, error) {
	const file = ".github/release-version-args.json"
	config, err := readJSON[struct {
		CLI struct {
			NPM []string `json:"npm"`
		} `json:"legion_cli"`
	}](filepath.Join(a.repo, file))
	if err != nil {
		return nil, err
	}
	if config.CLI.NPM == nil {
		return nil, fmt.Errorf("%s must list legion_cli.npm as an array", file)
	}
	return config.CLI.NPM, nil
}

func (a *application) carry(dir string, version *string, sumsFile string, names []string, held bool, list releaseList, m manifest) error {
	if len(names) == 0 {
		return nil
	}
	manifestPath := filepath.Join(dir, "package.json")
	if m == nil {
		data, err := os.ReadFile(manifestPath)
		if err != nil {
			return err
		}
		m, err = loadManifest(data)
		if err != nil {
			return err
		}
	}
	files, listsFiles := m["files"].([]any)
	for _, value := range files {
		if pattern, ok := value.(string); ok && strings.HasPrefix(pattern, "!") {
			return fmt.Errorf("%s: files holds the exclusion %q, which could leave the launchers or %s out of the package; list the files to pack without an exclusion", manifestPath, pattern, stampFile)
		}
	}
	bins := object(m["bin"])
	for _, name := range names {
		if bins != nil {
			bins[name] = "bin/" + name
		}
	}
	if held {
		m.object("publishConfig")["tag"] = "held"
	}
	stamp := carryStamp{Assets: make(map[string]asset)}
	if version != nil {
		stamp.Version = *version
		var sums map[string]string
		if sumsFile != "" {
			var err error
			sums, err = readSums(sumsFile)
			if err != nil {
				return err
			}
		}
		packages, err := a.npmPackages()
		if err != nil {
			return err
		}
		deps := object(m["optionalDependencies"])
		for name := range deps {
			if strings.HasPrefix(name, cliPinPrefix) {
				delete(deps, name)
			}
		}
		if len(packages) != 0 {
			deps = m.object("optionalDependencies")
			for _, name := range packages {
				deps[name] = *version
			}
		}
		if len(deps) == 0 {
			delete(m, "optionalDependencies")
		}
		for _, platform := range list.targetOrder {
			if sums != nil {
				sha := sums[platform.archive()]
				if sha == "" {
					return fmt.Errorf("%s has no SHA-256 checksum for %s", sumsFile, platform.archive())
				}
				stamp.Assets[platform.platform()] = releaseAsset(*version, repository(), platform, sha)
			}
		}
	}
	if listsFiles {
		entries := make([]string, 0, len(names)+1)
		for _, name := range names {
			entries = append(entries, "bin/"+name)
		}
		if version != nil {
			entries = append(entries, stampFile)
		}
		for _, entry := range entries {
			if !slices.Contains(files, any(entry)) {
				files = append(files, entry)
			}
		}
		m["files"] = files
	}
	launcher, err := os.ReadFile(filepath.Join(a.repo, launcherFile))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		return err
	}
	for _, name := range names {
		dest := filepath.Join(dir, "bin", name)
		if err := os.WriteFile(dest, launcher, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(dest, 0o755); err != nil {
			return err
		}
	}
	if version != nil {
		if err := writeJSON(filepath.Join(dir, stampFile), stamp, ""); err != nil {
			return err
		}
	}
	if version != nil || bins != nil || held || listsFiles {
		return writeJSON(manifestPath, m, "  ")
	}
	return nil
}

func writeJSON(file string, value any, indent string) error {
	data, err := json.MarshalIndent(value, "", indent)
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(data, '\n'), 0o644)
}

func binType(value any) string {
	switch value.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case json.Number:
		return "number"
	default:
		return "null"
	}
}

func expectationPath(plugin string) (string, error) {
	if err := checkPathElement("plugin", plugin); err != nil {
		return "", err
	}
	temp, err := requiredEnv("RUNNER_TEMP")
	if err != nil {
		return "", err
	}
	return filepath.Join(temp, "legion-cli-carry", plugin), nil
}

func (a *application) releaseCarryCommand() *cobra.Command {
	return a.command("release-carry PLUGIN DIR", "Carry a plugin using the release plan", "::error::", 2, a.releaseCarry)
}

func (a *application) releaseCarry(_ context.Context, args []string) (err error) {
	plugin, dir := args[0], args[1]
	defer func() {
		if err != nil {
			err = commandError{plugin + ": ", err}
		}
	}()
	expectation, err := expectationPath(plugin)
	if err != nil {
		return err
	}
	list, err := a.loadList()
	if err != nil {
		return err
	}
	names, held := list.pluginBinaries(plugin)
	if err := os.RemoveAll(expectation); err != nil {
		return err
	}
	if err := os.MkdirAll(expectation, 0o755); err != nil {
		return err
	}
	versionFile := filepath.Join(expectation, "version")
	if len(names) == 0 {
		return os.WriteFile(versionFile, []byte("\n"), 0o644)
	}
	plan, err := readPlan("PLAN")
	if err != nil {
		return err
	}
	if err := os.WriteFile(versionFile, []byte(plan.Version+"\n"), 0o644); err != nil {
		return err
	}
	if plan.Version == "" {
		return nil
	}
	sums, err := plan.checksums("SUMS")
	if err != nil {
		return err
	}
	sumsFile := filepath.Join(expectation, sha256sums)
	if err := os.WriteFile(sumsFile, []byte(sums), 0o644); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return err
	}
	m, err := loadManifest(data)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(expectation, "bin-type"), []byte(binType(m["bin"])+"\n"), 0o644); err != nil {
		return err
	}
	return a.carry(dir, &plan.Version, sumsFile, names, held, list, m)
}
