package repositoryinputs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
)

func TestMain(m *testing.M) { testcheckout.Main(m, "inputs_test.go") }

func put(t *testing.T, root, name, text string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T, attrs, call, held string) string {
	t.Helper()
	root := t.TempDir()
	put(t, root, "MODULE.bazel", "r = use_repo_rule(\"//bazel:rule.bzl\", \"r\")\nr(name=\"r\", "+call+")\n")
	put(t, root, "bazel/rule.bzl", "r = repository_rule(implementation=_impl, attrs={"+attrs+"})\n")
	put(t, root, "bazel/BUILD.bazel", "repository_inputs(name=\"repository_inputs\")\n")
	put(t, root, "bazel/repository_inputs.bzl", "REPOSITORY_INPUTS={\"r\":"+held+"}\n")
	return root
}

func wantCounts(t *testing.T, root string, repos, labels int) {
	t.Helper()
	r, l, err := Check(root)
	if err != nil || r != repos || l != labels {
		t.Fatalf("Check = (%d, %d, %v), want (%d, %d, nil)", r, l, err, repos, labels)
	}
}

func wantError(t *testing.T, root string, parts ...string) {
	t.Helper()
	_, _, err := Check(root)
	if err == nil {
		t.Fatalf("Check accepted the planted fault; want error naming %q", parts)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("Check error %q does not name %q", err, part)
		}
	}
	t.Log(err)
}

func TestMissingDefaultLockIsRefused(t *testing.T) {
	root := fixture(t, `"lock": attr.label(default=Label("//bazel:lock.json"))`, "", `[]`)
	wantError(t, root, "r:", "missing", "//bazel:lock.json")
}

func TestExplicitLabelAndLabelListAreHeld(t *testing.T) {
	root := fixture(t, `"lock": attr.label(), "patches": attr.label_list(default=["//bazel:default.patch"])`,
		`lock="//bazel:lock.json", patches=["//bazel:change.patch", "@external//:patch"]`, `["//bazel:lock.json", "//bazel:change.patch"]`)
	wantCounts(t, root, 1, 2)
	put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":["//bazel:default.patch"]}`)
	wantError(t, root, "r:", "missing [//bazel:change.patch //bazel:lock.json]", "unexpected [//bazel:default.patch]")
}

func TestLabelDictionaryKeysAndRelativeDefaults(t *testing.T) {
	attrs := `"files": attr.label_keyed_string_dict(default={":lock.json": "value"})`
	root := fixture(t, attrs, "", `["//bazel:lock.json"]`)
	wantCounts(t, root, 1, 1)
	root = fixture(t, attrs, `files={"@//:root.json": "value", "@@//bazel:other.json": "value"}`, `["//:root.json", "//bazel:other.json"]`)
	wantCounts(t, root, 1, 2)
}

func TestNewLabelDefaultCannotBeIgnored(t *testing.T) {
	root := fixture(t, `"lock": attr.label(default="//bazel:old.json")`, "", `["//bazel:old.json"]`)
	wantCounts(t, root, 1, 1)
	put(t, root, "bazel/rule.bzl", `r=repository_rule(implementation=_impl, attrs={"lock":attr.label(default="//bazel:old.json"), "new":attr.label(default="//bazel:new.json")})`)
	wantError(t, root, "r:", "missing", "//bazel:new.json")
}

func TestUnknownRuleDeclarationIsNotACleanScan(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "bazel/rule.bzl", "r=make_rule()\n")
	wantError(t, root, "//bazel:rule.bzl", "r is not a repository_rule")
}

func TestEmptyModuleIsNotACleanScan(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `module(name="empty")`)
	wantError(t, root, "no use_repo_rule")
}

func TestARepositoryCannotTakeAnotherRepositoriesLock(t *testing.T) {
	root := fixture(t, `"lock":attr.label()`, "", `[]`)
	put(t, root, "MODULE.bazel", "r=use_repo_rule(\"//bazel:rule.bzl\",\"r\")\nr(name=\"first\",lock=\"//:first.json\")\nr(name=\"second\",lock=\"//:second.json\")\n")
	put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"first":["//:first.json","//:second.json"],"second":["//:second.json"]}`)
	wantError(t, root, "first:", "unexpected [//:second.json]")
}

func TestRepositoryLabelDependenciesIncludeTheirOwnInputs(t *testing.T) {
	root := fixture(t, `"lock":attr.label()`, "", `[]`)
	put(t, root, "MODULE.bazel", "r=use_repo_rule(\"//bazel:rule.bzl\",\"r\")\nr(name=\"provider\",lock=\"//:provider.json\")\nr(name=\"consumer\",lock=\"@provider//:output\")\n")
	put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"provider":["//:provider.json"],"consumer":["//:provider.json"]}`)
	wantCounts(t, root, 2, 1)
}

func TestRepositoryNamesMustMatch(t *testing.T) {
	root := fixture(t, `"lock":attr.label(default="//:lock.json")`, "", `["//:lock.json"]`)
	put(t, root, "MODULE.bazel", "r=use_repo_rule(\"//bazel:rule.bzl\",\"r\")\nr(name=\"r\")\nr(name=\"new_repo\")\n")
	wantError(t, root, "missing repositories [new_repo]", "//:lock.json")
}

func TestAssignedRepositoryInvocationCannotHideInputs(t *testing.T) {
	root := fixture(t, `"lock":attr.label()`, "", `[]`)
	put(t, root, "MODULE.bazel", `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
x = r(name = "hidden", lock = "//:hidden.lock")
`)
	wantError(t, root, "hidden", "//:hidden.lock")
	put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":[],"hidden":["//:hidden.lock"]}`)
	wantCounts(t, root, 2, 1)
}

func TestRepositoryInputs(t *testing.T) {
	root := os.Getenv("REPOSITORY_INPUTS_ROOT")
	if root == "" {
		root = "../../.."
	}
	repos, labels, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("repository-inputs: %d per-repository input sets; all %d local input labels are held", repos, labels)
}

func TestDeclaredInputsMustBeAList(t *testing.T) {
	root := fixture(t, `"lock":attr.label(default="//:lock.json")`, "", `("//:lock.json",)`)
	wantError(t, root, "r:", "repository inputs must be a label list")
}

func TestParenthesizedInvocationCannotHideARepository(t *testing.T) {
	for _, invocation := range []string{
		`(r(name="second", lock="//:second.json"))`,
		`((r))(name="second", lock="//:second.json")`,
	} {
		t.Run(invocation, func(t *testing.T) {
			root := fixture(t, `"lock":attr.label()`, "", `[]`)
			put(t, root, "MODULE.bazel", "r=use_repo_rule(\"//bazel:rule.bzl\",\"r\")\nr(name=\"first\",lock=\"//:first.json\")\n"+invocation+"\n")
			put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"first":["//:first.json"]}`)
			wantError(t, root, "missing repositories [second]", "//:second.json")
		})
	}
}

func TestGroupingDoesNotChangeRepositoryInputs(t *testing.T) {
	for _, tc := range []struct {
		name, file, text string
	}{
		{"binding", "MODULE.bazel", "r=((use_repo_rule(\"//bazel:rule.bzl\",\"r\")))\nr(name=\"r\")"},
		{"binding callee", "MODULE.bazel", "r=((use_repo_rule))(\"//bazel:rule.bzl\",\"r\")\nr(name=\"r\")"},
		{"invocation", "MODULE.bazel", "r=use_repo_rule(\"//bazel:rule.bzl\",\"r\")\n((r(name=\"r\")))"},
		{"invocation callee", "MODULE.bazel", "r=use_repo_rule(\"//bazel:rule.bzl\",\"r\")\n((r))(name=\"r\")"},
		{"declaration", "bazel/rule.bzl", `r=((repository_rule(implementation=_impl,attrs={"lock":attr.label(default="//bazel:lock.json")})))`},
		{"declaration callee", "bazel/rule.bzl", `r=((repository_rule))(implementation=_impl,attrs={"lock":attr.label(default="//bazel:lock.json")})`},
		{"attrs dictionary", "bazel/rule.bzl", `r=repository_rule(implementation=_impl,attrs=(({"lock":attr.label(default="//bazel:lock.json")})))`},
		{"attribute", "bazel/rule.bzl", `r=repository_rule(implementation=_impl,attrs={"lock":((attr.label(default="//bazel:lock.json")))})`},
		{"attribute callee", "bazel/rule.bzl", `r=repository_rule(implementation=_impl,attrs={"lock":((attr.label))(default="//bazel:lock.json")})`},
		{"attribute namespace", "bazel/rule.bzl", `r=repository_rule(implementation=_impl,attrs={"lock":((attr)).label(default="//bazel:lock.json")})`},
		{"Label callee", "bazel/rule.bzl", `r=repository_rule(implementation=_impl,attrs={"lock":attr.label(default=((Label))("//bazel:lock.json"))})`},
		{"BUILD call", "bazel/BUILD.bazel", `((repository_inputs(name="repository_inputs")))`},
		{"BUILD callee", "bazel/BUILD.bazel", `((repository_inputs))(name="repository_inputs")`},
		{"declared dictionary", "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS=(({"r":(["//bazel:lock.json"])}))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, `"lock":attr.label(default="//bazel:lock.json")`, "", `["//bazel:lock.json"]`)
			put(t, root, tc.file, tc.text)
			wantCounts(t, root, 1, 1)
		})
	}
}

func TestRepositoryRuleAcceptsPositionalImplementation(t *testing.T) {
	root := fixture(t, "", "", `["//bazel:lock.json"]`)
	put(t, root, "bazel/rule.bzl", `r=repository_rule(_impl,attrs={"lock":attr.label(default="//bazel:lock.json")})`)
	wantCounts(t, root, 1, 1)
}

func TestRepositoryInvocationsRejectPositionalArguments(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", "r=use_repo_rule(\"//bazel:rule.bzl\",\"r\")\nr(_impl,name=\"r\")")
	wantError(t, root, "r:", "repository arguments must include a literal name")
}

func TestRepositoryRuleRejectsExtraPositionalArguments(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "bazel/rule.bzl", `r=repository_rule(_impl,{},attrs={})`)
	wantError(t, root, "repository arguments must include a literal name")
}

func TestLabelAliasesInsideContainersAreResolved(t *testing.T) {
	t.Run("default list", func(t *testing.T) {
		root := fixture(t, "", "", `["//bazel:lock.json"]`)
		put(t, root, "bazel/rule.bzl", "LOCK=\"//bazel:lock.json\"\nr=repository_rule(implementation=_impl,attrs={\"files\":attr.label_list(default=[LOCK])})")
		wantCounts(t, root, 1, 1)
	})
	for _, call := range []string{`files=[LOCK]`, `files={LOCK:"value"}`} {
		t.Run(call, func(t *testing.T) {
			kind := "label_list"
			if strings.Contains(call, "{") {
				kind = "label_keyed_string_dict"
			}
			root := fixture(t, `"files":attr.`+kind+`()`, "", `["//bazel:lock.json"]`)
			put(t, root, "MODULE.bazel", "LOCK=\"//bazel:lock.json\"\nr=use_repo_rule(\"//bazel:rule.bzl\",\"r\")\nr(name=\"r\","+call+")")
			wantCounts(t, root, 1, 1)
		})
	}
}

func TestFalseLikeLabelValuesHaveTheLabelType(t *testing.T) {
	root := fixture(t, `"lock":attr.label(default=None)`, "", `[]`)
	wantCounts(t, root, 1, 0)
	for _, value := range []string{`False`, `0`, `[]`, `()`, `{}`} {
		t.Run(value, func(t *testing.T) {
			root := fixture(t, `"lock":attr.label(default=`+value+`)`, "", `[]`)
			wantError(t, root, "r:", "label is not a string")
		})
	}
}

func TestEmptyLabelStringsAreInvalid(t *testing.T) {
	root := fixture(t, `"lock":attr.label(default="")`, "", `[]`)
	wantError(t, root, "r:", "label is empty")
	root = fixture(t, `"lock":attr.label()`, `lock=""`, `[]`)
	wantError(t, root, "r:", "label is empty")
}

func TestRootPackageDefaultsUseTheRootPackage(t *testing.T) {
	root := fixture(t, "", "", `["//:lock.json"]`)
	put(t, root, "MODULE.bazel", "r=use_repo_rule(\"//:rule.bzl\",\"r\")\nr(name=\"r\")")
	put(t, root, "rule.bzl", `r=repository_rule(implementation=_impl,attrs={"lock":attr.label(default=":lock.json")})`)
	wantCounts(t, root, 1, 1)
	put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":["//.:lock.json"]}`)
	wantError(t, root, "missing [//:lock.json]", "unexpected [//.:lock.json]")
}

func TestAModuleOverridePatchMustBeMapped(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.module_override(path = "github.com/a/b/v2", patches = ["//patches:p.patch"])
`)
	wantError(t, root, "com_github_a_b_v2", "//patches:p.patch")
	put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":[],"com_github_a_b_v2":["//patches:p.patch"]}`)
	wantCounts(t, root, 2, 1)
}

// Bazel declares http_archive in @bazel_tools, which no file of the checkout holds, so the check
// knows its file attributes itself: an archive's patches and BUILD file are its inputs, and one
// with neither has none.
func TestBazelsHTTPArchiveHoldsItsPatchesAndBuildFile(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
http_archive = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")
http_archive(name = "plain", urls = ["https://example.com/a.tar.gz"], build_file_content = "")
http_archive(name = "patched", urls = ["https://example.com/b.tar.gz"], build_file = "//third_party:b.BUILD", patches = ["//patches:b.patch"])
`)
	wantError(t, root, "missing repositories [patched plain]", "//patches:b.patch", "//third_party:b.BUILD")
	put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":[],"plain":[],"patched":["//patches:b.patch","//third_party:b.BUILD"]}`)
	wantCounts(t, root, 3, 2)
}

// A repository rule another module declares has attributes no file of the checkout shows, so the
// check refuses it rather than counting it as a rule that reads nothing.
func TestAnotherModulesRepositoryRuleIsRefused(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
other = use_repo_rule("@other//:rules.bzl", "other")
other(name = "o")
`)
	wantError(t, root, "@other//:rules.bzl", "local file or one of Bazel's own http rules")
}

// A single_version_override's patches change the module's own repository, named as its bazel_dep
// names it.
func TestAModuleVersionOverridePatchMustBeMapped(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
bazel_dep(name = "rules_x", version = "1.0")
bazel_dep(name = "rules_y", version = "2.0", repo_name = "y")
single_version_override(module_name = "rules_x", patches = ["//patches:x.patch"])
single_version_override(module_name = "rules_y", patches = ["//patches:y.patch"], patch_strip = 1)
`)
	wantError(t, root, "missing repositories [rules_x y]", "//patches:x.patch", "//patches:y.patch")
	put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":[],"rules_x":["//patches:x.patch"],"y":["//patches:y.patch"]}`)
	wantCounts(t, root, 3, 2)
	put(t, root, "MODULE.bazel", `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
single_version_override(module_name = "rules_z", patches = ["//patches:z.patch"])
`)
	wantError(t, root, "single_version_override", "rules_z", "names no bazel_dep")
}

func TestGoModuleOverrideUsesGazellesRepositoryName(t *testing.T) {
	for _, tc := range []struct {
		name, override, want, wrong string
	}{
		{
			name:     "consecutive punctuation",
			override: `go_deps.module_override(path = "github.com/a/b--c", patches = ["//patches:p.patch"])`,
			want:     "com_github_a_b__c",
			wrong:    "com_github_a_b_c",
		},
		{
			name:     "explicit repo_name",
			override: `go_deps.module_override(path = "github.com/a/b--c", repo_name = "chosen", patches = ["//patches:p.patch"])`,
			want:     "chosen",
			wrong:    "com_github_a_b__c",
		},
		{
			name:     "empty repo_name",
			override: `go_deps.module_override(path = "github.com/a/b--c", repo_name = "", patches = ["//patches:p.patch"])`,
			want:     "com_github_a_b__c",
			wrong:    "com_github_a_b_c",
		},
		{
			name:     "assigned repo_name",
			override: "chosen_name = \"Custom_Name\"\ngo_deps.module_override(path = \"github.com/a/b--c\", repo_name = chosen_name, patches = [\"//patches:p.patch\"])",
			want:     "Custom_Name",
			wrong:    "com_github_a_b__c",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			module := `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
` + tc.override + "\n"

			t.Run("ReadModule", func(t *testing.T) {
				root := fixture(t, "", "", `[]`)
				put(t, root, "MODULE.bazel", module)
				got, err := ReadModule(root)
				if err != nil {
					t.Fatal(err)
				}
				patches := got.Overrides[tc.want]
				if len(got.Overrides) != 1 || len(patches) != 1 || patches[0] != "//patches:p.patch" {
					t.Fatalf("ReadModule overrides = %v, want %s: [//patches:p.patch]", got.Overrides, tc.want)
				}
			})

			t.Run("Check", func(t *testing.T) {
				root := fixture(t, "", "", `[]`)
				put(t, root, "MODULE.bazel", module)
				wantError(t, root, tc.want, "//patches:p.patch")
				put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":[],"`+tc.wrong+`":["//patches:p.patch"]}`)
				wantError(t, root, tc.want, tc.wrong)
				put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":[],"`+tc.want+`":["//patches:p.patch"]}`)
				wantCounts(t, root, 2, 1)
			})
		})
	}
}

func TestAGlobalWorkspaceLabelNeedsNoMapping(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.from_file(go_work = "//:go.work")
`)
	wantCounts(t, root, 1, 0)
}

func TestAWorkspaceLabelInAnUnknownCallIsRefused(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
other = use_extension("@other//:extension.bzl", "other")
other.tag(file = "//:x.json")
`)
	wantError(t, root, "other.tag")
}

func TestUnknownCallRejectsWorkspaceLabelsHeldInContainers(t *testing.T) {
	for _, tc := range []struct {
		name, value, label string
	}{
		{"list", `["//patches:list.patch"]`, "//patches:list.patch"},
		{"tuple", `("//patches:tuple.patch",)`, "//patches:tuple.patch"},
		{"dictionary key", `{"//patches:key.patch": "value"}`, "//patches:key.patch"},
		{"dictionary value", `{"key": "//patches:value.patch"}`, "//patches:value.patch"},
		{"nested containers", `{"key": [("//patches:nested.patch",)]}`, "//patches:nested.patch"},
		{"dictionary relative value", `{"z": ":nested.patch"}`, "//:nested.patch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, "", "", `[]`)
			put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
other = use_extension("@other//:extension.bzl", "other")
FILES = `+tc.value+`
other.tag(files = FILES)
`)
			_, err := ReadModule(root)
			if err == nil || !strings.Contains(err.Error(), "other.tag") || !strings.Contains(err.Error(), tc.label) {
				t.Errorf("ReadModule error = %v, want refusal naming other.tag and %s", err, tc.label)
			}
			wantError(t, root, "other.tag", tc.label)
		})
	}
}

func TestNamedMainRepositoryOverridePatchMustBeMapped(t *testing.T) {
	module := `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.module_override(path = "github.com/a/b", patches = ["@legion//patches:p.patch"])
`
	t.Run("ReadModule returns the local input", func(t *testing.T) {
		root := fixture(t, "", "", `[]`)
		put(t, root, "MODULE.bazel", module)
		got, err := ReadModule(root)
		if err != nil {
			t.Fatal(err)
		}
		patches := got.Overrides["com_github_a_b"]
		if len(patches) != 1 || patches[0] != "//patches:p.patch" {
			t.Fatalf("ReadModule override com_github_a_b = %v, want [//patches:p.patch]", patches)
		}
	})
	t.Run("Check requires the local input", func(t *testing.T) {
		root := fixture(t, "", "", `[]`)
		put(t, root, "MODULE.bazel", module)
		wantError(t, root, "com_github_a_b", "//patches:p.patch")
		put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":[],"com_github_a_b":["//patches:p.patch"]}`)
		wantCounts(t, root, 2, 1)
	})
}

func TestNamedMainRepositoryLabelInUnknownCallIsRefused(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
other = use_extension("@other//:extension.bzl", "other")
other.tag(file = "@legion//patches:p.patch")
`)
	_, err := ReadModule(root)
	if err == nil || !strings.Contains(err.Error(), "other.tag") || !strings.Contains(err.Error(), "patches:p.patch") {
		t.Errorf("ReadModule error = %v, want refusal naming other.tag and patches:p.patch", err)
	}
	wantError(t, root, "other.tag", "patches:p.patch")
}

func TestRelativeWorkspaceLabelsInUnknownCallsAreRefused(t *testing.T) {
	for _, value := range []string{":fix.patch", "fix.patch", "patches/fix.patch", "fix", "patches/fix", "../fix.patch", ":../fix.patch"} {
		t.Run(value, func(t *testing.T) {
			root := fixture(t, "", "", `[]`)
			put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
other = use_extension("@other//:extension.bzl", "other")
other.tag(file = "`+value+`")
`)
			_, err := ReadModule(root)
			if err == nil || !strings.Contains(err.Error(), "other.tag") || !strings.Contains(err.Error(), value) {
				t.Errorf("ReadModule error = %v, want refusal naming other.tag and %s", err, value)
			}
			wantError(t, root, "other.tag", value)
		})
	}
}

func TestRelativeOverridePatchesMustBeMapped(t *testing.T) {
	for _, value := range []string{":p.patch", "p.patch"} {
		t.Run(value, func(t *testing.T) {
			root := fixture(t, "", "", `[]`)
			put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.module_override(path = "github.com/a/b", patches = ["`+value+`"])
`)
			wantError(t, root, "com_github_a_b", "//:p.patch")
			put(t, root, "bazel/repository_inputs.bzl", `REPOSITORY_INPUTS={"r":[],"com_github_a_b":["//:p.patch"]}`)
			wantCounts(t, root, 2, 1)
		})
	}
}

func TestUnsupportedRelativeOverridePatchIsRefused(t *testing.T) {
	for _, value := range []string{"../p.patch", ":../p.patch"} {
		t.Run(value, func(t *testing.T) {
			root := fixture(t, "", "", `[]`)
			put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.module_override(path = "github.com/a/b", patches = ["`+value+`"])
`)
			wantError(t, root, "go_deps.module_override", value)
		})
	}
}

func TestLocalPathOverrideIsRefused(t *testing.T) {
	for _, value := range []string{"../dependency", "vendor/dependency"} {
		t.Run(value, func(t *testing.T) {
			root := fixture(t, "", "", `[]`)
			put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
local_path_override(module_name = "dependency", path = "`+value+`")
`)
			_, err := ReadModule(root)
			if err == nil || !strings.Contains(err.Error(), "local_path_override") || !strings.Contains(err.Error(), value) {
				t.Errorf("ReadModule error = %v, want refusal naming local_path_override and %s", err, value)
			}
			wantError(t, root, "local_path_override", value)
		})
	}
}

func TestUnknownCallRefusesAmbiguousBareRelativeLabels(t *testing.T) {
	for _, tc := range []struct{ name, argument, label string }{
		{"arbitrary field", `value = "fix"`, "//:fix"},
		{"dictionary", `settings = {"mode": "fast"}`, "//:fast"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t, "", "", `[]`)
			put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
other = use_extension("@other//:extension.bzl", "other")
other.tag(`+tc.argument+`)
`)
			_, err := ReadModule(root)
			if err == nil || !strings.Contains(err.Error(), "other.tag") || !strings.Contains(err.Error(), tc.label) {
				t.Errorf("ReadModule error = %v, want refusal naming other.tag and %s", err, tc.label)
			}
			wantError(t, root, "other.tag", tc.label)
		})
	}
}

func TestUnknownCallRefusesUnresolvedValues(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
other = use_extension("@other//:extension.bzl", "other")
FILES = compute_inputs()
other.tag(files = FILES)
`)
	wantError(t, root, "other.tag", "cannot resolve")
}

func TestRecognizedModuleAndGoExtensionMetadataIsNotALabel(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `module(name = "legion")
bazel_dep(name = "rules_go", version = "0.65.0")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
go_sdk = use_extension("@rules_go//go:extensions.bzl", "go_sdk")
go_sdk.from_file(go_work = "go.work")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.from_file(go_work = "//:go.work")
go_deps.gazelle_override(path = "github.com/example/module", directives = ["gazelle:proto disable"])
use_repo(go_deps, "com_github_example_module")
`)
	wantCounts(t, root, 1, 0)
}

func TestRecognizedGoExtensionRefusesUnmappedRelativeFile(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.from_file(go_work = "other.work")
`)
	wantError(t, root, "go_deps.from_file", "//:other.work")
}

func TestUnknownCallAcceptsNonLabelsAndExternalLabels(t *testing.T) {
	root := fixture(t, "", "", `[]`)
	put(t, root, "MODULE.bazel", `module(name = "legion")
r = use_repo_rule("//bazel:rule.bzl", "r")
r(name = "r")
other = use_extension("@other//:extension.bzl", "other")
VALUES = ["ordinary text", "https://example.com/file", "@external//patches:p.patch"]
other.tag(values = VALUES, enabled = True)
`)
	if _, err := ReadModule(root); err != nil {
		t.Fatalf("ReadModule rejected non-label values or an external label: %v", err)
	}
	wantCounts(t, root, 1, 0)
}

func TestGoRepositoryNameIsGazelles(t *testing.T) {
	for _, tc := range []struct{ path, repoName, want string }{
		{"github.com/pganalyze/pg_query_go/v6", "", "com_github_pganalyze_pg_query_go_v6"},
		{"golang.org/x/sync", "", "org_golang_x_sync"},
		{"github.com/a/b--c", "", "com_github_a_b__c"},
		{"GitHub.COM/A/b_-C", "", "com_github_a_b__c"},
		{"github.com/a/b--c", "Custom_Name", "Custom_Name"},
	} {
		t.Run(tc.path+"/"+tc.repoName, func(t *testing.T) {
			if got := goRepositoryName(tc.path, tc.repoName); got != tc.want {
				t.Fatalf("goRepositoryName(%q, %q) = %q, want %q", tc.path, tc.repoName, got, tc.want)
			}
		})
	}
}
