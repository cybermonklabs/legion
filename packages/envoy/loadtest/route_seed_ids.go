package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

const routeSeedIDsFile = "seed-ask-ids.json"

type routeSeedIDs struct {
	AskIDs            []string       `json:"ask_ids"`
	CommentIDs        []string       `json:"comment_ids"`
	DocIDs            []string       `json:"doc_ids"`
	DocTopics         []string       `json:"doc_topics,omitempty"`
	LargestAskID      string         `json:"largest_ask_id"`
	LargestCommentID  string         `json:"largest_comment_id"`
	LargestAsksKey    string         `json:"largest_asks_key"`
	RefTargets        []string       `json:"ref_targets,omitempty"`
	LargestRefTargets []string       `json:"largest_ref_targets,omitempty"`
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

type routeSeedPlaceholder struct {
	name   string
	values func(*routeSeedIDs) []string
	value  func(*routeSeedIDs) string
	escape bool
}

const drawnRouteSeedIDs = len(routeSeedPlaceholders)

var baseRouteSeedPlaceholders = [...]routeSeedPlaceholder{
	{name: "ask_id", values: func(ids *routeSeedIDs) []string { return ids.AskIDs }},
	{name: "comment_id", values: func(ids *routeSeedIDs) []string { return ids.CommentIDs }},
	{name: "doc_id", values: func(ids *routeSeedIDs) []string { return ids.DocIDs }},
	{name: "ref_target", values: func(ids *routeSeedIDs) []string { return ids.RefTargets }, escape: true},
	{name: "largest_ask_id", value: func(ids *routeSeedIDs) string { return ids.LargestAskID }},
	{name: "largest_comment_id", value: func(ids *routeSeedIDs) string { return ids.LargestCommentID }},
	{name: "largest_asks_key", value: func(ids *routeSeedIDs) string { return ids.LargestAsksKey }},
}

var routeSeedPlaceholders = func() (fields [len(baseRouteSeedPlaceholders) + largestReferenceCount]routeSeedPlaceholder) {
	n := copy(fields[:], baseRouteSeedPlaceholders[:])
	for i := range largestReferenceCount {
		fields[n+i] = routeSeedPlaceholder{
			name: "largest_ref_" + strconv.Itoa(i+1), escape: true,
			value: func(ids *routeSeedIDs) string {
				if i >= len(ids.LargestRefTargets) {
					return ""
				}
				return ids.LargestRefTargets[i]
			},
		}
	}
	return
}()

var routeSeedPlaceholderIndex = func() map[string]int {
	index := make(map[string]int, len(routeSeedPlaceholders))
	for i, field := range routeSeedPlaceholders {
		index[field.name] = i
	}
	return index
}()

func isRouteSeedID(name string) bool {
	_, ok := routeSeedPlaceholderIndex[name]
	return ok
}

func (ids *routeSeedIDs) has(name string) bool {
	i, ok := routeSeedPlaceholderIndex[name]
	if !ok {
		return false
	}
	field := routeSeedPlaceholders[i]
	if field.values != nil {
		return nonEmptyStrings(field.values(ids))
	}
	return strings.TrimSpace(field.value(ids)) != ""
}

func (ids *routeSeedIDs) hasDocTopics() bool {
	return len(ids.DocTopics) == len(ids.DocIDs) && nonEmptyStrings(ids.DocTopics)
}

func (ids *routeSeedIDs) documentOfTopic(topic string) (id string, ok bool) {
	i := slices.Index(ids.DocTopics, topic)
	if i < 0 {
		return "", false
	}
	return ids.DocIDs[i], true
}

func nonEmptyStrings(values []string) bool {
	return len(values) > 0 && !slices.ContainsFunc(values, func(value string) bool { return strings.TrimSpace(value) == "" })
}

func (ids *routeSeedIDs) render(i int, rng *rand.Rand, drawn *[drawnRouteSeedIDs]string) string {
	field := routeSeedPlaceholders[i]
	if field.values != nil && drawn[i] != "" {
		return drawn[i]
	}
	var value string
	if field.values != nil {
		value = pickRouteSeedID(field.values(ids), rng)
	} else {
		value = field.value(ids)
	}
	if field.escape {
		value = url.QueryEscape(value)
	}
	if field.values != nil {
		drawn[i] = value
	}
	return value
}

func pickRouteSeedID(ids []string, rng *rand.Rand) string {
	if rng == nil || len(ids) == 1 {
		return ids[0]
	}
	return ids[rng.IntN(len(ids))]
}
