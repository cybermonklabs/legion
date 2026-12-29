package main

const stepFileNotListed = "its name is not on the list of files that may go to the log"

type stepFilesHeld struct {
	holds string
	names []string
}

var (
	stepFilesForLog   []string
	stepFilesKeptBack []stepFilesHeld
)

func stepFileKeptBack(name string) string {
	if name == "" {
		return ""
	}
	return stepFileNotListed
}
