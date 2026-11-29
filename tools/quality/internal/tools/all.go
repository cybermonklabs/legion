package tools

import "github.com/sjawhar/legion/tools/quality/internal/run"

// All returns the report's eight tools in the summary's order (census.ToolNames).
func All() []run.Tool {
	return []run.Tool{
		NewGolangci(),
		NewTsc(),
		NewDepcruise(),
		NewKnip(),
		NewShellCheck(),
		NewSqruff(),
		NewRyl(),
		NewMarkdownlint(),
	}
}
