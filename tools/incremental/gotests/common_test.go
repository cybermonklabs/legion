package main

import "testing"

// For each change after which people would most often get an old result, one test. CI runs those whose name begins with TestRunsAgainAfter
// (README.md).

func TestRunsAgainAfterAnEditToCodeThatItRuns(t *testing.T) {
	doubt{
		files:  map[string]string{"p.go": helped, "p_test.go": answers},
		test:   "TestAnswer",
		sees:   editing("p.go", `return "one"`, `return "two"`),
		engine: true,
	}.runs(t, share{0, 2})
}

func TestRunsAgainAfterAnEditToAFileThatItReads(t *testing.T) {
	doubt{
		files: map[string]string{"testdata/words.txt": "one", "p_test.go": `package project

import (
	"os"
	"testing"
)

func TestReads(t *testing.T) {
	if words, err := os.ReadFile("testdata/words.txt"); err != nil || string(words) != "one" {
		t.Fatalf("%q, %v", words, err)
	}
}
`},
		test:   "TestReads",
		sees:   writing("testdata/words.txt", "two"),
		engine: true,
	}.runs(t, share{0, 2})
}

func TestRunsAgainAfterANewFileInADirectoryThatItLists(t *testing.T) {
	doubt{
		files: map[string]string{"testdata/a.txt": "a", "p_test.go": `package project

import (
	"os"
	"testing"
)

func TestLists(t *testing.T) {
	if files, err := os.ReadDir("testdata"); err != nil || len(files) != 1 {
		t.Fatalf("%v, %v", files, err)
	}
}
`},
		test:   "TestLists",
		sees:   writing("testdata/b.txt", "b"),
		engine: true,
	}.runs(t, share{0, 2})
}

func TestRunsAgainAfterAnotherValueOfAVariableThatItReads(t *testing.T) {
	doubt{
		files: map[string]string{"p_test.go": `package project

import (
	"os"
	"testing"
)

func TestVariable(t *testing.T) {
	if word := os.Getenv("PROJECT_WORD"); word != "one" {
		t.Fatal(word)
	}
}
`},
		env:    []string{"PROJECT_WORD=one"},
		test:   "TestVariable",
		sees:   func(h *host) { h.env = append(h.env, "PROJECT_WORD=two") },
		engine: true,
	}.runs(t, share{0, 2})
}

func TestRunsAgainAfterAnotherVersionOfAModuleThatItUses(t *testing.T) {
	doubt{
		files: map[string]string{
			"go.mod": module + "\nrequire example.com/other v1.0.0\n",
			"p_test.go": `package project

import (
	"testing"

	"example.com/other"
)

func TestAnswer(t *testing.T) {
	if answer := other.Answer(); answer != 42 {
		t.Fatal(answer)
	}
}
`,
		},
		make: func(h *host) {
			const mod = "module example.com/other\n\ngo 1.24\n"
			h.proxy("example.com/other", "v1.0.0", map[string]string{"go.mod": mod, "other.go": "package other\n\nfunc Answer() int { return 42 }\n"})
			first := h.variable("GOPROXY")
			h.proxy("example.com/other", "v1.1.0", map[string]string{"go.mod": mod, "other.go": "package other\n\nfunc Answer() int { return 43 }\n"})
			h.env = append(h.env, "GOPROXY="+first+","+h.variable("GOPROXY"))
			h.goTest("TestAnswer")
		},
		test: "TestAnswer",
		sees: func(h *host) {
			h.edit("go.mod", "v1.0.0", "v1.1.0")
			// The go command puts the new version into go.sum, as after go get.
			h.goTest("TestAnswer")
		},
		engine: true,
	}.runs(t, share{0, 2})
}
