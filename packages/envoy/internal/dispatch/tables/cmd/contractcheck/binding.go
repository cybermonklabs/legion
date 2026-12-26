package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

type comparisonBinding struct {
	Role           string `json:"role"`
	Revision       string `json:"revision"`
	SourceDigest   string `json:"source_digest"`
	SummarySHA256  string `json:"summary_sha256"`
	CoverageSHA256 string `json:"coverage_sha256"`
}

func validComparisonRole(role string) bool {
	return role == "base" || role == "previous-release"
}

func comparisonInputs(summaryPath, coveragePath, role string, inputs contractsource.Inputs) (comparisonBinding, error) {
	if !validComparisonRole(role) {
		return comparisonBinding{}, fmt.Errorf("comparison role %q must be base or previous-release", role)
	}
	binding := comparisonBinding{Role: role, Revision: inputs.Revision, SourceDigest: inputs.SourceDigest}
	for _, file := range []struct {
		path   string
		digest *string
	}{{summaryPath, &binding.SummarySHA256}, {coveragePath, &binding.CoverageSHA256}} {
		data, err := os.ReadFile(file.path)
		if err != nil {
			return comparisonBinding{}, fmt.Errorf("read comparison artifact %s: %w", file.path, err)
		}
		sum := sha256.Sum256(data)
		*file.digest = hex.EncodeToString(sum[:])
	}
	return binding, nil
}

func writeComparisonBinding(bindingPath, summaryPath, coveragePath, role string, inputs contractsource.Inputs) error {
	if bindingPath == "" {
		return fmt.Errorf("comparison input binding output is missing")
	}
	binding, err := comparisonInputs(summaryPath, coveragePath, role, inputs)
	if err != nil {
		return err
	}
	data, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	return os.WriteFile(bindingPath, append(data, '\n'), 0o644)
}

func verifyComparisonBinding(bindingPath, summaryPath, coveragePath, role string, inputs contractsource.Inputs) error {
	if bindingPath == "" {
		return fmt.Errorf("%s comparison input binding is missing", role)
	}
	data, err := os.ReadFile(bindingPath)
	if err != nil {
		return fmt.Errorf("read %s comparison input binding: %w", role, err)
	}
	var actual comparisonBinding
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&actual); err != nil {
		return fmt.Errorf("decode %s comparison input binding: %w", role, err)
	}
	expected, err := comparisonInputs(summaryPath, coveragePath, role, inputs)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("%s comparison input binding differs from its revision, source or artifacts", role)
	}
	return nil
}
