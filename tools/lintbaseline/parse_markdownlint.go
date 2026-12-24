package lintbaseline

import "fmt"

func markdownlintParse(body []byte) ([]finding, error) {
	var items []struct {
		FileName                     string
		LineNumber                   int
		RuleNames                    []string
		RuleDescription, ErrorDetail string
		Severity                     string
	}
	if err := reportJSON(body, &items); err != nil {
		return nil, fmt.Errorf("markdownlint JSON: %w", err)
	}
	findings := make([]finding, 0, len(items))
	for _, item := range items {
		if item.FileName == "" || item.LineNumber < 1 || len(item.RuleNames) == 0 || item.RuleNames[0] == "" || item.RuleDescription == "" {
			return nil, fmt.Errorf("markdownlint JSON has an incomplete finding")
		}
		message := item.RuleDescription
		if item.ErrorDetail != "" {
			message += ": " + item.ErrorDetail
		}
		findings = append(findings, newFinding(item.FileName, item.RuleNames[0], item.LineNumber, message, item.Severity))
	}
	return findings, nil
}
