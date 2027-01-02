package waya

import (
	"math/big"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/modelreplay"
)

// storedCopy is a trace that Quint wrote: it ends when the mailbox stream has stored the first copy of a message.
const storedCopy = "testdata/stored-copy.itf"

func rawTrace(t *testing.T) modelreplay.Trace {
	t.Helper()
	file, err := os.Open(storedCopy)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	raw, err := modelreplay.ReadITF(file)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func decodedTrace(t *testing.T) Trace {
	t.Helper()
	file, err := os.Open(storedCopy)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	trace, err := Read(file)
	if err != nil {
		t.Fatal(err)
	}
	return trace
}

func TestReadGivesTheStatesBeforeAndAfterEachStep(t *testing.T) {
	raw, trace := rawTrace(t), decodedTrace(t)

	if len(trace.Steps) != len(raw.States)-1 {
		t.Fatalf("%d states give %d steps", len(raw.States), len(trace.Steps))
	}
	before := trace.Start
	for i, step := range trace.Steps {
		if step.Index != raw.States[i+1].Index || step.Action != raw.States[i+1].Action {
			t.Errorf("step %d is %d %s, want %d %s", i, step.Index, step.Action, raw.States[i+1].Index, raw.States[i+1].Action)
		}
		if !reflect.DeepEqual(step.Before, before) {
			t.Errorf("step %d does not start where the step before it ended", step.Index)
		}
		before = step.After
	}
}

func TestReadGivesTheModelsValues(t *testing.T) {
	trace := decodedTrace(t)

	start := trace.Start
	if start.Env.Profile != "twoOwners" || len(start.Mailbox.Copies) != 0 || len(start.Replicas) != 2 {
		t.Errorf("the trace starts with profile %q, %d copies and %d replicas, want twoOwners, 0 and 2",
			start.Env.Profile, len(start.Mailbox.Copies), len(start.Replicas))
	}
	end := trace.Steps[len(trace.Steps)-1].After
	if len(end.Mailbox.Copies) != 1 {
		t.Fatalf("the trace ends with %d copies, want 1", len(end.Mailbox.Copies))
	}
	stored := end.Mailbox.Copies[0]
	if stored.Seq != end.Mailbox.Last || end.Log.Entries[stored.LogSeq].UID != stored.UID {
		t.Errorf("the stored copy is %+v, want the mailbox's number %d and the log's entry %+v", stored, end.Mailbox.Last, end.Log.Entries[stored.LogSeq])
	}
	if !slices.Contains(end.Ghost.Due[stored.UID], stored.Session) {
		t.Errorf("the copy is for %s, and the message is due to %v", stored.Session, end.Ghost.Due[stored.UID])
	}
	if sent := end.Ghost.FirstSeen[SessionMailbox{Session: stored.Session, Mailbox: end.Mailbox.ID}]; !slices.Equal(sent, []int{stored.UID}) {
		t.Errorf("the session has seen %v first, want the copy's message %d", sent, stored.UID)
	}
}

func TestDecodeRefusesAStateOfAnotherShape(t *testing.T) {
	record := func(value modelreplay.Value) modelreplay.Record { return value.(modelreplay.Record) }
	for _, tc := range []struct {
		name string
		edit func(vars modelreplay.Record)
		want string
	}{
		{"a variable is missing", func(v modelreplay.Record) { delete(v, "bkt") }, "bkt is missing"},
		{"a variable is unknown", func(v modelreplay.Record) { v["tide"] = true }, "tide is unknown"},
		{"a field is missing", func(v modelreplay.Record) { delete(record(v["bkt"]), "sign") }, "bkt: sign is missing"},
		{"a field is unknown", func(v modelreplay.Record) { record(v["bkt"])["tide"] = true }, "bkt: tide is unknown"},
		{"a text stands for a number", func(v modelreplay.Record) { record(v["env"])["now"] = "noon" }, "env: now: string is not an integer"},
		{"a number stands for a truth value", func(v modelreplay.Record) { record(v["bkt"])["sign"] = big.NewInt(1) }, "bkt: sign: *big.Int is not a truth value"},
		{"a truth value stands for a text", func(v modelreplay.Record) { record(v["bkt"])["owner"] = true }, "bkt: owner: bool is not a string"},
		{"a number is too large", func(v modelreplay.Record) { record(v["env"])["now"] = new(big.Int).Lsh(big.NewInt(1), 64) }, "env: now: integer 18446744073709551616 is out of range"},
		{"a list stands for a set", func(v modelreplay.Record) { record(v["env"])["bad"] = modelreplay.List{} }, "env: bad: modelreplay.List is not a set"},
		{"a set stands for a map", func(v modelreplay.Record) { v["nodes"] = modelreplay.Set{} }, "nodes: modelreplay.Set is not a map"},
		{"a key is there twice", func(v modelreplay.Record) {
			nodes := v["nodes"].(modelreplay.Map)
			v["nodes"] = append(slices.Clone(nodes), nodes[0])
		}, "is there twice"},
		{"a tuple is too short", func(v modelreplay.Record) {
			record(v["ghost"])["repeats"] = modelreplay.Set{modelreplay.Tuple{"s1", big.NewInt(1)}}
		}, "ghost: repeats: element 0: modelreplay.Tuple is not a tuple of 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := rawTrace(t)
			last := raw.States[len(raw.States)-1]
			tc.edit(last.Vars)

			_, err := Decode(raw)

			if err == nil || !strings.Contains(err.Error(), "("+last.Action+"): ") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Decode gives %v, want the state and %q", err, tc.want)
			}
		})
	}
	if _, err := Decode(modelreplay.Trace{}); err == nil {
		t.Error("Decode takes a trace without states")
	}
}

func TestPickReadsWhatTheModelChose(t *testing.T) {
	trace := decodedTrace(t)
	at := slices.IndexFunc(trace.Steps, func(s Step) bool { return s.Action == "publish" })
	if at < 0 {
		t.Fatal("the trace publishes nothing")
	}
	publish := trace.Steps[at]

	topic, err := Pick[string](publish, "t")
	if err != nil {
		t.Fatal(err)
	}
	if published := publish.After.Log.Entries[publish.After.Log.Last]; published.Topic != topic {
		t.Errorf("the step picks topic %q, and the log's last entry is %+v", topic, published)
	}
	if _, err := Pick[int](publish, "t"); err == nil || !strings.Contains(err.Error(), "(publish), pick t: string is not an integer") {
		t.Errorf("a topic read as a number gives %v", err)
	}
	if _, err := Pick[string](publish, "r"); err == nil || !strings.Contains(err.Error(), "(publish) picks no r") {
		t.Errorf("a choice that the step does not make gives %v", err)
	}
}
