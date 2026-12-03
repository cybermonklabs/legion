package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
)

const routeSeedIDsFile = "seed-ask-ids.json"

// routeSeedIDs holds the route targets that don't come from seed.json's issue rows.
type routeSeedIDs struct {
	AskIDs            []string       `json:"ask_ids"`
	CommentIDs        []string       `json:"comment_ids"`
	DocIDs            []string       `json:"doc_ids"`
	LargestAskID      string         `json:"largest_ask_id"`
	LargestCommentID  string         `json:"largest_comment_id"`
	LargestAsksKey    string         `json:"largest_asks_key"`
	RefTargets        []string       `json:"ref_targets,omitempty"`
	LargestRefTargets []string       `json:"largest_ref_targets,omitempty"`
	Readers           string         `json:"readers,omitempty"`
	LargestReader     string         `json:"largest_reader,omitempty"`
	Checks            []askSeedCheck `json:"checks,omitempty"`
}

func readRouteSeedIDs(path string) (*routeSeedIDs, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ids routeSeedIDs
	if err := json.Unmarshal(b, &ids); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return &ids, nil
}

func largestRefIndex(name string) (int, bool) {
	raw, ok := strings.CutPrefix(name, "largest_ref_")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	return n - 1, err == nil && n >= 1 && n <= largestReferenceCount && strconv.Itoa(n) == raw
}

func isRouteSeedID(name string) bool {
	switch name {
	case "ask_id", "comment_id", "doc_id", "largest_ask_id", "largest_comment_id", "largest_asks_key", "ref_target":
		return true
	default:
		_, ok := largestRefIndex(name)
		return ok
	}
}

func (ids *routeSeedIDs) has(name string) bool {
	var values []string
	switch name {
	case "ask_id":
		values = ids.AskIDs
	case "comment_id":
		values = ids.CommentIDs
	case "doc_id":
		values = ids.DocIDs
	case "largest_ask_id":
		return strings.TrimSpace(ids.LargestAskID) != ""
	case "largest_comment_id":
		return strings.TrimSpace(ids.LargestCommentID) != ""
	case "largest_asks_key":
		return strings.TrimSpace(ids.LargestAsksKey) != ""
	case "ref_target":
		values = ids.RefTargets
	default:
		i, ok := largestRefIndex(name)
		return ok && i < len(ids.LargestRefTargets) && strings.TrimSpace(ids.LargestRefTargets[i]) != ""
	}
	if len(values) == 0 {
		return false
	}
	for _, id := range values {
		if strings.TrimSpace(id) == "" {
			return false
		}
	}
	return true
}

func pickRouteSeedID(ids []string, rng *rand.Rand) string {
	if rng == nil || len(ids) == 1 {
		return ids[0]
	}
	return ids[rng.IntN(len(ids))]
}
