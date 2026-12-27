package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
	"mvdan.cc/sh/v3/syntax/typedjson"
)

const everyNode = `#!/usr/bin/env bash
# a comment
declare -A seen=([key]=value [other]="$HOME") list=(one two)
export NAME='single' OTHER=$'ansi\n' THIRD=$"locale"
plain+=more; seen[$key]=1
run() { local each; for each in "$@" ; do echo "${each%.sh}" "${each/a/b}" "${each:1:2}" "${#each}" "${!each}" "${each^^}"; done; }
function other { for ((i = 0; i < 3; i++)); do ((i % 2 == 0)) && continue; done; }
if [[ -f $1 && ! ( $1 == *.sh || $1 =~ ^a ) ]]; then :; elif test -n "$2"; then :; else :; fi
while read -r line; do break; done < <(sort "$1") 2>&1 &
until false; do :; done || ! true | cat
case "$1" in a | b) echo é ;; *) ;& esac
(cd / && pwd) >"$out" <<<"here"
cat <<-'END' | tee
	text <&>
	END
value=$((-x + (y << 2) ? 1 : 2)) old=$[1 + 1] ticks=` + "`date`" + ` sub=$(<file)
let "a = 1" b++
time -p sleep 0
coproc NAMED { cat; }
echo @(a|b) {1..3} \
  "$((a, b))"
select pick in a b; do :; done
`

func TestTheTreeIsTypedjsonsWithOnlyThePositionsTheScanReads(t *testing.T) {
	kinds := map[string]bool{}
	node, err := syntax.NewParser(syntax.KeepComments(true), syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(everyNode), "")
	if err != nil {
		t.Fatal(err)
	}
	syntax.Walk(node, func(each syntax.Node) bool {
		if each != nil {
			kinds[reflect.TypeOf(each).Elem().Name()] = true
		}
		return true
	})
	want := strings.Fields("ArithmCmd ArithmExp ArrayElem ArrayExpr Assign BinaryArithm BinaryCmd BinaryTest Block CStyleLoop CallExpr CaseClause CaseItem CmdSubst Comment CoprocClause DblQuoted DeclClause ExtGlob File ForClause FuncDecl IfClause LetClause Lit ParamExp ParenArithm ParenTest ProcSubst Redirect SglQuoted Stmt Subshell TestClause TimeClause UnaryArithm UnaryTest WhileClause Word WordIter")
	if got := slices.Sorted(maps.Keys(kinds)); !slices.Equal(got, want) {
		t.Fatalf("the script holds the node kinds\n%v\nwant\n%v", got, want)
	}
	var library bytes.Buffer
	if err := typedjson.Encode(&library, node); err != nil {
		t.Fatal(err)
	}
	expected := withReadPositions(decoded(t, library.Bytes()))
	if got := answers(t, everyNode)[0]["tree"]; !reflect.DeepEqual(got, expected) {
		gotText, _ := json.MarshalIndent(got, "", " ")
		wantText, _ := json.MarshalIndent(expected, "", " ")
		t.Errorf("the tree is\n%s\nwant\n%s", gotText, wantText)
	}
}

func TestEachScriptHasItsAnswerInItsPlace(t *testing.T) {
	scripts := []string{"echo first", "if", ""}
	for at := range 200 {
		scripts = append(scripts, fmt.Sprintf("echo later%d", at))
	}
	got := answers(t, scripts...)
	if len(got) != len(scripts) {
		t.Fatalf("%d answers to %d scripts", len(got), len(scripts))
	}
	for at, script := range scripts {
		_, failed := got[at]["error"]
		if want := at == 1; failed != want {
			t.Errorf("script %d, %q: failed %v, want %v: %v", at, script, failed, want, got[at])
		}
		word := strings.TrimPrefix(script, "echo ")
		if text, _ := json.Marshal(got[at]); word != script && !bytes.Contains(text, []byte(`"`+word+`"`)) {
			t.Errorf("answer %d is %s, want the tree of %q", at, text, script)
		}
	}
}

func answers(t *testing.T, scripts ...string) []map[string]any {
	t.Helper()
	input, err := json.Marshal(scripts)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := printTrees(bytes.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	var found []map[string]any
	for line := range bytes.Lines(output.Bytes()) {
		found = append(found, decoded(t, line).(map[string]any))
	}
	return found
}

func decoded(t *testing.T, text []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(text, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func withReadPositions(value any) any {
	switch value := value.(type) {
	case []any:
		for at := range value {
			value[at] = withReadPositions(value[at])
		}
	case map[string]any:
		for name, held := range value {
			position, ok := held.(map[string]any)
			if _, column := position["Col"]; !ok || !column {
				value[name] = withReadPositions(held)
				continue
			}
			switch name {
			case "Pos":
				value[name] = map[string]any{"Offset": position["Offset"], "Line": position["Line"]}
			case "End":
				value[name] = map[string]any{"Offset": position["Offset"]}
			default:
				delete(value, name)
			}
		}
	}
	return value
}
