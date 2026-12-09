package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// cqueryFlags request each configured target, its configured input edges, and its sources and
// tags. The tags distinguish manual targets that the required configuration does not request.
var cqueryFlags = []string{"--output=jsonproto", "--transitions=lite", "--proto:output_rule_attrs=srcs,tags,args,host_go,embed,env,env_inherit", "--noproto:locations"}

// cqueryOutput is the part of `bazel cquery --output=jsonproto` this program reads.
type cqueryOutput struct {
	Results []struct {
		Target struct {
			Type string `json:"type"`
			Rule struct {
				Name      string `json:"name"`
				RuleClass string `json:"ruleClass"`
				Attribute []struct {
					Name            string   `json:"name"`
					StringValue     string   `json:"stringValue"`
					StringListValue []string `json:"stringListValue"`
					StringDictValue []struct {
						Key   string `json:"key"`
						Value string `json:"value"`
					} `json:"stringDictValue"`
				} `json:"attribute"`
				ConfiguredRuleInput []struct {
					Label                 string `json:"label"`
					ConfigurationChecksum string `json:"configurationChecksum"`
				} `json:"configuredRuleInput"`
			} `json:"rule"`
		} `json:"target"`
		Configuration struct {
			Checksum string `json:"checksum"`
		} `json:"configuration"`
	} `json:"results"`
	Configurations []struct {
		Checksum        string `json:"checksum"`
		FragmentOptions []struct {
			Name    string `json:"name"`
			Options []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"options"`
		} `json:"fragmentOptions"`
	} `json:"configurations"`
}

func decodeCquery(r io.Reader) (*cqueryOutput, error) {
	var out cqueryOutput
	if err := json.NewDecoder(r).Decode(&out); err != nil {
		return nil, fmt.Errorf("reading bazel cquery --output=jsonproto: %v", err)
	}
	return &out, nil
}

// runCquery runs `<bazel> <startup flags> cquery <flags> <output flags> --query_file=<expr>`
// in root. It writes JSON to a scratch file rather than holding it in a pipe.
func runCquery(bazel, root, scratch string, startupFlags, flags []string, expr string) (*cqueryOutput, error) {
	queryFile, err := os.CreateTemp(scratch, "query-*.txt")
	if err != nil {
		return nil, err
	}
	defer os.Remove(queryFile.Name())
	if _, err := queryFile.WriteString(expr + "\n"); err != nil {
		queryFile.Close()
		return nil, err
	}
	if err := queryFile.Close(); err != nil {
		return nil, err
	}
	outFile, err := os.CreateTemp(scratch, "cquery-*.json")
	if err != nil {
		return nil, err
	}
	defer os.Remove(outFile.Name())
	defer outFile.Close()
	args := append(append(append([]string(nil), startupFlags...), "cquery"), flags...)
	args = append(args, cqueryFlags...)
	args = append(args, "--query_file="+queryFile.Name())
	cmd := exec.Command(bazel, args...)
	cmd.Dir = root
	cmd.Stdout = outFile
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s %s (query %s): %v: %s", bazel, strings.Join(args, " "), expr, err, lastLines(stderr.String(), 5))
	}
	if _, err := outFile.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return decodeCquery(outFile)
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// buildConfig is what a Bazel configuration gives a Go compile: its platform, tags and race mode.
type buildConfig struct {
	Platform string // the first of --platforms
	Tags     []string
	Race     bool
	Pure     bool
}

// configs reads each configuration of the output by its checksum.
func (o *cqueryOutput) configs() (map[string]buildConfig, error) {
	configs := map[string]buildConfig{}
	for _, c := range o.Configurations {
		var bc buildConfig
		for _, fragment := range c.FragmentOptions {
			for _, opt := range fragment.Options {
				var err error
				switch {
				case fragment.Name == "com.google.devtools.build.lib.analysis.PlatformOptions" && opt.Name == "platforms":
					var list []string
					if list, err = listValue(opt.Value); len(list) > 0 {
						bc.Platform = list[0]
					}
				case fragment.Name == "user-defined" && isRulesGoSetting(opt.Name, "tags"):
					bc.Tags, err = listValue(opt.Value)
				case fragment.Name == "user-defined" && isRulesGoSetting(opt.Name, "race"):
					bc.Race = opt.Value == "true"
				case fragment.Name == "user-defined" && isRulesGoSetting(opt.Name, "pure"):
					bc.Pure = opt.Value == "true"
				}
				if err != nil {
					return nil, fmt.Errorf("configuration %s: option %s: %v", c.Checksum, opt.Name, err)
				}
			}
		}
		configs[c.Checksum] = bc
	}
	return configs, nil
}

// isRulesGoSetting reports whether a build setting's label is rules_go's //go/config:<name>, by
// either form Bazel writes the repository's name in.
func isRulesGoSetting(label, name string) bool {
	return strings.HasSuffix(label, "//go/config:"+name) && strings.Contains(label, "rules_go")
}

// listValue reads a list option as Bazel prints it: `[a, b]` for a flag's value, or `["a", "b"]`
// for a Starlark list that a rule transition sets (rules_go's gotags does). The quotes of a
// Starlark string are no part of its item.
func listValue(value string) ([]string, error) {
	list := strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	var items []string
	for _, item := range strings.Split(list, ",") {
		item = strings.TrimSpace(item)
		if strings.HasPrefix(item, `"`) {
			unquoted, err := strconv.Unquote(item)
			if err != nil {
				return nil, fmt.Errorf("the list %s holds %s, which starts with a quote but is no quoted string", value, item)
			}
			item = unquoted
		}
		if item != "" {
			items = append(items, item)
		}
	}
	return items, nil
}

// rulesGoPlatform is a platform of rules_go's own: a cross build, as a go_test's goos and goarch
// attributes make one.
var rulesGoPlatform = regexp.MustCompile(`//go/toolchain:([a-z0-9]+)_([a-z0-9]+?)(_cgo)?$`)

// goPlatform is the GOOS, GOARCH and cgo of a configuration on the runner of goos/goarch: the host
// platform is the runner's, with cgo on (rules_go's default where a C toolchain is found) unless
// the configuration is pure.
func (c buildConfig) goPlatform(goos, goarch string) (string, string, bool, error) {
	switch {
	case c.Platform == "" || strings.HasSuffix(c.Platform, "//tools:host_platform") || strings.HasSuffix(c.Platform, "//host:host") || strings.HasSuffix(c.Platform, "//host"):
		return goos, goarch, !c.Pure, nil
	}
	if m := rulesGoPlatform.FindStringSubmatch(c.Platform); m != nil {
		return m[1], m[2], m[3] != "" && !c.Pure, nil
	}
	return "", "", false, fmt.Errorf("the platform %s is no host platform and no rules_go platform, so this program cannot say which GOOS and GOARCH it builds", c.Platform)
}

// compiledByBazel finds Go sources compiled by the required configuration's top targets.
// It follows configured edges, including transitions, but stops at source-only rules.
// It calls found only when the source's build constraint holds in its configured target.
func compiledByBazel(run configurationRun, top, closure *cqueryOutput, match func(file string, ctx goContext) (bool, error), found func(file, target string, ctx goContext)) error {
	type key struct{ label, checksum string }
	index := map[key]int{}
	for i, r := range closure.Results {
		if r.Target.Type == "RULE" {
			index[key{r.Target.Rule.Name, r.Configuration.Checksum}] = i
		}
	}
	configs, err := closure.configs()
	if err != nil {
		return fmt.Errorf("%s: %v", run.Name, err)
	}
	seen := map[key]bool{}
	var queue []key
	for _, r := range top.Results {
		if r.Target.Type != "RULE" {
			continue
		}
		k := key{r.Target.Rule.Name, r.Configuration.Checksum}
		if _, ok := index[k]; !ok {
			return fmt.Errorf("%s: the closure query holds no %s in configuration %s, a top target", run.Name, k.label, k.checksum)
		}
		if !seen[k] {
			seen[k] = true
			queue = append(queue, k)
		}
	}
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		rule := closure.Results[index[k]].Target.Rule
		if compilesSrcs[rule.RuleClass] {
			config, ok := configs[k.checksum]
			if !ok {
				return fmt.Errorf("%s: the output holds no configuration %s of %s", run.Name, k.checksum, k.label)
			}
			goos, goarch, cgo, err := config.goPlatform(run.GOOS, run.GOARCH)
			if err != nil {
				return fmt.Errorf("%s: %s: %v", run.Name, k.label, err)
			}
			ctx := goContext{GOOS: goos, GOARCH: goarch, Cgo: cgo, Tags: config.Tags, Race: config.Race}
			// An embedded go_source contributes sources only to this real compiler. A
			// standalone source provider has no compile action and is stopped below.
			sourceRules := []int{index[k]}
			providers := map[int]bool{index[k]: true}
			for position := 0; position < len(sourceRules); position++ {
				sourceRule := closure.Results[sourceRules[position]].Target.Rule
				for _, attr := range sourceRule.Attribute {
					if attr.Name == "embed" {
						for _, label := range attr.StringListValue {
							for _, input := range sourceRule.ConfiguredRuleInput {
								next := key{input.Label, input.ConfigurationChecksum}
								i, ok := index[next]
								if input.Label == label && ok && closure.Results[i].Target.Rule.RuleClass == "go_source" && !providers[i] {
									providers[i] = true
									sourceRules = append(sourceRules, i)
								}
							}
						}
					}
					if attr.Name != "srcs" {
						continue
					}
					for _, src := range attr.StringListValue {
						file, ok := labelPath(src)
						if !ok || !strings.HasSuffix(file, ".go") {
							continue
						}
						ok, err := match(file, ctx)
						if err != nil {
							return fmt.Errorf("%s: %s: %v", run.Name, k.label, err)
						}
						if ok {
							found(file, k.label, ctx)
						}
					}
				}
				if position > 0 {
					for _, input := range sourceRule.ConfiguredRuleInput {
						next := key{input.Label, input.ConfigurationChecksum}
						if _, ok := index[next]; ok && !seen[next] {
							seen[next] = true
							queue = append(queue, next)
						}
					}
				}
			}
		}
		if rule.RuleClass == "go_srcs" || rule.RuleClass == "go_srcs_for_platform" || rule.RuleClass == "go_source" {
			continue
		}
		for _, input := range rule.ConfiguredRuleInput {
			next := key{input.Label, input.ConfigurationChecksum}
			if _, ok := index[next]; ok && !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return nil
}

// compilesSrcs is the rules_go rules whose srcs a build of them compiles.
var compilesSrcs = map[string]bool{"go_library": true, "go_test": true, "go_binary": true}

// labelPath is the path from the root of a source file of the main repository: //a/b:c/d.go is
// a/b/c/d.go.
func labelPath(label string) (string, bool) {
	if !strings.HasPrefix(label, "//") {
		return "", false
	}
	pkg, name, ok := strings.Cut(label[2:], ":")
	if !ok {
		return "", false
	}
	if pkg == "" {
		return name, true
	}
	return pkg + "/" + name, true
}
