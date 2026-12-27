package pmdoc

func init() {
	diffDisplayRead = func(markdown string) (latest, version *Node) {
		return ReadForDisplay(markdown, DisplayLatest), ReadForDisplay(markdown, DisplayVersion)
	}
}
