package dispatchref

type issueTab struct {
	page      string
	reference string
}

var (
	issueTabs = []issueTab{
		{"verification", "verification"},
		{"plan", "plan"},
		{"steps", "steps"},
		{"conversation", "log"},
		{"children", "children"},
		{"artifacts", "artifacts"},
		{"activity", "activity"},
		{"decisions", "decisions"},
		{"collaborators", "collaborators"},
	}
	documentSegments = []string{"artifacts", "artifact"}
)

var issueTabPages, issueTabReferences, issueDocumentSegments = func() (map[string]bool, map[string]bool, map[string]bool) {
	pages, references, segments := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, tab := range issueTabs {
		pages[tab.page], references[tab.reference] = true, true
	}
	for _, segment := range documentSegments {
		segments[segment] = true
	}
	return pages, references, segments
}()
