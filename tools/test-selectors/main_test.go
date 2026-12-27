package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// TestASelectorIsReadAsGoTestReadsIt gives each reading that Go and Python's re do not share, and
// each | that ends no name. A reading that hides a list's stale name, or takes a test that go test
// does not, leaves a test that no target runs unreported.
func TestASelectorIsReadAsGoTestReadsIt(t *testing.T) {
	names := []string{"TestA", "TestB", "TestAB", "Test_B", "TestÉ", "Test["}
	for _, row := range []struct {
		pattern string
		subtest bool
		want    []Alternative
	}{
		{"^(TestA|TestGone)$", false, []Alternative{{"TestA", []string{"TestA"}}, {"TestGone", []string{}}}},
		{"^(Test[A[]|TestGone)$", false, []Alternative{{"Test[A[]", []string{"TestA", "Test["}}, {"TestGone", []string{}}}},
		{"^(Test[]|A]|TestB)$", false, []Alternative{{"Test[]|A]", []string{"TestA"}}, {"TestB", []string{"TestB"}}}},
		{`^(Test\|A|TestB)$`, false, []Alternative{{`Test\|A`, []string{}}, {"TestB", []string{"TestB"}}}},
		{`^(\QTest|A\E|TestB)$`, false, []Alternative{{`\QTest|A\E`, []string{}}, {"TestB", []string{"TestB"}}}},
		{"^Test(A|B)$", false, []Alternative{{"^Test(A|B)$", []string{"TestA", "TestB"}}}},
		{"^(?:TestA|TestB)$", false, []Alternative{{"^(?:TestA|TestB)$", []string{"TestA", "TestB"}}}},
		{"^(?)$", false, []Alternative{{"^(?)$", []string{}}}},
		{"(?i)^testa$|^testb$", false, []Alternative{{"(?i)^testa$", []string{"TestA"}}, {"^testb$", []string{}}}},
		{"^(Test B)$", false, []Alternative{{"Test_B", []string{"Test_B"}}}},
		{`^(Test\w)$`, false, []Alternative{{`Test\w`, []string{"TestA", "TestB"}}}},
		{`^(Test\W)$`, false, []Alternative{{`Test\W`, []string{"TestÉ", "Test["}}}},
		{"^Test[[:alpha:]]$", false, []Alternative{{"^Test[[:alpha:]]$", []string{"TestA", "TestB"}}}},
		{"^(Test[A/B])$", false, []Alternative{{"Test[A/B]", []string{"TestA", "TestB"}}}},
		{"^TestA$/child-1|^TestB$", true, []Alternative{{"^TestA$", []string{"TestA"}}, {"^TestB$", []string{"TestB"}}}},
		{"", false, []Alternative{}},
	} {
		read := answersTo(t, Question{Pattern: row.pattern, Names: names})
		if read.Refused != "" || read.Subtest != row.subtest || !reflect.DeepEqual(read.Alternatives, row.want) {
			t.Errorf("%s is read as %+v, want the subtest %v and %+v", row.pattern, read, row.subtest, row.want)
		}
	}
	for _, pattern := range []string{"^(TestA", `Test\Z`, "TestA|Test["} {
		if read := answersTo(t, Question{Pattern: pattern, Names: names}); read.Refused == "" {
			t.Errorf("%s is read as %+v, want it refused, as go test refuses it", pattern, read)
		}
	}
}

func answersTo(t *testing.T, question Question) Selector {
	t.Helper()
	asked, err := json.Marshal(question)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := answer(bytes.NewReader(asked), &out); err != nil {
		t.Fatalf("%s: %v", question.Pattern, err)
	}
	var read Selector
	if err := json.Unmarshal(out.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	return read
}
