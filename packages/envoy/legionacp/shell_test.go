package legionacp_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/stretchr/testify/require"
)

func TestTheReportOfACommand(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/fixtures/shell-command-reports.json")
	require.NoError(t, err)
	var rows []struct {
		Name, Line, Report string
		Ended              legionacp.ShellResult
	}
	require.NoError(t, json.Unmarshal(raw, &rows))
	require.NotEmpty(t, rows)
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) { require.Equal(t, row.Report, row.Ended.Report(row.Line)) })
	}
	long := strings.Repeat("é", legionacp.ShellOutputMost)
	require.Equal(t, "!x\n\n```\n"+long+"\n```\n\nThe output was cut at 8000 characters.",
		legionacp.ShellResult{Output: long, ExitCode: new(0), Ended: "exit"}.Report("!x"))
	require.Equal(t, "!x\n\n```\n[31mred\tb\n```",
		legionacp.ShellResult{Output: "\x1b[31mred\tb\r\n", ExitCode: new(0), Ended: "exit"}.Report("!x"))
}
