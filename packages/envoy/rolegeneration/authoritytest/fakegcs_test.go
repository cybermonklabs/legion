package authoritytest_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolegeneration/authoritytest"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

type fixtureProcess struct {
	data, control string
	client        *storage.Client
}

type fixtureStatus struct {
	ID        string         `json:"id"`
	Mode      string         `json:"mode"`
	State     string         `json:"state"`
	Matched   int            `json:"matched"`
	Blocked   int            `json:"blocked"`
	Responded int            `json:"responded"`
	Cancelled int            `json:"cancelled"`
	Trace     []fixtureEvent `json:"trace"`
	Overflow  bool           `json:"overflow"`
}

type fixtureEvent struct {
	Sequence              int    `json:"sequence"`
	Kind                  string `json:"kind"`
	API                   string `json:"api"`
	Method                string `json:"method"`
	Bucket                string `json:"bucket"`
	Object                string `json:"object"`
	Generation            string `json:"generation"`
	IfGenerationMatch     string `json:"if_generation_match"`
	IfMetagenerationMatch string `json:"if_metageneration_match"`
	State                 string `json:"state"`
	Status                int    `json:"status"`
	ResponseGeneration    string `json:"response_generation"`
	ResponseTimeCreated   string `json:"response_time_created"`
	InjectedWireFault     bool   `json:"injected_wire_fault"`
	WithAuthorization     bool   `json:"with_authorization"`
}

func startFixture(t *testing.T, sdk, control bool) *fixtureProcess {
	t.Helper()
	binary := fixtureBinary(t)
	args := []string{"-listen=127.0.0.1:0", "-root=" + t.TempDir()}
	if sdk {
		args = append(args, "-enable-sdk-media")
	}
	if control {
		args = append(args, "-control-listen=127.0.0.1:0")
	}
	process := cmdtest.Start(t, "fakegcs", exec.Command(binary, args...))
	fixture := testwait.UntilChanged(t, "fakegcs to report its data and optional control listeners", func() (*fixtureProcess, bool, <-chan struct{}) {
		output, changed := process.Output.Snapshot()
		lines := strings.Split(output, "\n")
		lines = lines[:len(lines)-1]
		f := &fixtureProcess{}
		for _, line := range lines {
			if host, port, err := net.SplitHostPort(line); err == nil && net.ParseIP(host).IsLoopback() && port != "" {
				f.data = "http://" + line
			}
		}
		for _, line := range lines {
			if address, ok := strings.CutPrefix(line, "FAKEGCS_CONTROL_ADDR="); ok {
				if _, _, err := net.SplitHostPort(address); err == nil {
					f.control = "http://" + address
				}
			}
		}
		select {
		case <-process.Exited:
			t.Fatalf("fakegcs exited before readiness: %s", output)
		default:
		}
		return f, f.data != "" && (!control || f.control != ""), changed
	})
	t.Setenv("STORAGE_EMULATOR_HOST", strings.TrimPrefix(fixture.data, "http://"))
	fixture.client = fixtureClient(t, true)
	return fixture
}

func fixtureBinary(t testing.TB) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "fakegcs", Dir: "../../../daemon/internal/repocache/fakegcs/cmd/fakegcs"})
}

func fixtureClient(t testing.TB, jsonReads bool) *storage.Client {
	t.Helper()
	var client *storage.Client
	var err error
	if jsonReads {
		client, err = storage.NewClient(t.Context(), storage.WithJSONReads())
	} else {
		client, err = storage.NewClient(t.Context(), storage.WithXMLReads())
	}
	if err != nil {
		t.Fatalf("open SDK client through STORAGE_EMULATOR_HOST: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func fixtureWrite(t testing.TB, handle *storage.ObjectHandle, body string) *storage.ObjectAttrs {
	t.Helper()
	w := handle.NewWriter(t.Context())
	w.ChunkSize = 0
	w.ContentType = "application/json"
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("write through SDK: %v", err)
	}
	return w.Attrs()
}

func fixtureBody(t testing.TB, handle *storage.ObjectHandle) string {
	t.Helper()
	r, err := handle.NewReader(t.Context())
	if err != nil {
		t.Fatalf("open pinned SDK media: %v", err)
	}
	defer r.Close()
	body, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read pinned SDK media: %v", err)
	}
	return string(body)
}

func fixtureRequest(t testing.TB, ctx context.Context, method, address, body string, want int, out any) {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(r)
	if err != nil {
		t.Fatalf("%s %s: %v", method, address, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != want {
		t.Fatalf("%s %s = %d %s, %v; want %d", method, address, response.StatusCode, raw, err, want)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
}

func (f *fixtureProcess) arm(t testing.TB, id, name string, attrs *storage.ObjectAttrs, mode string) {
	t.Helper()
	body := map[string]any{"id": id, "bucket": fakeBucket, "object": name, "generation": strconv.FormatInt(attrs.Generation, 10), "mode": mode, "timeout_ms": 60000}
	if mode == "mismatch_once" {
		body["mismatch_generation"] = strconv.FormatInt(attrs.Generation+1, 10)
		body["mismatch_time_created"] = attrs.Created.Add(-time.Hour).Format(time.RFC3339Nano)
	}
	raw, _ := json.Marshal(body)
	var status fixtureStatus
	fixtureRequest(t, t.Context(), "POST", f.control+"/_test/metadata/arm", string(raw), 200, &status)
	if status.State != "armed" || status.Matched != 0 || status.Blocked != 0 || status.Responded != 0 {
		t.Fatalf("arm fabricated a request event: %+v", status)
	}
}

func (f *fixtureProcess) status(t testing.TB, id string) fixtureStatus {
	t.Helper()
	var status fixtureStatus
	fixtureRequest(t, t.Context(), "GET", f.control+"/_test/metadata/status?id="+id, "", 200, &status)
	return status
}

func (f *fixtureProcess) blocked(t testing.TB, id string) fixtureStatus {
	t.Helper()
	var status fixtureStatus
	fixtureRequest(t, t.Context(), "GET", f.control+"/_test/metadata/wait?id="+id+"&timeout_ms=3000", "", 200, &status)
	if status.Blocked < 1 || status.Matched < status.Blocked || status.State != "holding" || status.Overflow {
		t.Fatalf("wait returned without an actual held request: %+v", status)
	}
	return status
}

func (f *fixtureProcess) release(t testing.TB, id string) {
	t.Helper()
	fixtureRequest(t, t.Context(), "POST", f.control+"/_test/metadata/release", `{"id":"`+id+`"}`, 200, nil)
}

func (f *fixtureProcess) settled(t *testing.T, id string, responded, cancelled int) fixtureStatus {
	t.Helper()
	return testwait.Until(t, "selected handlers to finish", func() (fixtureStatus, bool) {
		s := f.status(t, id)
		return s, s.Blocked == 0 && s.Responded == responded && s.Cancelled == cancelled
	})
}

func TestTheSuiteOnTheFakeGCSCommand(t *testing.T) {
	f := startFixture(t, true, false)
	authoritytest.Run(t, func(t *testing.T) authoritytest.Store {
		name := strings.ReplaceAll(t.Name(), "/", "-")
		return authoritytest.Store{
			Backend: rolegeneration.New(f.client, fakeBucket, name),
			Reopen: func(t testing.TB) rolegeneration.Backend {
				return rolegeneration.New(fixtureClient(t, true), fakeBucket, name)
			},
			Delete: func(t testing.TB) {
				if err := f.client.Bucket(fakeBucket).Object(name).Delete(t.Context()); err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
					t.Fatal(err)
				}
			},
		}
	})
}

func TestFakeGCSCommandSDKPinningAndMetadataPatch(t *testing.T) {
	f := startFixture(t, true, true)
	h := f.client.Bucket(fakeBucket).Object(fakeName)
	before := time.Now().Add(-time.Millisecond)
	made := fixtureWrite(t, h.If(storage.Conditions{DoesNotExist: true}), `{"version":1}`)
	if made.Created.Before(before) || made.Created.After(time.Now()) || !made.Updated.Equal(made.Created) || made.Metageneration != 1 {
		t.Fatalf("SDK upload attributes = %+v; want server creation time and metageneration 1", made)
	}
	f.arm(t, "capture", "not-selected", made, "hold")
	pinned, err := h.Generation(made.Generation).Attrs(t.Context())
	if err != nil || !pinned.Created.Equal(made.Created) {
		t.Fatalf("generation-pinned metadata = %+v, %v", pinned, err)
	}
	for _, jsonReads := range []bool{true, false} {
		client := fixtureClient(t, jsonReads)
		if body := fixtureBody(t, client.Bucket(fakeBucket).Object(fakeName).Generation(made.Generation)); body != `{"version":1}` {
			t.Fatalf("JSON reads %t returned %q", jsonReads, body)
		}
	}
	patched, err := h.Generation(made.Generation).If(storage.Conditions{MetagenerationMatch: 1}).Update(t.Context(), storage.ObjectAttrsToUpdate{Metadata: map[string]string{"label": "patched"}})
	if err != nil || patched.Generation != made.Generation || !patched.Created.Equal(made.Created) || !patched.Updated.After(made.Updated) || patched.Metageneration != 2 || patched.Metadata["label"] != "patched" {
		t.Fatalf("metadata PATCH = %+v, %v; want unchanged creation/generation and advanced updated/metageneration", patched, err)
	}
	_, err = h.If(storage.Conditions{MetagenerationMatch: 1}).Update(t.Context(), storage.ObjectAttrsToUpdate{Metadata: map[string]string{"label": "stale"}})
	var api *googleapi.Error
	if !errors.As(err, &api) || api.Code != 412 {
		t.Fatalf("PATCH with stale metageneration = %v; want 412", err)
	}
	backend := rolegeneration.New(f.client, fakeBucket, fakeName)
	version, err := backend.At(t.Context(), strconv.FormatInt(made.Generation, 10))
	if err != nil || !version.Created.Equal(made.Created) || string(version.Raw) != `{"version":1}` {
		t.Fatalf("production backend after PATCH = %+v, %v", version, err)
	}
	fixtureWrite(t, h.If(storage.Conditions{GenerationMatch: made.Generation}), `{"version":2}`)
	if _, err := h.Generation(made.Generation).Attrs(t.Context()); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("metadata of noncurrent generation = %v; want not found", err)
	}
	if _, err := h.Generation(made.Generation).NewReader(t.Context()); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("media of noncurrent generation = %v; want not found", err)
	}
	if _, err := h.Generation(made.Generation).Update(t.Context(), storage.ObjectAttrsToUpdate{Metadata: map[string]string{"label": "old"}}); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("PATCH of noncurrent generation = %v; want not found", err)
	}
	s := f.status(t, "capture")
	metadata, jsonMedia, xmlMedia, patch, createCondition := false, false, false, false, false
	for _, event := range s.Trace {
		if event.WithAuthorization {
			t.Fatal("SDK emulator request carried authentication")
		}
		metadata = metadata || event.Kind == "metadata" && event.Generation == strconv.FormatInt(made.Generation, 10)
		jsonMedia = jsonMedia || event.Kind == "media" && event.API == "json" && event.State == "responded" && event.Status == 200 && event.Generation == strconv.FormatInt(made.Generation, 10)
		xmlMedia = xmlMedia || event.Kind == "media" && event.API == "xml" && event.State == "responded" && event.Status == 200 && event.Generation == strconv.FormatInt(made.Generation, 10)
		patch = patch || event.Method == "PATCH" && event.IfMetagenerationMatch == "1" && event.Status == 200
		createCondition = createCondition || event.Kind == "mutation" && event.IfGenerationMatch == strconv.FormatInt(made.Generation, 10)
	}
	if !metadata || !jsonMedia || !xmlMedia || !patch || !createCondition || s.Overflow {
		t.Fatalf("SDK request selectors or PATCH absent from trace: %+v", s)
	}
	f.release(t, "capture")
}

func TestFakeGCSCommandMetadataGateKeepsMediaAndMutationsLive(t *testing.T) {
	f := startFixture(t, true, true)
	h := f.client.Bucket(fakeBucket).Object(fakeName)
	made := fixtureWrite(t, h, `{"version":1}`)
	f.arm(t, "held", fakeName, made, "hold")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := h.Generation(made.Generation).Attrs(ctx); done <- err }()
	f.blocked(t, "held")
	select {
	case err := <-done:
		t.Fatalf("metadata returned before release: %v", err)
	default:
	}
	if body := fixtureBody(t, h.Generation(made.Generation)); body != `{"version":1}` {
		t.Fatalf("media while metadata blocked = %q", body)
	}
	if current, err := rolegeneration.New(f.client, fakeBucket, fakeName).Current(t.Context()); err != nil || string(current.Raw) != `{"version":1}` {
		t.Fatalf("same-object unpinned authority probe while metadata blocked = %+v, %v", current, err)
	}
	other := f.client.Bucket(fakeBucket).Object("other/authority.json")
	backend := rolegeneration.New(f.client, fakeBucket, "other/authority.json")
	if _, err := backend.Create(t.Context(), []byte(`{"authority":1}`)); err != nil {
		t.Fatalf("unrelated authority create: %v", err)
	}
	if _, err := backend.Current(t.Context()); err != nil {
		t.Fatalf("unrelated authority probe: %v", err)
	}
	if _, err := h.Update(t.Context(), storage.ObjectAttrsToUpdate{Metadata: map[string]string{"live": "yes"}}); err != nil {
		t.Fatalf("mutation while metadata blocked: %v", err)
	}
	if err := other.Delete(t.Context()); err != nil {
		t.Fatalf("unrelated delete while metadata blocked: %v", err)
	}
	f.release(t, "held")
	if err := testwait.Receive(t, "metadata after release", done); err != nil {
		t.Fatal(err)
	}
	s := f.settled(t, "held", 1, 0)
	if s.State != "released" || s.Matched != 1 || s.Overflow {
		t.Fatalf("released status = %+v", s)
	}
	media, mutation, blocked, responded := false, false, 0, 0
	for _, event := range s.Trace {
		if event.State == "blocked" {
			blocked = event.Sequence
		}
		if event.Kind == "metadata" && event.Object == fakeName && event.Generation == strconv.FormatInt(made.Generation, 10) && event.State == "responded" {
			responded = event.Sequence
		}
		if event.Kind == "media" && event.State == "responded" && blocked > 0 && responded == 0 {
			media = true
		}
		if event.Kind == "mutation" && event.State == "responded" && blocked > 0 && responded == 0 {
			mutation = true
		}
	}
	if !media || !mutation || blocked == 0 || responded <= blocked {
		t.Fatalf("trace does not prove progress between block and metadata response: %+v", s)
	}
	fixtureRequest(t, t.Context(), "GET", f.control+"/_test/metadata/wait?id=held&timeout_ms=1", "", 409, nil)
	f.release(t, "held")
}

func TestFakeGCSCommandMetadataCancellationAndMismatchOnce(t *testing.T) {
	f := startFixture(t, true, true)
	h := f.client.Bucket(fakeBucket).Object(fakeName)
	made := fixtureWrite(t, h, `{"version":1}`)
	f.arm(t, "cancelled", fakeName, made, "hold")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := h.Generation(made.Generation).Attrs(ctx)
		done <- err
	}()
	f.blocked(t, "cancelled")
	cancel()
	if err := testwait.Receive(t, "cancelled SDK metadata", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled SDK read = %v", err)
	}
	f.settled(t, "cancelled", 0, 1)
	f.release(t, "cancelled")
	if status := f.status(t, "cancelled"); status.Responded != 0 {
		t.Fatalf("cancelled request wrote a late response: %+v", status)
	}
	f.arm(t, "mismatch", fakeName, made, "mismatch_once")
	type answer struct {
		attrs *storage.ObjectAttrs
		err   error
	}
	answers := make(chan answer, 2)
	for range 2 {
		go func() {
			attrs, err := h.Generation(made.Generation).Attrs(t.Context())
			answers <- answer{attrs, err}
		}()
	}
	testwait.Until(t, "both SDK metadata requests to block", func() (fixtureStatus, bool) {
		s := f.status(t, "mismatch")
		return s, s.Blocked == 2
	})
	f.release(t, "mismatch")
	mismatches := 0
	for range 2 {
		a := testwait.Receive(t, "released SDK metadata", answers)
		if a.err != nil {
			t.Fatal(a.err)
		}
		if a.attrs.Generation == made.Generation+1 && a.attrs.Created.Equal(made.Created.Add(-time.Hour)) {
			mismatches++
		} else if a.attrs.Generation != made.Generation || !a.attrs.Created.Equal(made.Created) {
			t.Fatalf("unexpected released attributes: %+v", a.attrs)
		}
	}
	if mismatches != 1 {
		t.Fatalf("%d injected mismatches; want exactly one", mismatches)
	}
	status := f.settled(t, "mismatch", 2, 0)
	injected := 0
	for _, event := range status.Trace {
		if event.InjectedWireFault && event.State == "responded" {
			injected++
		}
	}
	if injected != 1 {
		t.Fatalf("trace has %d injected wire responses: %+v", injected, status)
	}
	again, err := h.Generation(made.Generation).Attrs(t.Context())
	if err != nil || again.Generation != made.Generation || !again.Created.Equal(made.Created) || fixtureBody(t, h.Generation(made.Generation)) != `{"version":1}` {
		t.Fatalf("wire fault changed stored data: %+v, %v", again, err)
	}
}

func TestFakeGCSCommandRejectsMismatchedPinnedMetadata(t *testing.T) {
	f := startFixture(t, true, true)
	h := f.client.Bucket(fakeBucket).Object(fakeName)
	made := fixtureWrite(t, h, `{"version":1}`)
	backend := rolegeneration.New(f.client, fakeBucket, fakeName)
	if _, err := backend.At(t.Context(), strconv.FormatInt(made.Generation, 10)); err != nil {
		t.Fatal(err)
	}
	f.arm(t, "pin", fakeName, made, "mismatch_once")
	done := make(chan error, 1)
	go func() {
		_, err := backend.At(t.Context(), strconv.FormatInt(made.Generation, 10))
		done <- err
	}()
	f.blocked(t, "pin")
	if body := fixtureBody(t, h.Generation(made.Generation)); body != `{"version":1}` {
		t.Fatalf("mismatch gate blocked media: %q", body)
	}
	f.release(t, "pin")
	if err := testwait.Receive(t, "production backend to reject inconsistent metadata", done); err == nil {
		t.Fatal("production backend accepted metadata for another pinned generation")
	}
	status := f.settled(t, "pin", 1, 0)
	if status.Overflow {
		t.Fatalf("mismatch setup overflow: %+v", status)
	}
	version, err := backend.At(t.Context(), strconv.FormatInt(made.Generation, 10))
	if err != nil || version.Token != strconv.FormatInt(made.Generation, 10) || !version.Created.Equal(made.Created) || string(version.Raw) != `{"version":1}` {
		t.Fatalf("matching reread after wire fault = %+v, %v", version, err)
	}
}

func TestFakeGCSCommandControlValidationAndBounds(t *testing.T) {
	f := startFixture(t, true, true)
	h := f.client.Bucket(fakeBucket).Object(fakeName)
	made := fixtureWrite(t, h, "body")
	valid := fmt.Sprintf(`{"id":"gate","bucket":%q,"object":%q,"generation":"%d","mode":"hold","timeout_ms":60000}`, fakeBucket, fakeName, made.Generation)
	for _, bad := range []string{
		`null`,
		`{}`,
		valid + `{}`,
		strings.Replace(valid, `"gate"`, `"bad id"`, 1),
		strings.Replace(valid, `"timeout_ms":60000`, `"timeout_ms":0`, 1),
		strings.Replace(valid, `"timeout_ms":60000`, `"timeout_ms":300001`, 1),
		strings.Replace(valid, `"timeout_ms":60000`, `"timeout_ms":1.5`, 1),
		strings.Replace(valid, `"hold"`, `"unknown"`, 1),
		strings.Replace(valid, `"hold"`, `"mismatch_once"`, 1),
		strings.Replace(valid, `"gate"`, `"`+strings.Repeat("x", 65)+`"`, 1),
		strings.Replace(valid, `"hold"`, `"hold","extra":true`, 1),
		strings.Repeat(" ", 16384) + valid,
	} {
		fixtureRequest(t, t.Context(), "POST", f.control+"/_test/metadata/arm", bad, 400, nil)
	}
	fixtureRequest(t, t.Context(), "GET", f.control+"/_test/metadata/status?id=unknown", "", 404, nil)
	fixtureRequest(t, t.Context(), "POST", f.control+"/_test/metadata/release", `{"id":"unknown"}`, 404, nil)
	fixtureRequest(t, t.Context(), "POST", f.control+"/_test/metadata/arm", valid, 200, nil)
	fixtureRequest(t, t.Context(), "POST", f.control+"/_test/metadata/arm", valid, 409, nil)
	fixtureRequest(t, t.Context(), "GET", f.control+"/_test/metadata/wait?id=gate&timeout_ms=1", "", 408, nil)
	for _, timeout := range []string{"0", "300001", "1.5", ""} {
		fixtureRequest(t, t.Context(), "GET", f.control+"/_test/metadata/wait?id=gate&timeout_ms="+timeout, "", 400, nil)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	waiting := make(chan error, 1)
	go func() {
		r, _ := http.NewRequestWithContext(cancelled, "GET", f.control+"/_test/metadata/wait?id=gate&timeout_ms=3000", nil)
		response, err := http.DefaultClient.Do(r)
		if response != nil {
			response.Body.Close()
		}
		waiting <- err
	}()
	cancel()
	if err := testwait.Receive(t, "cancelled control wait", waiting); !errors.Is(err, context.Canceled) {
		t.Fatalf("control wait cancellation: %v", err)
	}
	if s := f.status(t, "gate"); s.State != "armed" || s.Matched != 0 {
		t.Fatalf("control wait changed gate: %+v", s)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 16)
	address := f.data + "/storage/v1/b/" + fakeBucket + "/o/" + url.PathEscape(fakeName) + "?generation=" + strconv.FormatInt(made.Generation, 10)
	for range 16 {
		go func() {
			r, _ := http.NewRequestWithContext(ctx, "GET", address, nil)
			response, err := http.DefaultClient.Do(r)
			if response != nil {
				response.Body.Close()
			}
			done <- err
		}()
	}
	testwait.Until(t, "sixteen selected requests to block", func() (fixtureStatus, bool) {
		s := f.status(t, "gate")
		return s, s.Blocked == 16
	})
	fixtureRequest(t, t.Context(), "GET", address, "", 503, nil)
	if s := f.status(t, "gate"); !s.Overflow || s.Blocked != 16 || s.Matched != 17 {
		t.Fatalf("overflow did not refuse excess request: %+v", s)
	}
	stop()
	for range 16 {
		if err := testwait.Receive(t, "selected request cancellation", done); !errors.Is(err, context.Canceled) {
			t.Fatalf("selected request: %v", err)
		}
	}
	f.settled(t, "gate", 1, 16)
	f.release(t, "gate")
	f.arm(t, "trace", "other-object", made, "hold")
	for range 130 {
		fixtureRequest(t, t.Context(), "GET", address, "", 200, nil)
	}
	if s := f.status(t, "trace"); !s.Overflow || len(s.Trace) != 256 {
		t.Fatalf("trace bound = %+v", s)
	}
	f.release(t, "trace")
	expiring := strings.Replace(strings.Replace(valid, `"gate"`, `"expiry"`, 1), `"timeout_ms":60000`, `"timeout_ms":20`, 1)
	fixtureRequest(t, t.Context(), "POST", f.control+"/_test/metadata/arm", expiring, 200, nil)
	fixtureRequest(t, t.Context(), "GET", f.control+"/_test/metadata/wait?id=expiry&timeout_ms=3000", "", 409, nil)
	if s := f.status(t, "expiry"); s.State != "expired" || s.Matched != 0 || s.Responded != 0 {
		t.Fatalf("expiry fabricated an SDK operation: %+v", s)
	}
}

func TestFakeGCSCommandDefaultsRefuseUnsignedMedia(t *testing.T) {
	f := startFixture(t, false, false)
	h := f.client.Bucket(fakeBucket).Object(fakeName)
	made := fixtureWrite(t, h, "body")
	fixtureRequest(t, t.Context(), "GET", f.data+"/"+fakeBucket+"/"+fakeName+"?generation="+strconv.FormatInt(made.Generation, 10), "", 403, nil)
	fixtureRequest(t, t.Context(), "GET", f.data+"/storage/v1/b/"+fakeBucket+"/o/"+url.PathEscape(fakeName)+"?alt=media", "", 400, nil)
	fixtureRequest(t, t.Context(), "POST", f.data+"/_test/metadata/arm", `{}`, 405, nil)
	if body := fixtureBodyError(h, t.Context()); body == nil {
		t.Fatal("default-off SDK media read succeeded")
	}
}

func TestFakeGCSCommandKeepsSignedDownloadVerification(t *testing.T) {
	for _, sdk := range []bool{false, true} {
		t.Run(strconv.FormatBool(sdk), func(t *testing.T) {
			f := startFixture(t, sdk, false)
			fixtureWrite(t, f.client.Bucket(fakeBucket).Object(fakeName), "body")
			const email = "legion-cache@example-project.iam.gserviceaccount.com"
			address, err := storage.SignedURL(fakeBucket, fakeName, &storage.SignedURLOptions{
				Scheme:         storage.SigningSchemeV4,
				GoogleAccessID: email,
				Method:         http.MethodGet,
				Expires:        time.Now().Add(time.Minute),
				Insecure:       true,
				Hostname:       strings.TrimPrefix(f.data, "http://"),
				SignBytes: func(payload []byte) ([]byte, error) {
					body, err := json.Marshal(map[string]string{"payload": base64.StdEncoding.EncodeToString(payload)})
					if err != nil {
						return nil, err
					}
					var response struct {
						SignedBlob string `json:"signedBlob"`
					}
					fixtureRequest(t, t.Context(), "POST", f.data+"/v1/projects/-/serviceAccounts/"+email+":signBlob", string(body), 200, &response)
					return base64.StdEncoding.DecodeString(response.SignedBlob)
				},
			})
			if err != nil {
				t.Fatalf("sign with the SDK and fixture signBlob: %v", err)
			}
			response, err := http.Get(address)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil || response.StatusCode != 200 || string(body) != "body" {
				t.Fatalf("signed download = %d %q, %v", response.StatusCode, body, err)
			}
			u, err := url.Parse(address)
			if err != nil {
				t.Fatal(err)
			}
			query := u.Query()
			signature := query.Get("X-Goog-Signature")
			if signature == "" {
				t.Fatal("SDK signed URL has no signature")
			}
			first := "0"
			if signature[0] == '0' {
				first = "1"
			}
			query.Set("X-Goog-Signature", first+signature[1:])
			u.RawQuery = query.Encode()
			fixtureRequest(t, t.Context(), "GET", u.String(), "", 403, nil)
		})
	}
}

func fixtureBodyError(h *storage.ObjectHandle, ctx context.Context) error {
	r, err := h.NewReader(ctx)
	if r != nil {
		r.Close()
	}
	return err
}

func TestFakeGCSCommandControlListenerRejectsNonLoopback(t *testing.T) {
	binary := fixtureBinary(t)
	for _, address := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "example.invalid:0"} {
		cmd := exec.CommandContext(t.Context(), binary, "-root="+t.TempDir(), "-control-listen="+address)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err == nil || stdout.Len() != 0 {
			t.Fatalf("control listener %s: %v, stdout %q, stderr %q; want refusal before data announcement", address, err, stdout.String(), stderr.String())
		}
	}
}
