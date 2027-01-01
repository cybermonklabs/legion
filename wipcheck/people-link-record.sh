#!/usr/bin/env bash
# people-link-record.sh LEVEL: prints the record of LEVEL that the code of this tree would hold, one deny to a line as the committed records
set -uo pipefail
cat > packages/envoy/natsgrant/zz_link_record_test.go <<'G'
package natsgrant_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestZZLinkRecord(t *testing.T) {
	var rows []string
	for _, deny := range levelDenies(t) {
		row, err := json.Marshal(deny)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.NewReplacer(`\u003e`, ">", `\u003c`, "<", `\u0026`, "&").Replace(string(row))
		rows = append(rows, "    "+text)
	}
	fmt.Printf("LINK_RECORD_BEGIN\n{\n  \"level\": %s,\n  \"denies\": [\n%s\n  ]\n}\nLINK_RECORD_END\n", os.Getenv("LINK_LEVEL"), strings.Join(rows, ",\n"))
}
G
LINK_LEVEL=$1 go -C packages/envoy test -tags testhooks -count=1 -run '^TestZZLinkRecord$' ./natsgrant -v; r=$?
rm packages/envoy/natsgrant/zz_link_record_test.go; printf 'LINK_RECORD_EXIT %d\n' $r; exit $r
