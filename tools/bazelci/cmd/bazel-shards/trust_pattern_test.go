package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestTheCacheTrustAdmitsATwoLevelStagingRef(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "deploy", "aws", "ci-cache", "Pulumi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var stack struct {
		Variables struct {
			SubjectPrefix string `yaml:"subjectPrefix"`
		} `yaml:"variables"`
		Resources struct {
			Reader struct {
				Properties struct {
					AssumeRolePolicy struct {
						JSON struct {
							Statement []struct {
								Condition struct {
									StringLike map[string][]string `yaml:"StringLike"`
								} `yaml:"Condition"`
							} `yaml:"Statement"`
						} `yaml:"fn::toJSON"`
					} `yaml:"assumeRolePolicy"`
				} `yaml:"properties"`
			} `yaml:"reader"`
		} `yaml:"resources"`
	}
	if err := yaml.Unmarshal(raw, &stack); err != nil {
		t.Fatal(err)
	}
	if stack.Variables.SubjectPrefix == "" {
		t.Fatal("cache trust has no subject prefix")
	}
	var patterns []string
	for _, statement := range stack.Resources.Reader.Properties.AssumeRolePolicy.JSON.Statement {
		for _, pattern := range statement.Condition.StringLike["token.actions.githubusercontent.com:sub"] {
			patterns = append(patterns, strings.ReplaceAll(pattern, "${subjectPrefix}", stack.Variables.SubjectPrefix))
		}
	}
	if len(patterns) == 0 {
		t.Fatal("cache reader has no StringLike subject patterns")
	}
	matches := func(subject string) bool {
		for _, pattern := range patterns {
			// IAM StringLike's wildcards cross '/', unlike GitHub's branch-filter '*'.
			expression := strings.NewReplacer(`\*`, `.*`, `\?`, `.`).Replace(regexp.QuoteMeta(pattern))
			if regexp.MustCompile("^" + expression + "$").MatchString(subject) {
				return true
			}
		}
		return false
	}
	const prefix = "repo:cybermonklabs@351170127/legion@1146927990:ref:refs/heads/"
	const staging = "automation/merge-bot/019b0610-c000-7000-8000-000000000001/1"
	if matches(prefix + "legion/example") {
		t.Fatal("cache trust admits an ordinary feature branch")
	}
	oneLevel := regexp.MustCompile("^" + regexp.QuoteMeta(prefix+"automation/merge-bot/") + "[^/]*$")
	if oneLevel.MatchString(prefix + staging) {
		t.Fatal("one-level control admits a two-level staging ref")
	}
	if !matches(prefix + staging) {
		t.Fatalf("cache trust %v does not admit the two-level staging ref", patterns)
	}
}
