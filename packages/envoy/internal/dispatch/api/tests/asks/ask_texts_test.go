//go:build testhooks

package asks_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

var askTextsByPath = map[string]string{
	"payload.question":                       "Ship the **release** today?",
	"payload.options.0.label":                "Yes, `ship it`",
	"payload.options.0.description":          "The rollback is *rehearsed*.",
	"payload.options.1.label":                "No, hold it",
	"payload.options.1.description":          "Wait for the [rehearsal](https://example.test).",
	"payload.answer.text":                    "Shipping, with the **flag** off.",
	"payload.resolution.reason":              "Answered in the *standup* instead.",
	"payload.previous.question":              "Ship the ~~draft~~ release today?",
	"payload.previous.options.0.label":       "Yes, ship the draft",
	"payload.previous.options.0.description": "The draft is **signed off**.",
	"payload.previous.options.1.label":       "No, hold the draft",
	"payload.previous.options.1.description": "Hold it for the `rehearsal`.",
}

func askWithEveryText() (model.Ask, model.AskEditPrevious) {
	answer := askTextsByPath["payload.answer.text"]
	ask := model.Ask{
		ID:       "11111111-1111-4111-8111-111111111111",
		Kind:     "question",
		State:    "resolved",
		Question: askTextsByPath["payload.question"],
		Options: []model.AskOption{
			{
				Label:       askTextsByPath["payload.options.0.label"],
				Description: askTextsByPath["payload.options.0.description"],
			},
			{
				Label:       askTextsByPath["payload.options.1.label"],
				Description: askTextsByPath["payload.options.1.description"],
			},
		},
		Answer:     &model.AskAnswer{User: "alice", Selected: []string{}, Text: &answer},
		Resolution: &model.AskResolution{Kind: "withdrawn", Reason: askTextsByPath["payload.resolution.reason"]},
	}
	previous := model.AskEditPrevious{
		Question: askTextsByPath["payload.previous.question"],
		Options: []model.AskOption{
			{
				Label:       askTextsByPath["payload.previous.options.0.label"],
				Description: askTextsByPath["payload.previous.options.0.description"],
			},
			{
				Label:       askTextsByPath["payload.previous.options.1.label"],
				Description: askTextsByPath["payload.previous.options.1.description"],
			},
		},
	}
	return ask, previous
}

func TestTheWalkOverAnAsksTextsAnswersEveryOneOfThem(t *testing.T) {
	t.Parallel()
	ask, previous := askWithEveryText()
	walked := map[string]string{}
	texttrees.VisitAskTexts(texttrees.AskContentOf(ask), func(text texttrees.AskText) {
		walked[text.Path(core.EventPayloadPrefixForTest)] = text.Text
	})
	texttrees.VisitAskTexts(texttrees.AskEditPreviousContent(previous), func(text texttrees.AskText) {
		walked[text.Path(core.EventPayloadPrefixForTest+".previous")] = text.Text
	})
	for path, want := range askTextsByPath {
		if walked[path] != want {
			t.Errorf("the walk answered %q at %q, want %q", walked[path], path, want)
		}
	}
	for path := range walked {
		if _, named := askTextsByPath[path]; !named {
			t.Errorf("the walk answered a text at %q, which no path of an ask's texts names", path)
		}
	}
	texts := texttrees.AppendAskTexts(nil, texttrees.AskContentOf(ask))
	texts = texttrees.AppendAskTexts(texts, texttrees.AskEditPreviousContent(previous))
	slices.Sort(texts)
	want := slices.Sorted(maps.Values(askTextsByPath))
	if !slices.Equal(texts, want) {
		t.Errorf("the fill's texts are %q, want %q", texts, want)
	}
}

func TestAnAskEventCarriesEveryAskTextUnderItsPath(t *testing.T) {
	t.Parallel()
	ask, previous := askWithEveryText()
	trees := core.EventDisplayTreesForTest(model.Event{
		Type:    "ask.edited",
		Payload: model.NewAskEditEventPayload(ask, previous, model.Actor{}, model.ReferenceChanges{}, ""),
	})
	requireTreesOfAskTexts(t, "the event's trees map", trees)
}

func TestTheAskReadShapesRegisterEveryAskText(t *testing.T) {
	t.Parallel()
	ask, previous := askWithEveryText()
	reader := texttrees.Built(true)
	asks := []displaymodel.ShapedAsk{{Ask: ask}}
	reader.ShapeAsk(&asks[0])
	edits := texttrees.AskEdits([]model.AskEdit{{Previous: previous}}, reader)
	reader.Resolve()
	trees := map[string]json.RawMessage{}
	collectTreeFields(t, marshalRead(t, asks[0]), core.EventPayloadPrefixForTest, trees)
	collectTreeFields(t, marshalRead(t, edits[0]), core.EventPayloadPrefixForTest, trees)
	requireTreesOfAskTexts(t, "the ask read shapes", trees)
}

func requireTreesOfAskTexts(t *testing.T, what string, trees map[string]json.RawMessage) {
	t.Helper()
	for path, text := range askTextsByPath {
		tree, held := trees[path]
		if !held {
			t.Errorf("%s holds no tree at %q, the path of %q", what, path, text)
			continue
		}
		if want := texttrees.Build(pmdoc.TextSum(text), text, pmdoc.DisplayLatest); !bytes.Equal(tree, want) {
			t.Errorf("%s holds %s at %q, want the tree of %q, %s", what, tree, path, text, want)
		}
	}
	for path := range trees {
		if _, named := askTextsByPath[path]; !named {
			t.Errorf("%s holds a tree at %q, which is no path of an ask's texts", what, path)
		}
	}
}

func marshalRead(t *testing.T, read any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode a shaped read: %v", err)
	}
	return encoded
}

func collectTreeFields(t *testing.T, raw json.RawMessage, prefix string, trees map[string]json.RawMessage) {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err == nil {
		for name, value := range members {
			if field, isTree := strings.CutSuffix(name, "_tree"); isTree {
				if string(value) != "null" {
					trees[prefix+"."+field] = value
				}
				continue
			}
			collectTreeFields(t, value, prefix+"."+name, trees)
		}
		return
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return
	}
	for index, item := range items {
		collectTreeFields(t, item, prefix+"."+strconv.Itoa(index), trees)
	}
}
