package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/scripts"
)

const webhookBodySizesSource = "production's listener, its github published lines of 2026-12-29T00:00Z to 2026-12-30T00:00Z, sample(insertId, 0.01), 6845 deliveries"

// The relay's request size counts the headers too, about 1,000 bytes of each delivery.
const (
	webhookProductionMeanBytes  = 14_345
	webhookProductionMeanSource = "production's webhook relay, its request sizes with headers of the same day, sample(insertId, 0.005), 21969 deliveries"
)

type webhookBodySize struct {
	Median int `json:"median"`
	Mean   int `json:"mean"`
}

// webhookBodySizes holds the size in production of each event whose lines name one. An event that is
// not here keeps the size of GitHub's example.
var webhookBodySizes = map[string]webhookBodySize{
	"check_run":                   {13_380, 13_525},
	"issue_comment":               {23_947, 31_199},
	"pull_request":                {34_255, 41_915},
	"pull_request_review":         {36_378, 40_565},
	"pull_request_review_comment": {37_278, 46_737},
	"push":                        {10_923, 56_804},
	"workflow_run":                {22_630, 23_594},
}

var webhookPadFields = map[string][]string{
	"check_run":                   {"check_run", "output", "text"},
	"issue_comment":               {"issue", "body"},
	"pull_request":                {"pull_request", "body"},
	"pull_request_review":         {"pull_request", "body"},
	"pull_request_review_comment": {"pull_request", "body"},
	"push":                        {"repository", "description"},
	"workflow_run":                {"workflow_run", "head_commit", "message"},
}

// webhookExampleActions names the recorded example of an event's actions that have none of their own.
var webhookExampleActions = map[string]string{
	"check_run":                   "created",
	"check_suite":                 "requested",
	"issue_comment":               "created",
	"issues":                      "opened",
	"merge_group":                 "checks_requested",
	"pull_request":                "opened",
	"pull_request_review":         "submitted",
	"pull_request_review_comment": "created",
	"push":                        "",
	"workflow_job":                "queued",
	"workflow_run":                "requested",
}

// webhookWithoutExample holds the events of which GitHub's published examples have none here.
var webhookWithoutExample = map[string]bool{"status": true, "sub_issues": true}

type webhookExample struct {
	raw    json.RawMessage
	fields map[string]webhookExample
}

func newWebhookExample(value any) (webhookExample, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return webhookExample{}, err
	}
	object, ok := value.(map[string]any)
	if !ok {
		return webhookExample{raw: raw}, nil
	}
	example := webhookExample{raw: raw, fields: make(map[string]webhookExample, len(object))}
	for name, field := range object {
		if example.fields[name], err = newWebhookExample(field); err != nil {
			return webhookExample{}, err
		}
	}
	return example, nil
}

func (e webhookExample) under(ours map[string]any) map[string]any {
	body := make(map[string]any, len(e.fields)+len(ours))
	for name, field := range e.fields {
		body[name] = field.raw
	}
	for name, value := range ours {
		if object, ok := value.(map[string]any); ok {
			value = e.fields[name].under(object)
		}
		body[name] = value
	}
	return body
}

// withoutSharedIDs drops what one example would say of every repository, review and installation alike:
// Dispatch tells two reviews or two repositories apart by their node ids.
func withoutSharedIDs(value any) any {
	switch value := value.(type) {
	case map[string]any:
		delete(value, "node_id")
		delete(value, "installation")
		for name, field := range value {
			value[name] = withoutSharedIDs(field)
		}
	case []any:
		for i, item := range value {
			value[i] = withoutSharedIDs(item)
		}
	}
	return value
}

func webhookExampleName(event, action string) string {
	if action == "" {
		return event
	}
	return event + "-" + action
}

var webhookExamples = sync.OnceValues(readWebhookExamples)

func readWebhookExamples() (map[string]webhookExample, error) {
	files, err := fs.Glob(scripts.RecordedGitHub, "fixtures/github/recorded/*.json")
	if err != nil {
		return nil, err
	}
	examples := make(map[string]webhookExample, len(files))
	for _, file := range files {
		name := strings.TrimSuffix(path.Base(file), ".json")
		event, action, _ := strings.Cut(name, "-")
		if examples[name], err = readWebhookExample(file, event, action); err != nil {
			return nil, fmt.Errorf("GitHub's example %s: %w", name, err)
		}
	}
	for _, event := range slices.Sorted(maps.Keys(webhookExampleActions)) {
		if name := webhookExampleName(event, webhookExampleActions[event]); examples[name].fields == nil {
			return nil, fmt.Errorf("no recorded example %s for the actions of %s that have none of their own", name, event)
		}
	}
	return examples, nil
}

func readWebhookExample(file, event, action string) (webhookExample, error) {
	b, err := scripts.RecordedGitHub.ReadFile(file)
	if err != nil {
		return webhookExample{}, err
	}
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return webhookExample{}, err
	}
	withoutSharedIDs(body)
	example, err := newWebhookExample(body)
	if err != nil {
		return webhookExample{}, err
	}
	ours, sent := webhookBodies[event]
	size, sized := webhookBodySizes[event]
	if !sent || !sized {
		return example, nil
	}
	d := webhookDraw{event: event, action: action, at: time.Unix(1_800_000_000, 0), run: 1_800_000_000, seq: 1_000_000,
		head: prHead{Repo: "loadgen/repository", Number: 10_000, SHA: strings.Repeat("0", 40), State: "open"}}
	unpadded, err := json.Marshal(example.under(ours(d)))
	if err != nil {
		return webhookExample{}, err
	}
	if err := padWebhookExample(body, webhookPadFields[event], size.Median-len(unpadded)); err != nil {
		return webhookExample{}, err
	}
	return newWebhookExample(body)
}

const webhookPadText = " The load test pads this text to the size that production's deliveries of this event have."

func padWebhookExample(body map[string]any, field []string, bytes int) error {
	if bytes <= 0 {
		return nil
	}
	if len(field) == 0 {
		return errors.New("no text field to pad to production's size")
	}
	object := body
	for _, name := range field[:len(field)-1] {
		inner, ok := object[name].(map[string]any)
		if !ok {
			return fmt.Errorf("%s is no object", strings.Join(field, "."))
		}
		object = inner
	}
	name := field[len(field)-1]
	text, ok := object[name].(string)
	if !ok && object[name] != nil {
		return fmt.Errorf("%s is no text", strings.Join(field, "."))
	}
	object[name] = text + strings.Repeat(webhookPadText, bytes/len(webhookPadText)+1)[:bytes]
	return nil
}

func webhookBody(d webhookDraw) ([]byte, error) {
	ours := webhookBodies[d.event](d)
	if webhookWithoutExample[d.event] {
		return json.Marshal(ours)
	}
	examples, err := webhookExamples()
	if err != nil {
		return nil, err
	}
	example, ok := examples[webhookExampleName(d.event, d.action)]
	if !ok {
		example, ok = examples[webhookExampleName(d.event, webhookExampleActions[d.event])]
	}
	if !ok {
		return nil, fmt.Errorf("no recorded example of the event %s", d.event)
	}
	return json.Marshal(example.under(ours))
}

type webhooksBodies struct {
	MeanBytes            int64               `json:"mean_bytes"`
	ProductionMeanBytes  int64               `json:"production_mean_bytes"`
	ProductionMeanSource string              `json:"production_mean_source"`
	Events               []webhooksEventBody `json:"events"`
	EventsSource         string              `json:"events_source"`
}

type webhooksEventBody struct {
	Event      string           `json:"event"`
	Sent       int64            `json:"sent"`
	MeanBytes  int64            `json:"mean_bytes"`
	Production *webhookBodySize `json:"production,omitempty"`
}

type webhookBodyTotal struct{ sent, bytes int64 }

type webhookBodyCounts struct {
	mu     sync.Mutex
	events map[string]webhookBodyTotal
}

func (c *webhookBodyCounts) add(event string, bytes int) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.events == nil {
		c.events = map[string]webhookBodyTotal{}
	}
	total := c.events[event]
	c.events[event] = webhookBodyTotal{sent: total.sent + 1, bytes: total.bytes + int64(bytes)}
}

func (c *webhookBodyCounts) record() *webhooksBodies {
	c.mu.Lock()
	defer c.mu.Unlock()
	record := &webhooksBodies{ProductionMeanBytes: webhookProductionMeanBytes, ProductionMeanSource: webhookProductionMeanSource, EventsSource: webhookBodySizesSource}
	var all webhookBodyTotal
	for _, event := range slices.Sorted(maps.Keys(c.events)) {
		total := c.events[event]
		all.sent, all.bytes = all.sent+total.sent, all.bytes+total.bytes
		line := webhooksEventBody{Event: event, Sent: total.sent, MeanBytes: total.bytes / total.sent}
		if size, ok := webhookBodySizes[event]; ok {
			line.Production = &size
		}
		record.Events = append(record.Events, line)
	}
	if all.sent > 0 {
		record.MeanBytes = all.bytes / all.sent
	}
	return record
}
