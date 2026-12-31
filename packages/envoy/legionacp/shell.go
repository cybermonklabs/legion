package legionacp

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// ShellOutputMost is how many characters of a command's output the launcher keeps, and ShellLongest
	// how long a command may run.
	ShellOutputMost = 8000
	ShellLongest    = 120 * time.Second
)

// ShellEnded says how a person's shell command ended. The answer to _session/shell and the line
// _shell_ended carry it. Ended is "exit", "limit", "closing" or "unknown".
type ShellEnded struct {
	Output   string `json:"output"`
	ExitCode *int   `json:"exitCode"`
	Ended    string `json:"ended"`
}

// Report is the text that answers the person who wrote line. Dispatch joins it to the command's line in
// the conversation by isShellCommandReport of packages/contracts/src/agent-stream.ts, so its form is that
// of SHELL_COMMAND_REPORT_TEXT there; fixtures/shell-command-reports.json keeps the two equal.
func (e ShellEnded) Report(line string) string {
	parts := []string{line, "The command printed nothing."}
	output := strings.TrimRightFunc(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, e.Output), unicode.IsSpace)
	if output != "" {
		fence := "```"
		for strings.Contains(output, fence) {
			fence += "`"
		}
		parts[1] = fence + "\n" + output + "\n" + fence
	}
	if utf8.RuneCountInString(e.Output) >= ShellOutputMost {
		parts = append(parts, fmt.Sprintf("The output was cut at %d characters.", ShellOutputMost))
	}
	switch {
	case e.Ended == "limit":
		parts = append(parts, fmt.Sprintf("The command was stopped after %d ms.", ShellLongest.Milliseconds()))
	case e.Ended != "exit":
		parts = append(parts, "The command was stopped.")
	case e.ExitCode != nil && *e.ExitCode != 0:
		parts = append(parts, fmt.Sprintf("The command ended with exit status %d.", *e.ExitCode))
	}
	return strings.Join(parts, "\n\n")
}
