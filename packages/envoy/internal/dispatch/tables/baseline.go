package tables

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strings"
)

// FunctionBaseline holds the foreign-table writes allowed for each SQL function.
type FunctionBaseline map[string][]string

func (b FunctionBaseline) Allows(function, table string) bool {
	return slices.Contains(b[function], table)
}

// ParseFunctionBaseline reads the SQL function form of the owner baseline:
// owner function <name> writes=<table>,…
func ParseFunctionBaseline(r io.Reader) (FunctionBaseline, error) {
	baseline := FunctionBaseline{}
	scanner := bufio.NewScanner(r)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Fields(text)
		if len(fields) != 4 || fields[0] != "owner" || fields[1] != "function" || !strings.HasPrefix(fields[3], "writes=") {
			return nil, fmt.Errorf("line %d: expected owner function <name> writes=<table>,…", line)
		}
		name := fields[2]
		if _, exists := baseline[name]; exists {
			return nil, fmt.Errorf("line %d: duplicate baseline for function %s", line, name)
		}
		writes := strings.Split(strings.TrimPrefix(fields[3], "writes="), ",")
		slices.Sort(writes)
		if writes[0] == "" || len(slices.Compact(writes)) != len(writes) {
			return nil, fmt.Errorf("line %d: function %s has an empty or repeated table", line, name)
		}
		baseline[name] = writes
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read function baseline: %w", err)
	}
	return baseline, nil
}
