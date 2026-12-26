package contractsource

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
)

// Artifact is a summary paired with its independently generated source account.
type Artifact struct {
	Summary  Manifest
	Coverage InventoryCoverage
}

func summaryDigest(summary Manifest) (string, error) {
	encoded, err := json.Marshal(summary)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// SealSummary binds the independent account to the serialized dependency facts.
func SealSummary(summary *Manifest, coverage *InventoryCoverage) error {
	if summary == nil || coverage == nil {
		return fmt.Errorf("summary coverage is missing")
	}
	coverage.API = summary.API
	coverage.RepositoryFiles = maps.Clone(summary.RepositoryFiles)
	digest, err := summaryDigest(*summary)
	if err != nil {
		return err
	}
	coverage.SummaryDigest = digest
	return VerifySummary(*summary, *coverage)
}

// VerifySummary checks completeness and identities without a compiler, toolchain or package loader.
func VerifySummary(summary Manifest, coverage InventoryCoverage) error {
	if !reflect.DeepEqual(summary.Inputs, coverage.Inputs) {
		return fmt.Errorf("coverage input identities differ from the summary")
	}
	inputs := summary.Inputs
	if inputs.Analyzer != AnalyzerVersion || !fullRevision.MatchString(inputs.Revision) {
		return fmt.Errorf("coverage revision or analyzer identity is unsupported")
	}
	for name, digest := range map[string]string{
		"source": inputs.SourceDigest, "dependency": inputs.DependencyDigest, "build": inputs.BuildDigest,
		"closure": inputs.ClosureDigest, "toolchain": inputs.ToolchainDigest,
	} {
		if len(digest) != 64 {
			return fmt.Errorf("coverage %s identity is missing", name)
		}
	}
	if summary.API != APIIdentity() || coverage.API != summary.API {
		return fmt.Errorf("coverage API-summary identity differs")
	}
	if inputs.Build.GOOS == "" || inputs.Build.GOARCH == "" || len(inputs.Build.Patterns) == 0 || inputs.GoVersion == "" {
		return fmt.Errorf("coverage build selection is missing")
	}
	encoded, err := json.Marshal(struct {
		Build BuildSelection
		Go    string
	}{inputs.Build, inputs.GoVersion})
	if err != nil {
		return err
	}
	build := sha256.Sum256(encoded)
	if hex.EncodeToString(build[:]) != inputs.BuildDigest {
		return fmt.Errorf("coverage build identity differs from its selected build")
	}
	if len(summary.RepositoryFiles) == 0 || !maps.Equal(summary.RepositoryFiles, coverage.RepositoryFiles) {
		return fmt.Errorf("coverage historical source identities differ")
	}
	source, dependencies := sourceDigests(summary.RepositoryFiles)
	if source != inputs.SourceDigest || dependencies != inputs.DependencyDigest {
		return fmt.Errorf("coverage historical source or dependency digest differs")
	}
	remaining := make(map[InventoryKey]bool, len(coverage.Entries))
	for _, entry := range coverage.Entries {
		if remaining[entry.Key] || summary.Files[entry.Key.Source] == "" || entry.Key.Start < 0 || entry.Key.End <= entry.Key.Start {
			return fmt.Errorf("coverage has a duplicate or invalid source entry")
		}
		remaining[entry.Key] = true
	}
	for _, key := range summary.Accounting {
		if !remaining[key] {
			return fmt.Errorf("coverage has an unexpected or duplicate accounting entry")
		}
		delete(remaining, key)
	}
	if len(remaining) != 0 || len(summary.Accounting) == 0 {
		return fmt.Errorf("coverage is missing an accounting entry, including an empty-dependency execution")
	}
	executions := make(map[InventoryKey]bool, len(summary.Executions))
	declared := make(map[InventoryKey]bool, len(summary.Executions))
	accounting := make(map[InventoryKey]bool, len(summary.Accounting))
	for _, key := range summary.Accounting {
		accounting[key] = true
	}
	for _, key := range summary.Executions {
		if executions[key] || !accounting[key] {
			return fmt.Errorf("coverage has an unexpected or duplicate SQL execution")
		}
		executions[key], declared[key] = true, true
	}
	for _, site := range summary.Sites {
		if !executions[site.Key] {
			return fmt.Errorf("coverage has an unexpected or duplicate SQL dependency site")
		}
		delete(executions, site.Key)
	}
	if len(executions) != 0 {
		return fmt.Errorf("coverage is missing an SQL execution dependency entry")
	}
	if !slices.Equal(summary.Packages, coverage.Packages) {
		return fmt.Errorf("coverage operational packages differ from the independent source account")
	}
	operational := make(map[string]bool, len(coverage.Packages))
	for _, pkg := range coverage.Packages {
		operational[pkg] = true
	}
	for _, entry := range coverage.Entries {
		if entry.Execution != nil && judged(entry.Key, operational) && !declared[entry.Key] {
			return fmt.Errorf("coverage is missing the SQL execution of %s:%d", entry.Key.Source, entry.Key.Start)
		}
	}
	if coverage.SummaryDigest != "" {
		digest, err := summaryDigest(summary)
		if err != nil {
			return err
		}
		if digest != coverage.SummaryDigest {
			return fmt.Errorf("coverage summary identity differs from the dependency artifact")
		}
	}
	return nil
}

// judged selects every operational package, plus each other package's initializers, which run at
// start whether or not the application calls them. The driver's own bodies are its API boundary.
func judged(key InventoryKey, operational map[string]bool) bool {
	if operational[key.Package] {
		return true
	}
	if apiPackage(key.Package) {
		return false
	}
	return key.Declaration.Name == "init" || strings.HasPrefix(key.Lexical, "$init@")
}

// ReadArtifact verifies original historical bytes before returning compiler-free dependency facts.
func ReadArtifact(summaryPath, coveragePath, revision string, sources fs.FS) (Artifact, error) {
	var result Artifact
	for _, input := range []struct {
		path   string
		target any
	}{{summaryPath, &result.Summary}, {coveragePath, &result.Coverage}} {
		data, err := os.ReadFile(input.path)
		if err != nil {
			return result, err
		}
		if err := json.Unmarshal(data, input.target); err != nil {
			return result, fmt.Errorf("decode %s: %w", input.path, err)
		}
	}
	if result.Coverage.SummaryDigest == "" {
		return result, fmt.Errorf("coverage summary identity is missing")
	}
	if err := VerifySummary(result.Summary, result.Coverage); err != nil {
		return result, err
	}
	if result.Summary.Inputs.Revision != revision {
		return result, fmt.Errorf("coverage revision %s differs from original historical revision %s", result.Summary.Inputs.Revision, revision)
	}
	if sources == nil {
		return result, fmt.Errorf("original historical source input is missing")
	}
	actual, err := RepositoryFiles(sources)
	if err != nil {
		return result, err
	}
	if !maps.Equal(actual, result.Summary.RepositoryFiles) {
		return result, fmt.Errorf("coverage source identities differ from the original historical archive")
	}
	for _, identity := range slices.Sorted(maps.Keys(result.Summary.Files)) {
		digest := result.Summary.Files[identity]
		if rel, ok := strings.CutPrefix(identity, "root/"); ok {
			target := rel
			if links, ok := sources.(fs.ReadLinkFS); ok {
				var info fs.FileInfo
				target, info, err = resolveSourceLink(links, rel)
				if err != nil {
					return result, fmt.Errorf("coverage compiler source identity for %s: %w", rel, err)
				}
				if !info.Mode().IsRegular() {
					return result, fmt.Errorf("coverage compiler source %s resolves to non-file %s", rel, target)
				}
			}
			if actualDigest, exists := actual[target]; !exists || actualDigest != digest {
				return result, fmt.Errorf("coverage compiler source identity differs for %s -> %s", rel, target)
			}
		}
	}
	return result, nil
}
