package displaymodel

import "time"

// ReasoningAuthor is the person or the session that the authored_by tuple of a reasoning node
// names.
type ReasoningAuthor struct {
	Kind string `json:"kind" enum:"person,session"`
	ID   string `json:"id"`
}

// RiskTexts are the words of a risk: its heading, its early warning and its prevention, each with
// its display tree beside it under `Dispatch-Trees: 1`.
type RiskTexts struct {
	Heading          string      `json:"heading"`
	HeadingTree      DisplayTree `json:"heading_tree,omitempty"`
	EarlyWarning     string      `json:"early_warning"`
	EarlyWarningTree DisplayTree `json:"early_warning_tree,omitempty"`
	Prevention       string      `json:"prevention"`
	PreventionTree   DisplayTree `json:"prevention_tree,omitempty"`
}

// TextVisit is called with a text and the field that holds its display tree.
type TextVisit func(tree *DisplayTree, text string)

// Texts visits each of the risk's words that is not empty, with the field of its tree.
func (risk *RiskTexts) Texts(visit TextVisit) {
	for _, text := range []struct {
		tree *DisplayTree
		text string
	}{{&risk.HeadingTree, risk.Heading}, {&risk.EarlyWarningTree, risk.EarlyWarning}, {&risk.PreventionTree, risk.Prevention}} {
		if text.text != "" {
			visit(text.tree, text.text)
		}
	}
}

// LensRead is one lens as GET /api/v2/lenses lists it: its address, its kind with that kind's
// words, the address of the node it stands on, its author, when it was invoked, its verdict, its
// state and visibility, the lenses it was triggered by and those it triggered, its findings in
// rank order and its risks in the order they were written. The *Tree members are present only
// under `Dispatch-Trees: 1`.
type LensRead struct {
	Address     string            `json:"address"`
	Kind        *LensReadKind     `json:"kind"`
	On          *string           `json:"on"`
	Author      *ReasoningAuthor  `json:"author"`
	CreatedAt   time.Time         `json:"created_at"`
	Verdict     *string           `json:"verdict"`
	VerdictTree DisplayTree       `json:"verdict_tree,omitempty"`
	State       string            `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string            `json:"visibility" enum:"project,author"`
	TriggeredBy []string          `json:"triggered_by"`
	Triggered   []string          `json:"triggered"`
	Findings    []LensFindingRead `json:"findings"`
	Risks       []RiskRead        `json:"risks"`
}

// LensReadKind is the lens_kind a lens's has_kind tuple names, with the words of that kind.
type LensReadKind struct {
	ID        string      `json:"id"`
	Words     string      `json:"words"`
	WordsTree DisplayTree `json:"words_tree,omitempty"`
}

// LensFindingRead is one finding of a lens: its address, its words, its rank (the seq of its
// part_of tuple, a sparse key), and its state and visibility.
type LensFindingRead struct {
	Address    string      `json:"address"`
	Text       string      `json:"text"`
	TextTree   DisplayTree `json:"text_tree,omitempty"`
	Rank       int64       `json:"rank"`
	State      string      `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string      `json:"visibility" enum:"project,author"`
}

// RiskRead is one risk of a pre-mortem lens: its address, its words, the address of each check that
// prevents it ([] where none does), and its state and visibility.
type RiskRead struct {
	Address     string `json:"address"`
	RiskTexts   `dispatch:"private"`
	PreventedBy []string `json:"prevented_by"`
	State       string   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string   `json:"visibility" enum:"project,author"`
}
