package sqlcheck

import (
	"github.com/golangci/plugin-module-register/register"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"golang.org/x/tools/go/analysis"
)

func init() {
	register.Plugin("sqlowner", New)
}

type plugin struct{ root string }

// New decodes the settings for golangci-lint's module plugin.
func New(settings any) (register.LinterPlugin, error) {
	s, err := register.DecodeSettings[struct {
		Root string `json:"root"`
	}](settings)
	if err != nil {
		return nil, err
	}
	if s.Root == "" {
		s.Root = "../.."
	}
	return plugin{root: s.Root}, nil
}

func (p plugin) BuildAnalyzers() ([]*analysis.Analyzer, error) {
	return []*analysis.Analyzer{newAnalyzer(p.root, tables.Load)}, nil
}

func (plugin) GetLoadMode() string { return register.LoadModeTypesInfo }
