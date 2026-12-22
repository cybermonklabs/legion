//go:build testhooks

package refs

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
)

// measurementPlan keeps the plan fields used to check excerpt insertions and block_refs probes.
type measurementPlan struct {
	Type        string            `json:"Node Type"`
	Relation    string            `json:"Relation Name"`
	Alias       string            `json:"Alias"`
	Index       string            `json:"Index Name"`
	IndexCond   string            `json:"Index Cond"`
	Filter      string            `json:"Filter"`
	RecheckCond string            `json:"Recheck Cond"`
	Parent      string            `json:"Parent Relationship"`
	Loops       float64           `json:"Actual Loops"`
	Rows        float64           `json:"Actual Rows"`
	Children    []measurementPlan `json:"Plans"`
}

func readMeasurementPlan(raw []byte) (*measurementPlan, error) {
	var plans []struct {
		Plan measurementPlan `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		return nil, fmt.Errorf("decode EXPLAIN plan: %w", err)
	}
	if len(plans) != 1 || plans[0].Plan.Type == "" {
		return nil, fmt.Errorf("expected one EXPLAIN plan node, got %s", raw)
	}
	return &plans[0].Plan, nil
}

func (p *measurementPlan) walk(visit func(*measurementPlan)) {
	visit(p)
	for i := range p.Children {
		p.Children[i].walk(visit)
	}
}

func (p *measurementPlan) bitmapIndexes(visit func(*measurementPlan)) {
	for i := range p.Children {
		child := &p.Children[i]
		switch {
		case p.Type == "Bitmap Heap Scan" && child.Parent == "Outer", child.Parent == "Member":
			switch child.Type {
			case "Bitmap Index Scan":
				visit(child)
			case "BitmapAnd", "BitmapOr":
				child.bitmapIndexes(visit)
			}
		}
	}
}

func (p *measurementPlan) indexScan() bool {
	switch p.Type {
	case "Index Scan", "Index Only Scan", "Bitmap Index Scan":
		return true
	default:
		return false
	}
}

func (p *measurementPlan) description() string {
	description := p.Type
	if p.Relation != "" {
		description += " on " + p.Relation
	}
	if p.Index != "" {
		description += " using " + p.Index
	}
	return description
}

var planKeyWord = regexp.MustCompile(`[a-z_][a-z0-9_]*`)

func keysExcerptSource(condition string) bool {
	words := planKeyWord.FindAllString(condition, -1)
	return slices.Contains(words, "from_kind") && slices.Contains(words, "from_id")
}
