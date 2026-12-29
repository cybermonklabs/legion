//go:build natslive

package native_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func plainListRequest(c native.SessionListRequest) map[string]any {
	if c.End != "" {
		return map[string]any{"request_id": c.RequestID, "end": true, "list_id": c.End}
	}
	fields := map[string]any{
		"request_id": c.RequestID, "start": c.Start, "base": nil, "add": c.Add, "remove": c.Remove, "whole": c.Whole, "saved": c.Saved, "new_session": c.NewSession,
	}
	if c.Base != nil {
		fields["base"] = map[string]any{"log_id": c.Base.LogID, "list_seq": c.Base.ListSeq}
	}
	if c.Presence != nil {
		raw, err := native.EncodePresence(*c.Presence)
		if err != nil {
			raw = []byte(`"no presence"`)
		}
		fields["presence"] = json.RawMessage(raw)
	}
	if c.PathChange != nil {
		fields["path_change"] = *c.PathChange
	}
	set(fields, "path_change_saved", c.PathChangeSaved)
	return fields
}

func plainListAnswer(a native.SessionCallAnswer[native.SessionListResult]) map[string]any {
	if a.Result == nil {
		return plainSessionAnswer(a.RequestID, a.Refusal, nil)
	}
	fields := map[string]any{"status": a.Result.Status}
	if l := a.Result.List; l != nil {
		gaps := []any{}
		for _, g := range l.LeavesOut {
			gaps = append(gaps, map[string]any{"topic": g.Topic, "what": g.What})
		}
		list := map[string]any{
			"log_id": l.LogID, "list_seq": l.ListSeq, "list_id": l.ListID, "topics": l.Topics, "leaves_out": gaps, "taken_off": l.TakenOff,
		}
		if l.LeftOut != 0 {
			list["left_out"], list["left_out_since"] = l.LeftOut, l.LeftOutSince
		}
		fields["list"] = list
	}
	if a.Result.Status == native.SessionListStatusStored {
		refused := []any{}
		for _, r := range a.Result.Refused {
			topic := map[string]any{"topic": r.Topic, "reason": r.Reason}
			set(topic, "instead", r.Instead)
			refused = append(refused, topic)
		}
		fields["added"], fields["refused"] = a.Result.Added, refused
	}
	if later := a.Result.Later; later != nil {
		fields["later"] = map[string]any{"topics": later.Topics, "retry_after_ms": later.RetryAfterMs}
	}
	set(fields, "path_change_saved", a.Result.PathChangeSaved)
	return plainSessionAnswer(a.RequestID, a.Refusal, fields)
}

func TestSessionListVectors(t *testing.T) {
	runSessionCallVectors(t, "session-list", map[string]func(*testing.T, sessionMailVector){
		"list_requests": sessionMailCodec(native.DecodeSessionListRequest, native.EncodeSessionListRequest, plainListRequest),
		"list_answers":  sessionMailCodec(native.DecodeSessionListAnswer, native.EncodeSessionListAnswer, plainListAnswer),
	})
}

func TestASessionListEncoderRefusesWhatItsDecoderRefuses(t *testing.T) {
	encode := func(change func(*native.SessionListRequest)) error {
		c := native.SessionListRequest{RequestID: sessionCallID, Base: &native.SessionListBase{LogID: "l", ListSeq: 1}}
		change(&c)
		_, err := native.EncodeSessionListRequest(c)
		return err
	}
	if err := encode(func(*native.SessionListRequest) {}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*native.SessionListRequest){
		"a start without the presence":   func(c *native.SessionListRequest) { c.Start = true },
		"a whole list without a start":   func(c *native.SessionListRequest) { c.Whole = true },
		"a base without its log":         func(c *native.SessionListRequest) { c.Base.LogID = "" },
		"a topic that is not UTF-8":      func(c *native.SessionListRequest) { c.Add = []string{"\xff"} },
		"the end beside a base":          func(c *native.SessionListRequest) { c.End = "s1" },
		"the end beside a move":          func(c *native.SessionListRequest) { c.Base, c.End, c.PathChange = nil, "s1", new(uint64(3)) },
		"the end beside a saved move":    func(c *native.SessionListRequest) { c.Base, c.End, c.PathChangeSaved = nil, "s1", "7.m" },
		"the end beside a new session":   func(c *native.SessionListRequest) { c.Base, c.End, c.NewSession = nil, "s1", true },
		"the end beside a topic":         func(c *native.SessionListRequest) { c.Base, c.End, c.Remove = nil, "s1", []string{"a"} },
		"the end of a list with a colon": func(c *native.SessionListRequest) { c.Base, c.End = nil, "s:1" },
	} {
		if encode(change) == nil {
			t.Errorf("%s was written", name)
		}
	}
	list := &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l", ListSeq: 1}, ListID: "s1"}
	for name, result := range map[string]*native.SessionListResult{
		"neither a result nor a refusal":         nil,
		"a stored change without its list":       {Status: native.SessionListStatusStored},
		"a list beside no_list":                  {Status: native.SessionListStatusNoList, List: list},
		"a list beside ended":                    {Status: native.SessionListStatusEnded, List: list},
		"added topics beside changed":            {Status: native.SessionListStatusChanged, List: list, Added: []string{"a"}},
		"refused topics beside changed":          {Status: native.SessionListStatusChanged, List: list, Refused: []native.SessionTopicRefusal{{Topic: "a", Reason: "b"}}},
		"topics for later beside another change": {Status: native.SessionListStatusChanged, List: list, Later: &native.SessionTopicsLater{RetryAfterMs: 1}},
		"a time of sessions left out alone":      {Status: native.SessionListStatusChanged, List: &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l", ListSeq: 1}, ListID: "s1", LeftOutSince: 1}},
		"sessions left out without their time":   {Status: native.SessionListStatusChanged, List: &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l", ListSeq: 1}, ListID: "s1", LeftOut: 1}},
		"a saved move beside another change":     {Status: native.SessionListStatusChanged, List: list, PathChangeSaved: "7.m"},
	} {
		if raw, err := native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: sessionCallID, Result: result}); err == nil {
			t.Errorf("%s was written: %s", name, raw)
		}
	}
}
