//go:build storeaudit

package storesites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/fixtureregister"
	"github.com/sjawhar/envoy/internal/siterecord"
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
)

type generatedFixture struct {
	Root      string
	Index     *register.Index
	Map       *register.GeneratedMap
	Consumer  *audit.Attributor
	Manifest  *audit.BuildManifest
	Original  string
	Generated string
	original  string
	generated string
	files     audit.AttributionFiles
	module    string
	list      register.List
}

type generatedFixtureRun struct {
	Output     []byte
	Records    []audit.Record
	Candidates []generatedFixtureCandidate
}

type generatedFixtureCandidate struct {
	Event      string `json:"event"`
	Terminal   string `json:"-"`
	LocalAddr  string `json:"local_addr"`
	RemoteAddr string `json:"remote_addr"`
	audit.Record
}

type generatedFixtureFiles struct {
	Root      string `json:"root"`
	Original  string `json:"original"`
	Generated string `json:"generated"`
	Index     string `json:"index"`
	Map       string `json:"map"`
	Manifest  string `json:"manifest"`
}

func generatedRunfile(t *testing.T, path string) string {
	t.Helper()
	if filepath.IsAbs(path) {
		return path
	}
	if path == "" || !filepath.IsLocal(filepath.FromSlash(path)) || os.Getenv("TEST_SRCDIR") == "" {
		t.Fatalf("fixture artifact %q is neither an absolute path nor a declared runfile", path)
	}
	return filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(path))
}

func generatedJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("trailing JSON in %s: %v", path, err)
	}
}

func loadGeneratedFixture(t *testing.T, name string) *generatedFixture {
	t.Helper()
	catalog := map[string]generatedFixtureFiles{}
	generatedJSON(t, generatedRunfile(t, os.Getenv("ENVOY_STOREAUDIT_FIXTURES")), &catalog)
	files, found := catalog[name]
	if !found || files.Root == "" {
		t.Fatalf("fixture catalog has no complete entry for %q", name)
	}
	original, tagged := generatedRunfile(t, files.Original), generatedRunfile(t, files.Generated)
	bound := audit.AttributionFiles{Index: generatedRunfile(t, files.Index), Map: generatedRunfile(t, files.Map), Manifest: generatedRunfile(t, files.Manifest), Original: original, Tagged: tagged}
	module, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	list, err := register.Load()
	if err != nil {
		t.Fatal(err)
	}
	list = fixtureregister.Extend(list)
	consumer, err := audit.LoadAttributor(bound, module, list, register.AuditSelection())
	if err != nil {
		t.Fatal(err)
	}
	index, err := register.ReadIndex(bound.Index, module, list, register.AuditSelection())
	if err != nil {
		t.Fatal(err)
	}
	var mapped register.GeneratedMap
	generatedJSON(t, bound.Map, &mapped)
	manifest, err := audit.ReadBuildManifest(bound.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if mapped.Root != files.Root {
		t.Fatalf("fixture %s catalog root %s differs from map root %s", name, files.Root, mapped.Root)
	}
	return &generatedFixture{Root: files.Root, Index: index, Map: &mapped, Consumer: consumer, Manifest: manifest, Original: original, Generated: tagged, original: original, generated: tagged,
		files: bound, module: module, list: list}
}

type generatedFixtureProcess struct {
	Output     []byte
	Stderr     []byte
	RecordData []byte
	ExitCode   int
	Records    []audit.Record
	Candidates []generatedFixtureCandidate
	Err        error
}

func prepareGeneratedFixture(t *testing.T, url, caseName string) {
	t.Helper()
	objects := strings.HasPrefix(caseName, "object")
	if !objects && caseName != "language/watched-status" {
		return
	}
	conn := testnats.Connect(t, url)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket := "causal_handles"
	if !objects {
		bucket = "envoy_sessions"
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if !objects {
		return
	}
	stores := map[string]nats.ObjectStore{}
	for _, name := range []string{"A", "B", "C", "source", "target"} {
		store, err := js.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: name, Storage: nats.MemoryStorage})
		if err != nil {
			t.Fatal(err)
		}
		stores[name] = store
		if _, err := store.PutBytes("target", []byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []struct{ source, name, target string }{{"A", "link", "B"}, {"B", "link", "C"}, {"A", "same", "A"}, {"A", "first", "B"}, {"A", "second", "B"}, {"source", "first", "target"}, {"source", "second", "target"}} {
		info, err := stores[link.target].GetInfo("target")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stores[link.source].AddLink(link.name, info); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"A", "B", "C", "source", "target"} {
		info, err := js.StreamInfo("OBJ_" + name)
		if err != nil {
			t.Fatal(err)
		}
		info.Config.AllowDirect = false
		if _, err := js.UpdateStream(&info.Config); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "S", Subjects: []string{"fixture.S"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
}

func (fixture *generatedFixture) Process(t *testing.T, tagged bool, caseName string, env []string, recordPath bool, args ...string) generatedFixtureProcess {
	t.Helper()
	binary := fixture.original
	if tagged {
		binary = fixture.generated
	}
	url := ""
	if !strings.Contains(fixture.Root, "/panic") {
		_, url = testnats.Start(t)
		prepareGeneratedFixture(t, url, caseName)
	}
	path := filepath.Join(t.TempDir(), "records.jsonl")
	destination := ""
	if recordPath {
		destination = path
	}
	argv := append([]string{"-nats", url, "-records", destination, caseName}, args...)
	deadline := time.Now().Add(30 * time.Second)
	if end, ok := t.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	command := exec.CommandContext(ctx, binary, argv...)
	values := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && key != "ENVOY_STOREAUDIT_SITES" && key != "GODEBUG" {
			values[key] = value
		}
	}
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("invalid fixture environment %q", entry)
		}
		values[key] = value
	}
	if recordPath {
		values["ENVOY_STOREAUDIT_SITES"] = path
	} else {
		delete(values, "ENVOY_STOREAUDIT_SITES")
	}
	for key, value := range values {
		command.Env = append(command.Env, key+"="+value)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	runErr := command.Run()
	result := generatedFixtureProcess{Output: stdout.Bytes(), Stderr: stderr.Bytes()}
	if runErr != nil {
		var exit *exec.ExitError
		if !errors.As(runErr, &exit) {
			t.Fatalf("execute fixture: %v; stderr: %s", runErr, stderr.Bytes())
		}
		result.ExitCode = exit.ExitCode()
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	result.RecordData = data
	result.Candidates, result.Records, result.Err = readGeneratedEvidence(path)
	return result
}

func (fixture *generatedFixture) Run(t *testing.T, caseName string, args ...string) generatedFixtureRun {
	t.Helper()
	original, generated := fixture.Process(t, false, caseName, nil, true, args...), fixture.Process(t, true, caseName, nil, true, args...)
	if original.ExitCode != generated.ExitCode || !generatedFixtureOutputsEqual(original.Output, generated.Output) {
		t.Fatalf("fixture %s differs: original exit %d stdout %s stderr %s; generated exit %d stdout %s stderr %s", caseName, original.ExitCode, original.Output, original.Stderr, generated.ExitCode, generated.Output, generated.Stderr)
	}
	if original.Err != nil || generated.Err != nil {
		t.Fatalf("fixture evidence: original %v; generated %v", original.Err, generated.Err)
	}
	if generated.ExitCode != 0 {
		t.Fatalf("fixture %s failed: exit %d stderr %s", caseName, generated.ExitCode, generated.Stderr)
	}
	if len(original.RecordData) != 0 {
		t.Fatalf("untagged fixture wrote recorder evidence: %s", original.RecordData)
	}
	return generatedFixtureRun{Output: generated.Output, Records: generated.Records, Candidates: generated.Candidates}
}

type generatedFixtureComparison struct {
	Fields                  map[string]json.RawMessage
	Sent, Answered, Deletes []string
}

func generatedFixtureOutputsEqual(original, generated []byte) bool {
	if bytes.Equal(original, generated) {
		var output struct {
			Sent     []string `json:"sent"`
			Answered []string `json:"answered"`
		}
		if json.Unmarshal(original, &output) == nil {
			for _, subjects := range [][]string{output.Sent, output.Answered} {
				for _, subject := range subjects {
					if _, ok := generatedFixtureObjectDelete(subject); ok || generatedFixtureObjectCleanup(subject) {
						_, valid := canonicalGeneratedFixtureOutput(original)
						return valid
					}
				}
			}
		}
		return true
	}
	first, firstOK := canonicalGeneratedFixtureOutput(original)
	second, secondOK := canonicalGeneratedFixtureOutput(generated)
	return firstOK && secondOK &&
		maps.EqualFunc(first.Fields, second.Fields, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) &&
		slices.Equal(first.Sent, second.Sent) && slices.Equal(first.Answered, second.Answered) && slices.Equal(first.Deletes, second.Deletes)
}

func canonicalGeneratedFixtureOutput(data []byte) (generatedFixtureComparison, bool) {
	var output generatedFixtureComparison
	if json.Unmarshal(data, &output.Fields) != nil ||
		json.Unmarshal(output.Fields["sent"], &output.Sent) != nil ||
		json.Unmarshal(output.Fields["answered"], &output.Answered) != nil ||
		output.Sent == nil || output.Answered == nil {
		return output, false
	}
	delete(output.Fields, "sent")
	delete(output.Fields, "answered")
	consumers, objects := map[string]string{}, map[string]string{}
	identity := func(identities map[string]string, value string) string {
		if known, ok := identities[value]; ok {
			return known
		}
		known := fmt.Sprint(len(identities))
		identities[value] = known
		return known
	}
	creates, deletes := map[string]string{}, map[string]string{}
	for _, subject := range output.Sent {
		deletion, ok := generatedFixtureObjectDelete(subject)
		if !ok {
			continue
		}
		if _, exists := deletes[deletion]; exists {
			return output, false
		}
		parts := strings.Split(subject, ".")
		parts[5] = identity(consumers, parts[5])
		parts[9] = identity(objects, parts[9])
		creates[subject] = "ephemeral:" + strings.Join(parts, ".")
		deletes[deletion] = "ephemeral:$JS.API.CONSUMER.DELETE." + parts[4] + "." + parts[5]
	}
	created, deleteSent := map[string]bool{}, map[string]bool{}
	sent := output.Sent[:0]
	for _, subject := range output.Sent {
		if normalized, ok := creates[subject]; ok {
			deletion, _ := generatedFixtureObjectDelete(subject)
			created[deletion] = true
			sent = append(sent, normalized)
		} else if normalized, ok := deletes[subject]; ok {
			if !created[subject] || deleteSent[subject] {
				return output, false
			}
			deleteSent[subject] = true
			output.Deletes = append(output.Deletes, normalized)
		} else {
			if generatedFixtureObjectCleanup(subject) {
				return output, false
			}
			sent = append(sent, "literal:"+subject)
		}
	}
	if len(deleteSent) != len(deletes) {
		return output, false
	}
	output.Sent = sent
	slices.Sort(output.Deletes)
	createAnswered, deleteAnswered := map[string]bool{}, map[string]bool{}
	answered := output.Answered[:0]
	for _, subject := range output.Answered {
		if _, ok := deletes[subject]; ok {
			if !createAnswered[subject] || deleteAnswered[subject] {
				return output, false
			}
			deleteAnswered[subject] = true
			continue
		}
		if normalized, ok := creates[subject]; ok {
			deletion, _ := generatedFixtureObjectDelete(subject)
			if createAnswered[deletion] {
				return output, false
			}
			createAnswered[deletion] = true
			answered = append(answered, normalized)
		} else {
			if _, recognized := generatedFixtureObjectDelete(subject); recognized {
				return output, false
			}
			if generatedFixtureObjectCleanup(subject) {
				return output, false
			}
			answered = append(answered, "literal:"+subject)
		}
	}
	output.Answered = answered
	return output, len(deleteAnswered) == len(deletes)
}

func generatedFixtureObjectDelete(subject string) (string, bool) {
	parts := strings.Split(subject, ".")
	if len(parts) != 10 || parts[0] != "$JS" || parts[1] != "API" || parts[2] != "CONSUMER" || parts[3] != "CREATE" ||
		parts[6] != "$O" || parts[7] == "" || parts[8] != "C" || parts[4] != "OBJ_"+parts[7] ||
		!generatedFixtureIdentityToken(parts[5], 8) || !generatedFixtureIdentityToken(parts[9], 22) {
		return "", false
	}
	return "$JS.API.CONSUMER.DELETE." + parts[4] + "." + parts[5], true
}

func generatedFixtureObjectCleanup(subject string) bool {
	parts := strings.Split(subject, ".")
	return len(parts) == 6 && parts[0] == "$JS" && parts[1] == "API" && parts[2] == "CONSUMER" && parts[3] == "DELETE" &&
		strings.HasPrefix(parts[4], "OBJ_") && len(parts[4]) > len("OBJ_") && generatedFixtureIdentityToken(parts[5], 8)
}

func generatedFixtureIdentityToken(value string, size int) bool {
	if len(value) != size {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func TestGeneratedFixtureOutputComparison(t *testing.T) {
	const foldedOriginal = `{"case":"objectfolded/FoldedLegacy","payload":"QQ==","errors":[""],"sent":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.CONSUMER.CREATE.OBJ_A.GMKt2LIi.$O.A.C.LnaBfXf279AfqMRNkPrNYw","$JS.API.CONSUMER.DELETE.OBJ_A.GMKt2LIi"],"answered":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.CONSUMER.CREATE.OBJ_A.GMKt2LIi.$O.A.C.LnaBfXf279AfqMRNkPrNYw","$JS.API.CONSUMER.DELETE.OBJ_A.GMKt2LIi"]}`
	const foldedGenerated = `{"case":"objectfolded/FoldedLegacy","payload":"QQ==","errors":[""],"sent":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"],"answered":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`
	const crossOriginal = `{"case":"objectcausal/ReadLegacy","payload":["Qg==","Qw=="],"errors":[""],"sent":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.UGxCRSTI.$O.B.C.LnaBfXf279AfqMRNkPsQwc","$JS.API.CONSUMER.DELETE.OBJ_B.UGxCRSTI","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.STREAM.INFO.OBJ_C","$JS.API.STREAM.MSG.GET.OBJ_C","$JS.API.CONSUMER.CREATE.OBJ_C.aFmKRXW6.$O.C.C.LnaBfXf279AfqMRNkPsRFo","$JS.API.CONSUMER.DELETE.OBJ_C.aFmKRXW6"],"answered":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.UGxCRSTI.$O.B.C.LnaBfXf279AfqMRNkPsQwc","$JS.API.CONSUMER.DELETE.OBJ_B.UGxCRSTI","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.STREAM.INFO.OBJ_C","$JS.API.STREAM.MSG.GET.OBJ_C","$JS.API.CONSUMER.CREATE.OBJ_C.aFmKRXW6.$O.C.C.LnaBfXf279AfqMRNkPsRFo","$JS.API.CONSUMER.DELETE.OBJ_C.aFmKRXW6"]}`
	const crossGenerated = `{"case":"objectcausal/ReadLegacy","payload":["Qg==","Qw=="],"errors":[""],"sent":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.XyJDicjv.$O.B.C.LnaBfXf279AfqMRNkPsViC","$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.STREAM.INFO.OBJ_C","$JS.API.STREAM.MSG.GET.OBJ_C","$JS.API.CONSUMER.CREATE.OBJ_C.ZWpKgKpQ.$O.C.C.LnaBfXf279AfqMRNkPsW1O","$JS.API.CONSUMER.DELETE.OBJ_C.ZWpKgKpQ"],"answered":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.XyJDicjv.$O.B.C.LnaBfXf279AfqMRNkPsViC","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.STREAM.INFO.OBJ_C","$JS.API.STREAM.MSG.GET.OBJ_C","$JS.API.CONSUMER.CREATE.OBJ_C.ZWpKgKpQ.$O.C.C.LnaBfXf279AfqMRNkPsW1O","$JS.API.CONSUMER.DELETE.OBJ_C.ZWpKgKpQ"]}`
	const repeatedOriginal = `{"case":"objectrepeated/RepeatedLegacy","errors":[""],"sent":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.3vBrqPEa.$O.B.C.LnaBfXf279AfqMRNkPrfhg","$JS.API.CONSUMER.DELETE.OBJ_B.3vBrqPEa","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.Q3aJGegn.$O.B.C.LnaBfXf279AfqMRNkPrfhg","$JS.API.CONSUMER.DELETE.OBJ_B.Q3aJGegn"],"answered":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.3vBrqPEa.$O.B.C.LnaBfXf279AfqMRNkPrfhg","$JS.API.CONSUMER.DELETE.OBJ_B.3vBrqPEa","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.Q3aJGegn.$O.B.C.LnaBfXf279AfqMRNkPrfhg","$JS.API.CONSUMER.DELETE.OBJ_B.Q3aJGegn"]}`
	const repeatedGenerated = `{"case":"objectrepeated/RepeatedLegacy","errors":[""],"sent":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.CH3wGgby.$O.B.C.LnaBfXf279AfqMRNkPrkTG","$JS.API.CONSUMER.DELETE.OBJ_B.CH3wGgby","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.6xenvCPc.$O.B.C.LnaBfXf279AfqMRNkPrkTG","$JS.API.CONSUMER.DELETE.OBJ_B.6xenvCPc"],"answered":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.CH3wGgby.$O.B.C.LnaBfXf279AfqMRNkPrkTG","$JS.API.CONSUMER.DELETE.OBJ_B.CH3wGgby","$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_B","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.CREATE.OBJ_B.6xenvCPc.$O.B.C.LnaBfXf279AfqMRNkPrkTG","$JS.API.CONSUMER.DELETE.OBJ_B.6xenvCPc"]}`
	deferredGenerated := strings.Replace(crossGenerated, `"$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.STREAM.INFO.OBJ_C"`, `"$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.STREAM.INFO.OBJ_C"`, 1)
	if deferredGenerated == crossGenerated {
		t.Fatal("deferred cleanup control did not change its input")
	}
	for _, row := range []struct {
		name, original, generated string
	}{
		{"independently seeded identities", foldedOriginal, foldedGenerated},
		{"asynchronous delete replies", crossOriginal, crossGenerated},
		{"asynchronous delete requests", crossOriginal, deferredGenerated},
		{"repeated object identity", repeatedOriginal, repeatedGenerated},
		{"identical complete trace", foldedOriginal, foldedOriginal},
		{"identical non-JSON", "exit before output", "exit before output"},
		{"identical non-object output", `{"effects":["kept"]}`, `{"effects":["kept"]}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			original, generated := []byte(row.original), []byte(row.generated)
			if !generatedFixtureOutputsEqual(original, generated) || !generatedFixtureOutputsEqual(generated, original) {
				t.Fatal("equivalent protocol traces differ")
			}
			if string(original) != row.original || string(generated) != row.generated {
				t.Fatal("comparison changed the raw output")
			}
		})
	}
	for _, row := range []struct {
		name, original, generated, from, to string
	}{
		{"payload", foldedOriginal, foldedGenerated, `"payload":"QQ=="`, `"payload":"Qg=="`},
		{"error", foldedOriginal, foldedGenerated, `"errors":[""]`, `"errors":["read failed"]`},
		{"effect", foldedOriginal, foldedGenerated, `"errors":[""]`, `"errors":[""],"effects":["changed"]`},
		{"stream operation", foldedOriginal, foldedGenerated, `$JS.API.STREAM.INFO.OBJ_A`, `$JS.API.STREAM.DELETE.OBJ_A`},
		{"stream name", foldedOriginal, foldedGenerated, `$JS.API.STREAM.INFO.OBJ_A`, `$JS.API.STREAM.INFO.OBJ_B`},
		{"sent ordering", foldedOriginal, foldedGenerated, `"sent":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A"`, `"sent":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_A"`},
		{"sent multiplicity", foldedOriginal, foldedGenerated, `"sent":["$JS.API.STREAM.INFO.OBJ_A",`, `"sent":[`},
		{"answer ordering", foldedOriginal, foldedGenerated, `"answered":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.STREAM.MSG.GET.OBJ_A"`, `"answered":["$JS.API.STREAM.MSG.GET.OBJ_A","$JS.API.STREAM.INFO.OBJ_A"`},
		{"answer multiplicity", foldedOriginal, foldedGenerated, `"answered":["$JS.API.STREAM.INFO.OBJ_A",`, `"answered":[`},
		{"create multiplicity", foldedOriginal, foldedGenerated, `"$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K",`, ``},
		{"delete multiplicity", foldedOriginal, foldedGenerated, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`},
		{"delete omitted", foldedOriginal, foldedGenerated, `,"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, ``},
		{"delete before its create", foldedOriginal, foldedGenerated, `"$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K"`},
		{"delete identity", foldedOriginal, foldedGenerated, `$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX`, `$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123`},
		{"reply identity", foldedOriginal, foldedGenerated, `"$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`, `"$JS.API.CONSUMER.CREATE.OBJ_A.OTHER123.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`},
		{"object filter bucket", foldedOriginal, foldedGenerated, `.$O.A.C.`, `.$O.B.C.`},
		{"object filter kind", foldedOriginal, foldedGenerated, `.$O.A.C.`, `.$O.A.M.`},
		{"consumer operation", foldedOriginal, foldedGenerated, `$JS.API.CONSUMER.CREATE.`, `$JS.API.CONSUMER.UPDATE.`},
		{"consumer token shape", foldedOriginal, foldedGenerated, `.S25zHSqX.`, `.named.`},
		{"object token shape", foldedOriginal, foldedGenerated, `LnaBfXf279AfqMRNkPrS1K`, `object`},
		{"unpaired delete reply", foldedOriginal, foldedGenerated, `"answered":[`, `"answered":["$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123",`},
		{"object identity relationship", repeatedOriginal, repeatedGenerated, `6xenvCPc.$O.B.C.LnaBfXf279AfqMRNkPrkTG`, `6xenvCPc.$O.B.C.LnaBfXf279AfqMRNkPrkTH`},
		{"consumer identity relationship", repeatedOriginal, repeatedGenerated, `.6xenvCPc.`, `.CH3wGgby.`},
		{"duplicate delete reply", crossOriginal, crossGenerated, `"$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.STREAM.INFO.OBJ_C"`, `"$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.STREAM.INFO.OBJ_C"`},
		{"delete response omitted", foldedOriginal, foldedGenerated, `,"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`, `]}`},
		{"delete reply before its create reply", foldedOriginal, foldedGenerated, `"$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K"]}`},
		{"delete identity multiplicity", crossOriginal, crossGenerated, `"$JS.API.CONSUMER.DELETE.OBJ_C.ZWpKgKpQ"`, `"$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv"`},
		{"stream ordering around cleanup", crossOriginal, deferredGenerated, `"$JS.API.STREAM.MSG.GET.OBJ_B","$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.STREAM.INFO.OBJ_C"`, `"$JS.API.STREAM.INFO.OBJ_C","$JS.API.CONSUMER.DELETE.OBJ_B.XyJDicjv","$JS.API.STREAM.MSG.GET.OBJ_B"`},
	} {
		t.Run("rejects "+row.name, func(t *testing.T) {
			changed := strings.Replace(row.generated, row.from, row.to, 1)
			if changed == row.generated {
				t.Fatal("control did not change its input")
			}
			if generatedFixtureOutputsEqual([]byte(row.original), []byte(changed)) {
				t.Fatalf("comparison accepted changed behavior: %s", changed)
			}
		})
	}
	for _, row := range []struct {
		name, original, generated string
	}{
		{"non-JSON", "original", "generated"},
		{"missing trace", foldedOriginal, `{"case":"objectfolded/FoldedLegacy","payload":"QQ==","errors":[""]}`},
		{"non-object consumer", strings.ReplaceAll(foldedOriginal, "OBJ_A", "S"), strings.ReplaceAll(foldedGenerated, "OBJ_A", "S")},
		{"consistent consumer reuse", repeatedOriginal, strings.ReplaceAll(repeatedGenerated, "6xenvCPc", "CH3wGgby")},
		{"consistent object split", repeatedOriginal, strings.ReplaceAll(repeatedGenerated, "6xenvCPc.$O.B.C.LnaBfXf279AfqMRNkPrkTG", "6xenvCPc.$O.B.C.LnaBfXf279AfqMRNkPrkTH")},
		{"cross-bucket object identity", crossOriginal, strings.ReplaceAll(crossGenerated, "LnaBfXf279AfqMRNkPsW1O", "LnaBfXf279AfqMRNkPsViC")},
		{"reordered unrelated consumer delete", `{"case":"other","sent":["$JS.API.STREAM.INFO.S","$JS.API.CONSUMER.DELETE.S.CUSTOM12"],"answered":["$JS.API.STREAM.INFO.S","$JS.API.CONSUMER.DELETE.S.CUSTOM12"]}`, `{"case":"other","sent":["$JS.API.CONSUMER.DELETE.S.CUSTOM12","$JS.API.STREAM.INFO.S"],"answered":["$JS.API.STREAM.INFO.S","$JS.API.CONSUMER.DELETE.S.CUSTOM12"]}`},
		{"identical unmatched cleanup without create", `{"case":"other","sent":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123"],"answered":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123"]}`, `{"case":"other","sent":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123"],"answered":["$JS.API.STREAM.INFO.OBJ_A","$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123"]}`},
		{"identical extra wrong-consumer send and reply", strings.ReplaceAll(foldedGenerated, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123"`), strings.ReplaceAll(foldedGenerated, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123"`)},
		{"identical extra wrong-bucket send and reply", strings.ReplaceAll(foldedGenerated, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_B.S25zHSqX"`), strings.ReplaceAll(foldedGenerated, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_B.S25zHSqX"`)},
	} {
		t.Run("rejects "+row.name, func(t *testing.T) {
			if generatedFixtureOutputsEqual([]byte(row.original), []byte(row.generated)) {
				t.Fatal("comparison accepted output outside its nondeterministic boundary")
			}
		})
	}
	for _, row := range []struct {
		name, from, to string
	}{
		{"missing cleanup send", `,"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, ``},
		{"missing cleanup response", `,"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`, `]}`},
		{"duplicate cleanup send", `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`},
		{"duplicate cleanup response", `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`},
		{"wrong cleanup send", `$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX`, `$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123`},
		{"extra wrong-consumer cleanup", `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_A.OTHER123"`},
		{"extra wrong-bucket cleanup", `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.DELETE.OBJ_B.S25zHSqX"`},
		{"cleanup before create", `"$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K"`},
		{"cleanup reply before create reply", `"$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX","$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K"]}`},
		{"missing create reply", `"$JS.API.CONSUMER.CREATE.OBJ_A.S25zHSqX.$O.A.C.LnaBfXf279AfqMRNkPrS1K","$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`, `"$JS.API.CONSUMER.DELETE.OBJ_A.S25zHSqX"]}`},
	} {
		t.Run("rejects identical "+row.name, func(t *testing.T) {
			changed := strings.Replace(foldedGenerated, row.from, row.to, 1)
			if changed == foldedGenerated {
				t.Fatal("control did not change its input")
			}
			if generatedFixtureOutputsEqual([]byte(changed), []byte(changed)) {
				t.Fatal("comparison accepted identical incomplete cleanup")
			}
		})
	}
}

func readGeneratedEvidence(path string) ([]generatedFixtureCandidate, []audit.Record, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var candidates []generatedFixtureCandidate
	byID := map[uint64]int{}
	ends := map[uint64]string{}
	for line := range bytes.Lines(data) {
		var event struct {
			ID         uint64               `json:"id"`
			Event      string               `json:"event"`
			Subject    string               `json:"subject"`
			Store      string               `json:"store"`
			Verb       register.Verb        `json:"verb"`
			Frames     []audit.Frame        `json:"frames"`
			Evidence   *siterecord.Evidence `json:"evidence"`
			LocalAddr  string               `json:"local_addr"`
			RemoteAddr string               `json:"remote_addr"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, nil, err
		}
		if event.Event == "legacy_nil_panic" {
			return nil, nil, fmt.Errorf("fixture refused legacy_nil_panic")
		}
		if event.ID == 0 {
			return nil, nil, fmt.Errorf("recorder %s event lacks candidate identity", event.Event)
		}
		at, seen := byID[event.ID]
		switch event.Event {
		case "candidate":
			if seen || ends[event.ID] != "" {
				return nil, nil, fmt.Errorf("duplicate candidate %d", event.ID)
			}
			var evidence *siterecord.Evidence
			if event.Evidence != nil {
				evidence, err = audit.MergeEvidence(nil, event.Evidence)
				if err != nil {
					return nil, nil, err
				}
			}
			byID[event.ID] = len(candidates)
			candidates = append(candidates, generatedFixtureCandidate{Event: "candidate", LocalAddr: event.LocalAddr, RemoteAddr: event.RemoteAddr, Record: audit.Record{ID: event.ID, Subject: event.Subject, Store: event.Store, Verb: event.Verb, Frames: event.Frames, Evidence: evidence}})
		case "evidence":
			if !seen {
				return nil, nil, fmt.Errorf("orphan evidence %d", event.ID)
			}
			merged, err := audit.MergeEvidence(candidates[at].Evidence, event.Evidence)
			if err != nil {
				return nil, nil, fmt.Errorf("candidate %d: %w", event.ID, err)
			}
			candidates[at].Evidence = merged
		case "confirmed", "dropped":
			if !seen || ends[event.ID] != "" {
				return nil, nil, fmt.Errorf("orphan or duplicate terminal %d", event.ID)
			}
			ends[event.ID] = event.Event
			candidates[at].Terminal = event.Event
			if event.Event == "confirmed" {
				candidates[at].LocalAddr, candidates[at].RemoteAddr = event.LocalAddr, event.RemoteAddr
			}
		default:
			return nil, nil, fmt.Errorf("unexpected recorder event %q", event.Event)
		}
	}
	var records []audit.Record
	for _, candidate := range candidates {
		if candidate.Terminal == "" {
			return nil, nil, fmt.Errorf("candidate %d has no terminal event", candidate.ID)
		}
		if candidate.Terminal == "confirmed" {
			records = append(records, candidate.Record)
		}
	}
	return candidates, records, nil
}

func TestGeneratedFixtureSavedSiblings(t *testing.T) {
	fixture := loadGeneratedFixture(t, "callables")
	run := fixture.Run(t, "saved-siblings")
	if len(run.Records) != 2 {
		t.Fatalf("saved siblings confirmed %d requests, want 2", len(run.Records))
	}
	for i, record := range run.Records {
		want := register.SiteKey{Package: fixture.Root, Function: "savedSiblings", Call: "(github.com/nats-io/nats.go.JetStreamManager).StreamInfo", Store: "S", Ordinal: i}
		reached, unlisted, err := fixture.Consumer.Attribute(fixture.Root, []audit.Record{record})
		if err != nil || len(unlisted) != 0 || len(reached) != 1 || !reached[want] {
			t.Fatalf("request %d reached %v, unlisted %v, error %v; want %s", i, reached, unlisted, err, want)
		}
		var copy siterecord.Evidence
		data, err := json.Marshal(record.Evidence)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &copy); err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(copy.Applications, func(application siterecord.Application) bool { return application.Origin != "" })
		if at < 0 {
			t.Fatal("saved callable request has no executed origin application")
		}
		copy.Applications = slices.Delete(copy.Applications, at, at+1)
		record.Evidence = &copy
		if reached, _, err := fixture.Consumer.Attribute(fixture.Root, []audit.Record{record}); err == nil || len(reached) != 0 {
			t.Fatalf("withheld application reached %v, error %v", reached, err)
		}
	}
	reached, unlisted, err := fixture.Consumer.Attribute(fixture.Root, run.Records)
	if err != nil || len(unlisted) != 0 || len(reached) != 2 {
		t.Fatalf("both siblings reached %v, unlisted %v, error %v", reached, unlisted, err)
	}
}

func TestGeneratedFixtureRefusesSubstitutedInputs(t *testing.T) {
	fixture := loadGeneratedFixture(t, "callables")
	artifacts, workspace := t.TempDir(), t.TempDir()
	module := filepath.Join(workspace, "packages", "envoy")
	place := func(t *testing.T, path string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(t *testing.T, path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	encoded := func(t *testing.T, directory, name string, value any) string {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(directory, name)
		place(t, path, append(data, '\n'))
		return path
	}
	for _, input := range fixture.Index.Inputs {
		path := filepath.FromSlash(input.Path)
		place(t, filepath.Join(module, path), read(t, filepath.Join(fixture.module, path)))
	}
	for _, input := range fixture.Index.Workspace {
		path := filepath.FromSlash(input.Path)
		place(t, filepath.Join(workspace, path), read(t, filepath.Join(fixture.module, "..", "..", path)))
	}
	built := fixture.files
	built.Map, built.Manifest = encoded(t, artifacts, "map.json", fixture.Map), encoded(t, artifacts, "manifest.json", fixture.Manifest)
	load := func(files audit.AttributionFiles) error {
		_, err := audit.LoadAttributor(files, module, fixture.list, register.AuditSelection())
		return err
	}
	if err := load(built); err != nil {
		t.Fatalf("the build's own inputs are refused: %v", err)
	}
	const source = "internal/lint/storesites/testdata/callables/main.go"
	const added = "internal/lint/storesites/testdata/callables/added.go"
	const otherRoot = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/runner"
	for _, row := range []struct {
		name    string
		refusal string
		change  func(*testing.T, *audit.AttributionFiles)
	}{
		{"an indexed source's bytes", source, func(t *testing.T, _ *audit.AttributionFiles) {
			path := filepath.Join(module, filepath.FromSlash(source))
			original := read(t, path)
			t.Cleanup(func() { place(t, path, original) })
			place(t, path, append(slices.Clone(original), '\n'))
		}},
		{"a source added to an indexed directory", added, func(t *testing.T, _ *audit.AttributionFiles) {
			path := filepath.Join(module, filepath.FromSlash(added))
			t.Cleanup(func() {
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
			})
			place(t, path, []byte("package main\n"))
		}},
		{"a map of another root", otherRoot, func(t *testing.T, files *audit.AttributionFiles) {
			changed := *fixture.Map
			changed.Root = otherRoot
			files.Map = encoded(t, t.TempDir(), "map.json", changed)
		}},
		{"a map with two saved origins exchanged", "map.json", func(t *testing.T, files *audit.AttributionFiles) {
			changed := *fixture.Map
			changed.Origins = slices.Clone(changed.Origins)
			var saved []int
			for i, origin := range changed.Origins {
				if origin.Kind == register.ApplicationValue && origin.Source.Function == "savedSiblings" {
					saved = append(saved, i)
				}
			}
			if len(saved) != 2 {
				t.Fatalf("the map holds %d saved origins of savedSiblings, want 2", len(saved))
			}
			first, second := &changed.Origins[saved[0]], &changed.Origins[saved[1]]
			first.Source, second.Source = second.Source, first.Source
			files.Map = encoded(t, t.TempDir(), "map.json", changed)
		}},
		{"an SDK file's digest", fixture.Manifest.Prelink, func(t *testing.T, files *audit.AttributionFiles) {
			changed := *fixture.Manifest
			changed.Inputs.SDK.Files = slices.Clone(changed.Inputs.SDK.Files)
			changed.Inputs.SDK.Files[0].SHA256 = changed.Inputs.IndexSHA256
			files.Manifest = encoded(t, t.TempDir(), "manifest.json", changed)
		}},
		{"the SDK's version", fixture.Manifest.Prelink, func(t *testing.T, files *audit.AttributionFiles) {
			changed := *fixture.Manifest
			changed.Inputs.SDK.Version += ".1"
			files.Manifest = encoded(t, t.TempDir(), "manifest.json", changed)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := built
			row.change(t, &files)
			if err := load(files); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("loading the build with it changed: %v; want a refusal that names %s", err, row.refusal)
			}
		})
	}
	if err := load(built); err != nil {
		t.Fatalf("the build's own inputs are refused after each change was undone: %v", err)
	}
}
