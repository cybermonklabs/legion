package docs

func applyCaptured() {}

func unclassified() {
	applyCaptured() //nolint:livecommits
	applyCaptured() //nolint
}
