package junit

import (
	"slices"
	"strings"
	"testing"
)

func TestElementIdentity(t *testing.T) {
	t.Parallel()
	const bindings = ` xmlns="urn:report" xmlns:alias="urn:report" xmlns:foreign="urn:foreign"`
	const good = `<testcase name="good"/>`
	const bad = `<testcase name="bad"><failure/></testcase>`
	const hiddenFailure = `<failure/>`

	wrap := func(name, attrs, content string) string {
		return "<" + name + attrs + ">" + content + "</" + name + ">"
	}
	const tag = "{{element}}"
	suiteList := wrap(tag, bindings, wrap("testsuite", "", good))
	suite := wrap("testsuites", bindings, wrap(tag, "", good))
	testcase := wrap("testsuite", bindings, wrap(tag, ` name="good"`, ""))
	metadata := wrap("testsuite", bindings, wrap(tag, "", bad)+good)
	outcome := wrap("testsuite", bindings, wrap("testcase", ` name="good"`, wrap(tag, "", "")))
	fixtures := map[string]struct{ report, status string }{
		"testsuites":   {suiteList, "PASSED"},
		"testsuite":    {suite, "PASSED"},
		"testcase":     {testcase, "PASSED"},
		"properties":   {metadata, "PASSED"},
		"system-out":   {metadata, "PASSED"},
		"system-err":   {metadata, "PASSED"},
		"failure":      {outcome, "FAILED"},
		"error":        {outcome, "FAILED"},
		"skipped":      {outcome, "SKIPPED"},
		"disabled":     {outcome, "SKIPPED"},
		"flakyfailure": {outcome, "PASSED"},
		"flakyerror":   {outcome, "PASSED"},
		"rerunfailure": {outcome, "FAILED"},
		"rerunerror":   {outcome, "FAILED"},
	}
	for name := range elementKinds {
		if _, ok := fixtures[name]; !ok {
			t.Errorf("no independent fixture for JUnit element %q", name)
		}
	}
	for name, fixture := range fixtures {
		t.Run(name, func(t *testing.T) {
			for _, variant := range []string{name, strings.ToUpper(name)} {
				t.Run(variant, func(t *testing.T) {
					valid := strings.ReplaceAll(fixture.report, tag, "alias:"+variant)
					cases, err := Parse([]byte(valid))
					want := []Case{{Name: "good", Status: fixture.status, Retried: elementKinds[name] == recoveredRetryElement}}
					if err != nil || !slices.Equal(cases, want) {
						t.Errorf("same-URI alias read %+v, %v; want %+v", cases, err, want)
					}

					foreignTag := "foreign:" + variant
					for _, scoped := range []struct{ scope, report string }{
						{"suite", wrap("testsuite", bindings, wrap(foreignTag, ` name="hidden"`, bad)+good)},
						{"case", wrap("testsuite", bindings, wrap("testcase", ` name="bad"`, wrap(foreignTag, ` name="hidden"`, hiddenFailure))+good)},
					} {
						cases, err := Parse([]byte(scoped.report))
						if scoped.scope == "case" && (name == "failure" || name == "error" || name == "skipped" || name == "disabled") {
							want := []Case{{Name: "bad", Status: fixture.status}, {Name: "good", Status: "PASSED"}}
							if err != nil || !slices.Equal(cases, want) {
								t.Errorf("foreign %s read %+v, %v; want %+v", name, cases, err, want)
							}
							continue
						}
						if len(cases) != 0 || err == nil || !strings.Contains(err.Error(), "urn:foreign") {
							t.Errorf("foreign %s element read %+v, %v; want an unreadable report naming the foreign namespace", scoped.scope, cases, err)
						}
					}
				})
			}
		})
	}
}
