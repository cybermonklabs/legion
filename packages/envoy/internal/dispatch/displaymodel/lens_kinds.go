package displaymodel

type LensKindRead struct {
	ID        string               `json:"id"`
	Ref       string               `json:"ref"`
	Words     string               `json:"words"`
	WordsTree DisplayTree          `json:"words_tree,omitempty"`
	Sources   []LensKindSourceRead `json:"sources"`
}

type LensKindSourceRead struct {
	ID            string      `json:"id"`
	Ref           string      `json:"ref"`
	Standard      string      `json:"standard"`
	StandardTree  DisplayTree `json:"standard_tree,omitempty"`
	Reference     string      `json:"reference"`
	ReferenceTree DisplayTree `json:"reference_tree,omitempty"`
}
