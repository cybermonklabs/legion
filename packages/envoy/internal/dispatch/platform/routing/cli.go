package routing

type CLIBind struct {
	CLIInput
	Item bool   `json:"item,omitempty"`
	Flag string `json:"flag,omitempty"`
}

type CLIBinding struct {
	Path     string          `json:"path"`
	Fixed    []CLIFixed      `json:"fixed,omitempty"`
	Bind     []CLIBind       `json:"bind,omitempty"`
	Variant  *CLIVariant     `json:"variant,omitempty"`
	Examples []string        `json:"examples"`
	Text     []string        `json:"text,omitempty"`
	Complete []CLICompletion `json:"complete,omitempty"`
}

type CLICompletion struct {
	Flag      string `json:"flag"`
	Operation string `json:"operation"`
}

type CLIFixed struct {
	CLIInput
	Value any `json:"value"`
}

type CLIInput struct {
	In   RequestPart `json:"in"`
	Name string      `json:"name"`
}

type CLIVariant struct {
	TargetFlag string   `json:"target_flag"`
	Flags      []string `json:"flags"`
	Output     string   `json:"output"`
}

type DataCheck struct {
	Check string   `json:"check"`
	Input CLIInput `json:"input"`
	Code  string   `json:"code"`
}
