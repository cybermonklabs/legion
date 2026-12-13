//go:build unix

package wirerecord

import (
	"encoding/json"
	"regexp"
)

const artifactUUIDSpelling = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var (
	buildCommitPattern       = regexp.MustCompile(`\blegion@([0-9a-f]{40})\b`)
	buildSummaryPattern      = regexp.MustCompile(`((?:\\*")payload_summary(?:\\*")\s*:\s*(?:\\*")dispatch serves )([0-9a-f]{7})( on every server process)`)
	artifactUUIDFieldPattern = regexp.MustCompile(`((?:\\*")primary_artifact_id(?:\\*")\s*:\s*(?:\\*"))(` + artifactUUIDSpelling + `)\b`)
	artifactUUIDPattern      = regexp.MustCompile(artifactUUIDSpelling)
)

// An abbreviation is an alias only for a full build stamp observed in CONNECT, and a UUID is
// generated evidence only when the primary-artifact field establishes it. Unrelated spellings
// therefore remain literal, while references to an established generated UUID keep one identity.
func (n *normalizer) learnRunFields(operation Operation) {
	if operation.Verb == "CONNECT" {
		var connect struct {
			Name string `json:"name"`
		}
		if json.Unmarshal([]byte(operation.Payload), &connect) == nil {
			for _, match := range buildCommitPattern.FindAllStringSubmatch(connect.Name, -1) {
				full := match[1]
				if n.fixed[full] {
					continue
				}
				short := full[:7]
				if prior, seen := n.commits[short]; !seen {
					n.commits[short] = full
				} else if prior != full {
					n.commits[short] = ""
				}
			}
		}
	}
	for _, match := range artifactUUIDFieldPattern.FindAllStringSubmatch(decodedPayload(operation.Payload), -1) {
		if !n.fixed[match[2]] {
			n.uuids[match[2]] = true
		}
	}
}

func (n *normalizer) buildSummary(payload string) string {
	return buildSummaryPattern.ReplaceAllStringFunc(payload, func(match string) string {
		fields := buildSummaryPattern.FindStringSubmatch(match)
		full := n.commits[fields[2]]
		if full == "" || n.fixed[fields[2]] {
			return match
		}
		return fields[1] + n.placeholder("commit", full) + fields[3]
	})
}

func (n *normalizer) artifactUUIDs(text string) string {
	return artifactUUIDPattern.ReplaceAllStringFunc(text, func(value string) string {
		if !n.uuids[value] || n.fixed[value] {
			return value
		}
		return n.placeholder("uuid", value)
	})
}
