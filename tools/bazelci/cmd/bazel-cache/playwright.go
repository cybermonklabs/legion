package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

const playwrightReport = "test.outputs/playwright-report.json"

type pwSuite struct {
	Title  string    `json:"title"`
	Suites []pwSuite `json:"suites"`
	Specs  []pwSpec  `json:"specs"`
}

type pwSpec struct {
	Title string   `json:"title"`
	Tests []pwTest `json:"tests"`
}

type pwTest struct {
	ProjectName string     `json:"projectName"`
	Results     []pwResult `json:"results"`
}

type pwResult struct {
	Status string `json:"status"`
	Retry  int    `json:"retry"`
}

func retriedRows(report []byte) ([]string, error) {
	var r struct {
		Suites []pwSuite `json:"suites"`
	}
	if err := json.Unmarshal(report, &r); err != nil {
		return nil, fmt.Errorf("the Playwright report is no JSON report: %w", err)
	}
	if r.Suites == nil {
		return nil, fmt.Errorf("the Playwright report holds no suites")
	}
	var rows []string
	var walk func(path []string, s pwSuite)
	walk = func(path []string, s pwSuite) {
		path = append(path, s.Title)
		for _, spec := range s.Specs {
			for _, test := range spec.Tests {
				for _, res := range test.Results {
					if res.Status != "passed" && res.Status != "skipped" {
						rows = append(rows, fmt.Sprintf("%s (%s on try %d)", strings.Join(append(path, spec.Title), " > "), res.Status, res.Retry+1))
						break
					}
				}
			}
		}
		for _, child := range s.Suites {
			walk(path, child)
		}
	}
	for _, s := range r.Suites {
		walk(nil, s)
	}
	return rows, nil
}
