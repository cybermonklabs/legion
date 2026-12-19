package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
)

// snapshotImports is snapshot.debian.org's list of an archive's imports after a date.
const snapshotImports = "https://snapshot.debian.org/mr/timestamp/"

// nextDate is the date `next` writes. snapshot.debian.org serves a date as the archive was at its
// last import before it, and lists an import only once it has finished, so a date no later than
// every archive's newest listed import reads a state that no later import changes: the oldest of
// those newest imports. It is never older than a date the marked lines already hold, so a relock
// never moves a lock back.
func nextDate(fetch func(string) ([]byte, error), archives []string, committed []string) (string, error) {
	sort.Strings(committed)
	oldest, newest := committed[0], committed[len(committed)-1]
	next := ""
	for _, archive := range archives {
		query := snapshotImports + "?" + url.Values{"archive": {archive}, "after": {oldest}}.Encode()
		data, err := fetch(query)
		if err != nil {
			return "", fmt.Errorf("reading the imports of snapshot.debian.org's %s: %w", archive, err)
		}
		var answer struct {
			Result map[string][]string `json:"result"`
		}
		if err := json.Unmarshal(data, &answer); err != nil {
			return "", fmt.Errorf("reading the imports of snapshot.debian.org's %s: %v", archive, err)
		}
		last := oldest
		for _, stamp := range answer.Result[archive] {
			if !datePattern.MatchString(stamp) {
				return "", fmt.Errorf("snapshot.debian.org lists the import %q of %s, which is no date YYYYMMDDTHHMMSSZ", stamp, archive)
			}
			if stamp > last {
				last = stamp
			}
		}
		if next == "" || last < next {
			next = last
		}
	}
	if next < newest {
		next = newest
	}
	return next, nil
}
