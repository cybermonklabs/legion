//go:build natslive

package native_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func plainListRequest(c native.SessionListRequest) map[string]any {
	if c.End != "" {
		return map[string]any{"request_id": c.RequestID, "end": true, "list_id": c.End}
	}
	fields := map[string]any{
		"request_id": c.RequestID, "start": c.Start, "base": nil, "add": c.Add, "remove": c.Remove, "whole": c.Whole, "saved": c.Saved, "new_session": c.NewSession,
	}
	if c.Base != nil {
		fields["base"] = map[string]any{"log_id": c.Base.LogID, "list_seq": c.Base.ListSeq, "write": c.Base.Write}
	}
	set(fields, "replaces", c.Replaces)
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
	if c.Whole {
		fields["last_write"], fields["came_by"] = plainLastWrite(c.LastWrite), nil
		if c.CameBy != 0 {
			fields["came_by"] = c.CameBy
		}
	}
	return fields
}

func plainLastWrite(write string) any {
	if write == "" {
		return nil
	}
	return write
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
			"log_id": l.LogID, "list_seq": l.ListSeq, "write": l.Write, "list_id": l.ListID, "topics": l.Topics, "leaves_out": gaps, "taken_off": l.TakenOff,
		}
		if l.LeftOut != 0 {
			list["left_out"], list["left_out_since"] = l.LeftOut, l.LeftOutSince
		}
		set(list, "came_by", l.CameBy)
		fields["list"] = list
	}
	set(fields, "context_id", a.Result.ContextID)
	set(fields, "came_by", a.Result.CameBy)
	if a.Result.Status == native.SessionListStatusNoList {
		fields["last_write"] = plainLastWrite(a.Result.LastWrite)
	}
	if a.Result.Gap != nil {
		fields["gap"] = plainGap(*a.Result.Gap)
	}
	if l := a.Result.Lacks; l != nil {
		fields["lacks"] = map[string]any{"projects": l.Projects, "others": l.Others}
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
	if a.Result.Replaced != nil {
		replaced := map[string]any{}
		for session, r := range a.Result.Replaced {
			word := map[string]any{"status": r.Status}
			set(word, "by", r.By)
			set(word, "retry_after_ms", r.RetryAfterMs)
			replaced[session] = word
		}
		fields["replaced"] = replaced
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
		c := native.SessionListRequest{RequestID: sessionCallID, Base: &native.SessionListBase{LogID: "l", ListSeq: 1, Write: strings.Repeat("4f", 16)}}
		change(&c)
		_, err := native.EncodeSessionListRequest(c)
		return err
	}
	for name, change := range map[string]func(*native.SessionListRequest){
		"a change on a base":                 func(*native.SessionListRequest) {},
		"a replaced session without a start": func(c *native.SessionListRequest) { c.Replaces = []string{"ses_b"} },
	} {
		if err := encode(change); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, change := range map[string]func(*native.SessionListRequest){
		"a start without the presence":   func(c *native.SessionListRequest) { c.Start = true },
		"a whole list without a start":   func(c *native.SessionListRequest) { c.Whole = true },
		"a last entry beside a change":   func(c *native.SessionListRequest) { c.LastWrite = c.Base.Write },
		"a stay beside a change":         func(c *native.SessionListRequest) { c.CameBy = 7 },
		"the end beside a stay":          func(c *native.SessionListRequest) { c.Base, c.End, c.CameBy = nil, "s1", 7 },
		"the end beside a last entry":    func(c *native.SessionListRequest) { c.Base, c.End, c.LastWrite = nil, "s1", c.Base.Write },
		"a base without its log":         func(c *native.SessionListRequest) { c.Base.LogID = "" },
		"a base without its write":       func(c *native.SessionListRequest) { c.Base.Write = "" },
		"a base with a short write":      func(c *native.SessionListRequest) { c.Base.Write = strings.Repeat("4", 31) },
		"a base with a capital write":    func(c *native.SessionListRequest) { c.Base.Write = strings.Repeat("4F", 16) },
		"a topic that is not UTF-8":      func(c *native.SessionListRequest) { c.Add = []string{"\xff"} },
		"the end beside a base":          func(c *native.SessionListRequest) { c.End = "s1" },
		"the end beside a move":          func(c *native.SessionListRequest) { c.Base, c.End, c.PathChange = nil, "s1", new(uint64(3)) },
		"the end beside a saved move":    func(c *native.SessionListRequest) { c.Base, c.End, c.PathChangeSaved = nil, "s1", "7.m" },
		"the end beside a new session":   func(c *native.SessionListRequest) { c.Base, c.End, c.NewSession = nil, "s1", true },
		"the end beside a topic":         func(c *native.SessionListRequest) { c.Base, c.End, c.Remove = nil, "s1", []string{"a"} },
		"the end of a list with a colon": func(c *native.SessionListRequest) { c.Base, c.End = nil, "s:1" },
		"the end beside no replaced one": func(c *native.SessionListRequest) { c.Base, c.End, c.Replaces = nil, "s1", []string{} },
	} {
		if encode(change) == nil {
			t.Errorf("%s was written", name)
		}
	}
	list := &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l", ListSeq: 1, Write: strings.Repeat("4f", 16)}, ListID: "s1"}
	replaced := func(r native.SessionReplaced) *native.SessionListResult {
		return &native.SessionListResult{Status: native.SessionListStatusStored, List: list, Replaced: map[string]native.SessionReplaced{"ses_b": r}}
	}
	leftOut := func(sessions, since uint64) *native.SessionList {
		l := *list
		l.LeftOut, l.LeftOutSince = sessions, since
		return &l
	}
	for _, r := range []native.SessionReplaced{
		{Status: native.SessionReplacedStatusHeld, By: "ses_c"},
		{Status: native.SessionReplacedStatusTryAgain, RetryAfterMs: 1},
	} {
		if _, err := native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: sessionCallID, Result: replaced(r)}); err != nil {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	rights, lacks := strings.Repeat("5e", 32), &native.SessionListLacks{Others: true}
	changed := func(change func(*native.SessionListResult)) *native.SessionListResult {
		r := &native.SessionListResult{Status: native.SessionListStatusChanged, List: list, ContextID: rights, Lacks: lacks}
		change(r)
		return r
	}
	for name, result := range map[string]*native.SessionListResult{
		"another change":           changed(func(*native.SessionListResult) {}),
		"no list":                  {Status: native.SessionListStatusNoList, Lacks: lacks},
		"a list that is not there": {Status: native.SessionListStatusEnded},
	} {
		if _, err := native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: sessionCallID, Result: result}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	gap := &native.SessionMailPageGap{GapID: strings.Repeat("7c", 16), Kind: native.SessionMailGapKindLost, Session: "ses_a", MailboxID: "m", Since: 1, OpenStart: true}
	for _, status := range []string{native.SessionListStatusStored, native.SessionListStatusChanged} {
		result := &native.SessionListResult{Status: status, List: list, Gap: gap}
		if status == native.SessionListStatusChanged {
			result.ContextID = rights
		}
		if raw, err := native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: sessionCallID, Result: result}); err != nil || !strings.Contains(string(raw), `"gap_id":"`+gap.GapID+`"`) {
			t.Errorf("%s with its gap: %s (%v)", status, raw, err)
		}
	}
	for name, result := range map[string]*native.SessionListResult{
		"neither a result nor a refusal":         nil,
		"a stored change without its list":       {Status: native.SessionListStatusStored},
		"a list beside no_list":                  {Status: native.SessionListStatusNoList, List: list},
		"a list beside ended":                    {Status: native.SessionListStatusEnded, List: list},
		"another change without rights":          changed(func(r *native.SessionListResult) { r.ContextID = "" }),
		"rights beside a stored change":          {Status: native.SessionListStatusStored, List: list, ContextID: rights},
		"what was left out beside stored":        {Status: native.SessionListStatusStored, List: list, Lacks: lacks},
		"rights beside no_list":                  {Status: native.SessionListStatusNoList, ContextID: rights},
		"rights beside ended":                    {Status: native.SessionListStatusEnded, ContextID: rights},
		"what was left out beside ended":         {Status: native.SessionListStatusEnded, Lacks: lacks},
		"a gap beside no_list":                   {Status: native.SessionListStatusNoList, Gap: gap},
		"a gap beside ended":                     {Status: native.SessionListStatusEnded, Gap: gap},
		"a move beside stored":                   {Status: native.SessionListStatusStored, List: list, CameBy: 1},
		"a move beside ended":                    {Status: native.SessionListStatusEnded, CameBy: 1},
		"the last entry beside stored":           {Status: native.SessionListStatusStored, List: list, LastWrite: gap.GapID},
		"the last entry beside ended":            {Status: native.SessionListStatusEnded, LastWrite: gap.GapID},
		"a last entry that is no id":             {Status: native.SessionListStatusNoList, LastWrite: "7c"},
		"a list without write":                   changed(func(r *native.SessionListResult) { l := *list; l.Write = ""; r.List = &l }),
		"a list with a move past the bound":      changed(func(r *native.SessionListResult) { l := *list; l.CameBy = 1 << 53; r.List = &l }),
		"added topics beside changed":            changed(func(r *native.SessionListResult) { r.Added = []string{"a"} }),
		"refused topics beside changed":          changed(func(r *native.SessionListResult) { r.Refused = []native.SessionTopicRefusal{{Topic: "a", Reason: "b"}} }),
		"topics for later beside another change": changed(func(r *native.SessionListResult) { r.Later = &native.SessionTopicsLater{RetryAfterMs: 1} }),
		"a time of sessions left out alone":      changed(func(r *native.SessionListResult) { r.List = leftOut(0, 1) }),
		"sessions left out without their time":   changed(func(r *native.SessionListResult) { r.List = leftOut(1, 0) }),
		"a saved move beside another change":     changed(func(r *native.SessionListResult) { r.PathChangeSaved = "7.m" }),
		"replaced sessions beside changed":       changed(func(r *native.SessionListResult) { r.Replaced = map[string]native.SessionReplaced{} }),
		"a held session without the one that is": replaced(native.SessionReplaced{Status: native.SessionReplacedStatusHeld}),
		"a session to try again without a wait":  replaced(native.SessionReplaced{Status: native.SessionReplacedStatusTryAgain}),
		"the holder of a session that is taken":  replaced(native.SessionReplaced{Status: native.SessionReplacedStatusTaken, By: "ses_c"}),
		"a wait beside a held session":           replaced(native.SessionReplaced{Status: native.SessionReplacedStatusHeld, By: "ses_c", RetryAfterMs: 1}),
		"a replaced session with no word":        replaced(native.SessionReplaced{Status: "Later"}),
		"a topic taken off for no word": changed(func(r *native.SessionListResult) {
			l := *list
			l.TakenOff = map[string][]string{"No Right": {"a"}}
			r.List = &l
		}),
		"a topic that leaves out no word": changed(func(r *native.SessionListResult) {
			l := *list
			l.LeavesOut = []native.SessionTopicGap{{Topic: "a", What: []string{""}}}
			r.List = &l
		}),
	} {
		if raw, err := native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: sessionCallID, Result: result}); err == nil {
			t.Errorf("%s was written: %s", name, raw)
		}
	}
}

func TestAListAnswerLeavesOutWhatIsEmpty(t *testing.T) {
	list := &native.SessionList{SessionListBase: native.SessionListBase{LogID: "l", ListSeq: 1, Write: strings.Repeat("4f", 16)}, ListID: "s1"}
	for name, result := range map[string]*native.SessionListResult{
		"lacks beside changed": {Status: native.SessionListStatusChanged, List: list, ContextID: strings.Repeat("5e", 32), Lacks: &native.SessionListLacks{Projects: []string{}}},
		"lacks beside no_list": {Status: native.SessionListStatusNoList, Lacks: &native.SessionListLacks{}},
		"later":                {Status: native.SessionListStatusStored, List: list, Later: &native.SessionTopicsLater{Topics: []string{}, RetryAfterMs: 1}},
	} {
		raw, err := native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: sessionCallID, Result: result})
		if err != nil || strings.Contains(string(raw), "lacks") || strings.Contains(string(raw), "later") || strings.Contains(string(raw), "came_by") {
			t.Errorf("%s with nothing in it is written as %s (%v)", name, raw, err)
		}
	}
}

func TestASessionStartNamesAtMostTheNewestSessionsItReplaced(t *testing.T) {
	start := func(count int) native.SessionListRequest {
		c := native.SessionListRequest{
			RequestID: sessionCallID, Start: true, Presence: &native.Presence{SessionID: "ses_a", ClientInstanceID: "i1", Plugin: "p", PluginVersion: "1"},
		}
		for i := range count {
			c.Replaces = append(c.Replaces, "s"+strconv.Itoa(i))
		}
		return c
	}
	most := start(1000)
	raw, err := native.EncodeSessionListRequest(most)
	if err != nil {
		t.Fatal(err)
	}
	if read, err := native.DecodeSessionListRequest(raw); err != nil || !slices.Equal(read.Replaces, most.Replaces) {
		t.Errorf("1000 replaced sessions are read as %d (%v)", len(read.Replaces), err)
	}
	if _, err := native.EncodeSessionListRequest(start(1001)); err == nil || !strings.HasSuffix(err.Error(), "1001 replaced sessions, more than 1000") {
		t.Errorf("1001 replaced sessions are refused with %v", err)
	}
	other := start(1)
	other.Replaces[0] = "a.b"
	if raw, err := native.EncodeSessionListRequest(other); err == nil {
		t.Errorf("a replaced session that is no session was written: %s", raw)
	}
}

func TestARefusedListRequestNamesItsCall(t *testing.T) {
	for body, want := range map[string]string{`{"request_id":"` + sessionCallID + `"}`: sessionCallID, `{"request_id":"x"}`: "", "[]": ""} {
		if c, err := native.DecodeSessionListRequest([]byte(body)); err == nil || c.RequestID != want {
			t.Errorf("%s is refused with %v and names the call %q, want %q", body, err, c.RequestID, want)
		}
	}
}
