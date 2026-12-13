package cachetrust

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func iamStringLike(pattern, claim string) bool {
	var expression strings.Builder
	expression.WriteString("\\A")
	for _, r := range pattern {
		switch r {
		case '*':
			expression.WriteString("(?s:.*)")
		case '?':
			expression.WriteString("(?s:.)")
		default:
			expression.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	expression.WriteString("\\z")
	return regexp.MustCompile(expression.String()).MatchString(claim)
}

func TestTheWriterTrustAdmitsATwoLevelStagingPush(t *testing.T) {
	path := filepath.Join("..", "..", "..", "deploy", "aws", "ci-cache", "Pulumi.yaml")
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		path = filepath.Join(srcdir, os.Getenv("TEST_WORKSPACE"), "deploy", "aws", "ci-cache", "Pulumi.yaml")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Variables struct {
			SubjectPrefix string `yaml:"subjectPrefix"`
		} `yaml:"variables"`
		Resources struct {
			Writer struct {
				Properties struct {
					AssumeRolePolicy struct {
						JSON struct {
							Statement []struct {
								Effect    string `yaml:"Effect"`
								Condition struct {
									StringLike map[string]yaml.Node `yaml:"StringLike"`
								} `yaml:"Condition"`
							} `yaml:"Statement"`
						} `yaml:"fn::toJSON"`
					} `yaml:"assumeRolePolicy"`
				} `yaml:"properties"`
			} `yaml:"writer"`
		} `yaml:"resources"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	statements := config.Resources.Writer.Properties.AssumeRolePolicy.JSON.Statement
	if config.Variables.SubjectPrefix == "" || len(statements) != 1 || statements[0].Effect != "Allow" {
		t.Fatalf("writer trust has no subject prefix or single Allow statement: %+v", statements)
	}
	const issuer = "token.actions.githubusercontent.com:"
	patterns := func(key string) []string {
		t.Helper()
		node, ok := statements[0].Condition.StringLike[issuer+key]
		if !ok {
			t.Fatalf("writer trust has no StringLike %s condition", key)
		}
		var values []string
		switch node.Kind {
		case yaml.ScalarNode:
			values = []string{node.Value}
		case yaml.SequenceNode:
			if err := node.Decode(&values); err != nil {
				t.Fatalf("decode %s patterns: %v", key, err)
			}
		default:
			t.Fatalf("unexpected %s pattern node kind %d", key, node.Kind)
		}
		if len(values) == 0 {
			t.Fatalf("writer trust has no %s patterns", key)
		}
		for i := range values {
			values[i] = strings.ReplaceAll(values[i], "${subjectPrefix}", config.Variables.SubjectPrefix)
		}
		return values
	}
	matches := func(patterns []string, claim string) bool {
		for _, pattern := range patterns {
			if iamStringLike(pattern, claim) {
				return true
			}
		}
		return false
	}
	const ref = "refs/heads/automation/merge-bot/0190f3a4-1b2c-7d3e-8f40-123456789abc/1"
	const sub = "repo:cybermonklabs@351170127/legion@1146927990:ref:" + ref
	const workflow = "cybermonklabs/legion/.github/workflows/ci.yaml@" + ref
	if !matches(patterns("sub"), sub) || !matches(patterns("job_workflow_ref"), workflow) {
		t.Fatal("writer trust refuses the staging push's subject or workflow")
	}
	if matches(patterns("sub"), "repo:cybermonklabs@351170127/legion@9999999999:ref:"+ref) {
		t.Fatal("writer trust admits another repository id")
	}
	if matches([]string{config.Variables.SubjectPrefix + ":ref:refs/heads/main"}, sub) {
		t.Fatal("main-only subject pattern admits the staging push")
	}
	if matches([]string{"cybermonklabs/legion/.github/workflows/docs-site.yaml@*"}, workflow) {
		t.Fatal("docs-site-only workflow pattern admits ci.yaml")
	}
	if !iamStringLike("a/*/c?", "a/b/d/c1") || iamStringLike("a/*/c?", "a/b/d/c12") {
		t.Fatal("IAM wildcard matching must include slash and require exactly one character for ?")
	}
}
