package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"

const SkillScenariosDocsGlue = "SeedText's and ReplaceText's steps"

func SkillScenariosSeed(markdown string) (string, error) {
	tree, _, err := parseWrittenReplacing(nil, markdown)
	if err != nil {
		return "", err
	}
	if err := skillScenariosSeedAsks(tree); err != nil {
		return "", &ErrInvalidAskBlock{Reason: err}
	}
	canonical, _, err := renderTreeWithOffsets(tree)
	if err != nil {
		return "", err
	}
	if err := weighRendering("", canonical); err != nil {
		return "", err
	}
	return canonical, nil
}

func SkillScenariosReplacement(markdown string) (string, error) {
	tree, err := pmdoc.Parse(pmdoc.LineFeeds(markdown))
	if err == nil {
		err = pmdoc.RefuseMisreadDocument(tree)
	}
	if ask := skillScenariosAskRefusalInstead(markdown, err); ask != err {
		return "", skillScenariosReplaceRefusal(ask)
	}
	tree, err = uploadedInput(tree, err)
	if err != nil {
		return "", skillScenariosReplaceRefusal(err)
	}
	canonical, err := skillScenariosReplaceRender(tree)
	if err != nil {
		return "", skillScenariosReplaceRefusal(err)
	}
	return canonical, nil
}

func skillScenariosReplaceRefusal(err error) error {
	return wrapUnlessTooLarge(err, "replace live document")
}

func skillScenariosCheckText(_, _ *pmdoc.Node) error {
	return nil
}
