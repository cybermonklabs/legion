//go:build testhooks

package documents_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

const artifactMultipartEligibilityChild = "DISPATCH_MULTIPART_ELIGIBILITY_CHILD"

const artifactMultipartEligibilityActor = `{"kind":"session","id":"` + apitest.AgentSession + `"}`

const artifactMultipartEligibilityWrongActor = `{"kind":"session","id":"01a1058e-f14f-7684-87eb-3dc885955552"}`

const (
	artifactMultipartRaisedCounts  = "multipartmaxparts=2000,multipartmaxheaders=20000"
	artifactMultipartLoweredCounts = "multipartmaxparts=5,multipartmaxheaders=8"
)

type artifactMultipartEligibilityPart struct {
	headers string
	body    string
}

func artifactMultipartEligibilityText(name, value string) artifactMultipartEligibilityPart {
	return artifactMultipartEligibilityPart{
		headers: "Content-Disposition: form-data; name=\"" + name + "\"\r\n",
		body:    value,
	}
}

func artifactMultipartEligibilityFile(value string) artifactMultipartEligibilityPart {
	return artifactMultipartEligibilityPart{
		headers: "Content-Disposition: form-data; name=\"file\"; filename=\"eligibility.bin\"\r\n",
		body:    value,
	}
}

func artifactMultipartEligibilityQuotedPrintable(part artifactMultipartEligibilityPart) artifactMultipartEligibilityPart {
	part.headers += "Content-Transfer-Encoding: quoted-printable\r\n"
	return part
}

var (
	artifactMultipartEligibilityBadHeader   = artifactMultipartEligibilityPart{headers: "not a MIME header\r\n"}
	artifactMultipartEligibilityBadDecoded  = artifactMultipartEligibilityQuotedPrintable(artifactMultipartEligibilityText("metadata", "\x01"))
	artifactMultipartEligibilityHeaderCount = artifactMultipartEligibilityPart{
		headers: artifactMultipartEligibilityText("metadata", "").headers + strings.Repeat("X-Count:\r\n", 8),
	}
)

func artifactMultipartEligibilityQuoted(size int) string {
	const width = 64
	return strings.Repeat(strings.Repeat("=41", width)+"=\r\n", size/width) + strings.Repeat("=41", size%width)
}

func artifactMultipartEligibilityBody(parts ...artifactMultipartEligibilityPart) ([]byte, string) {
	const boundary = "artifact-eligibility"
	var body bytes.Buffer
	for _, part := range parts {
		body.WriteString("--" + boundary + "\r\n")
		body.WriteString(part.headers)
		body.WriteString("\r\n")
		body.WriteString(part.body)
		body.WriteString("\r\n")
	}
	body.WriteString("--" + boundary + "--\r\n")
	return body.Bytes(), "multipart/form-data; boundary=" + boundary
}

type artifactMultipartEligibilityResult struct {
	established bool
	status      int
	code        string
	message     string
}

func compareArtifactMultipartEligibility(t *testing.T, body []byte, contentType, query string, ordinaryWrap, discardedWrap func(io.Reader) io.Reader) artifactMultipartEligibilityResult {
	t.Helper()
	if int64(len(body)) > core.KeyedBodyMaxForTest {
		t.Fatalf("eligibility fixture has %d bytes, want at most %d", len(body), core.KeyedBodyMaxForTest)
	}
	request := func(wrap func(io.Reader) io.Reader) *http.Request {
		var source io.Reader = bytes.NewReader(body)
		if wrap != nil {
			source = wrap(source)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+apitest.AgentSession+"/artifacts", source)
		r.Header.Set("Content-Type", contentType)
		r.URL.RawQuery = query
		r.SetPathValue("session_id", apitest.AgentSession)
		return r
	}
	ordinary := request(ordinaryWrap)
	input, file, established, ordinaryErr := api.ServerMultipartArtifactUploadForTest((&api.ServerForTest{Server: &core.Server{}}), ordinary)
	if file != nil {
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if ordinary.MultipartForm != nil {
		if err := ordinary.MultipartForm.RemoveAll(); err != nil {
			t.Fatal(err)
		}
	}
	classify := func(err error) artifactMultipartEligibilityResult {
		if err == nil {
			return artifactMultipartEligibilityResult{}
		}
		var refusal *apicode.Refused
		if !errors.As(err, &refusal) {
			t.Fatalf("multipart refusal has type %T: %v, want an API error", err, err)
		}
		code, status, _ := apirefusal.VersionPair(apirefusal.V1, refusal.Code)
		return artifactMultipartEligibilityResult{status: status, code: code, message: refusal.Message}
	}
	want := classify(ordinaryErr)
	want.established = established
	discarded := request(discardedWrap)
	actor, repeatedErr := documents.RepeatedUploadActorForTest(discarded, core.ArtifactUploadMediaTypeForTest(discarded))
	got := classify(repeatedErr)
	got.established = repeatedErr == nil
	if got.established != want.established {
		t.Errorf("discarded admission=%v (%d %s %q), ordinary admission=%v (%d %s %q)",
			got.established, got.status, got.code, got.message, want.established, want.status, want.code, want.message)
	}
	if !want.established {
		if ordinaryErr == nil {
			t.Fatal("ordinary parsing established no admission and returned no refusal")
		}
		if got.status != want.status || got.code != want.code || got.message != want.message {
			t.Errorf("discarded refusal=%d %s %q, want ordinary refusal=%d %s %q",
				got.status, got.code, got.message, want.status, want.code, want.message)
		}
	} else if !reflect.DeepEqual(actor, core.ArtifactUploadInputSuppliedForTest(&input)) {
		t.Errorf("discarded actor=%+v, want ordinary actor=%+v", actor, core.ArtifactUploadInputSuppliedForTest(&input))
	}
	return want
}

func runArtifactMultipartEligibilityProcess(t *testing.T, mode string, godebug *string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name, _, _ := strings.Cut(t.Name(), "/")
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^"+name+"$", "-test.v", "-test.timeout=3m")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GODEBUG=") && !strings.HasPrefix(entry, artifactMultipartEligibilityChild+"=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, artifactMultipartEligibilityChild+"="+mode)
	if godebug != nil {
		cmd.Env = append(cmd.Env, "GODEBUG="+*godebug)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated multipart eligibility %s: %v\n%s", mode, err, output)
	}
	t.Logf("isolated multipart eligibility %s:\n%s", mode, output)
}

type artifactMultipartEligibilityRow struct {
	name        string
	parts       []artifactMultipartEligibilityPart
	query       string
	established bool
	status      int
	code        string
	message     string
}

func runArtifactMultipartEligibilityRows(t *testing.T, setting string, rows func() []artifactMultipartEligibilityRow) {
	t.Helper()
	if os.Getenv(artifactMultipartEligibilityChild) != "rows" {
		runArtifactMultipartEligibilityProcess(t, "rows", &setting)
		return
	}
	debug.SetGCPercent(50)
	for _, row := range rows() {
		t.Run(row.name, func(t *testing.T) {
			body, contentType := artifactMultipartEligibilityBody(row.parts...)
			got := compareArtifactMultipartEligibility(t, body, contentType, row.query, nil, nil)
			if got.established != row.established || got.status != row.status || got.code != row.code || row.message != "" && got.message != row.message {
				t.Errorf("ordinary result=%+v, want admission=%v status=%d code=%s message=%q", got, row.established, row.status, row.code, row.message)
			}
		})
	}
}

func TestArtifactMultipartEligibilityMatchesOrdinaryTextBudget(t *testing.T) {
	t.Parallel()
	runArtifactMultipartEligibilityRows(t, artifactMultipartRaisedCounts, func() []artifactMultipartEligibilityRow {
		actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
		wrongActor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityWrongActor)
		text10 := strings.Repeat("t", 10<<20)
		text12 := strings.Repeat("t", 12<<20)
		exactText := (11 << 20) - len("actor") - 200 - len(artifactMultipartEligibilityActor) - len("metadata") - 200
		return []artifactMultipartEligibilityRow{
			{name: "own-actor-within-text-budget", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("metadata", text10)}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "wrong-actor-within-text-budget", parts: []artifactMultipartEligibilityPart{wrongActor, artifactMultipartEligibilityText("metadata", text10)}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "own-actor-over-text-budget", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("metadata", text12)}, status: 413, code: "CAP_EXCEEDED"},
			{name: "wrong-actor-over-text-budget", parts: []artifactMultipartEligibilityPart{wrongActor, artifactMultipartEligibilityText("metadata", text12)}, status: 413, code: "CAP_EXCEEDED"},
			{name: "text-budget-exact-including-name-overhead", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("metadata", text12[:exactText])}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "text-budget-one-byte-over", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("metadata", text12[:exactText+1])}, status: 413, code: "CAP_EXCEEDED"},
		}
	})
}

func TestArtifactMultipartEligibilityMatchesOrdinaryHeaderMemory(t *testing.T) {
	t.Parallel()
	runArtifactMultipartEligibilityRows(t, artifactMultipartRaisedCounts, func() []artifactMultipartEligibilityRow {
		actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
		text10 := strings.Repeat("t", 10<<20)
		header6 := "X-Metadata: " + strings.Repeat("h", 6<<20) + "\r\n"
		textHeader := artifactMultipartEligibilityText("metadata", "")
		textHeader.headers += header6
		fileHeader := artifactMultipartEligibilityFile("")
		fileHeader.headers += header6
		unnamedHeader := artifactMultipartEligibilityPart{headers: header6}
		removedTransfer := artifactMultipartEligibilityFile("payload")
		removedTransfer.headers += "Content-Transfer-Encoding: quoted-printable\r\nContent-Transfer-Encoding: " + strings.Repeat("h", 6<<20) + "\r\n"
		return []artifactMultipartEligibilityRow{
			{name: "text-header-memory-is-not-cumulative", parts: []artifactMultipartEligibilityPart{actor, textHeader, textHeader}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "file-header-memory-is-cumulative", parts: []artifactMultipartEligibilityPart{actor, fileHeader, fileHeader}, status: 413, code: "CAP_EXCEEDED"},
			{name: "later-unnamed-header-uses-remaining-memory", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("metadata", text10[:6<<20]), unnamedHeader}, status: 413, code: "CAP_EXCEEDED"},
			{name: "earlier-unnamed-header-does-not-charge-text-memory", parts: []artifactMultipartEligibilityPart{actor, unnamedHeader, artifactMultipartEligibilityText("metadata", text10[:6<<20])}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "quoted-printable-removes-all-transfer-header-value-charges", parts: []artifactMultipartEligibilityPart{actor, removedTransfer, artifactMultipartEligibilityText("metadata", text10)}, established: true},
		}
	})
}

func TestArtifactMultipartEligibilityMatchesOrdinaryDecodedFileBudget(t *testing.T) {
	t.Parallel()
	runArtifactMultipartEligibilityRows(t, artifactMultipartRaisedCounts, func() []artifactMultipartEligibilityRow {
		actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
		text10 := strings.Repeat("t", 10<<20)
		quotedFile := func(size int) artifactMultipartEligibilityPart {
			return artifactMultipartEligibilityQuotedPrintable(artifactMultipartEligibilityFile(artifactMultipartEligibilityQuoted(size)))
		}
		return []artifactMultipartEligibilityRow{
			{name: "decoded-file-fitting-exactly-charges-text-budget", parts: []artifactMultipartEligibilityPart{actor, quotedFile(1 << 20), artifactMultipartEligibilityText("metadata", text10)}, status: 413, code: "CAP_EXCEEDED"},
			{name: "decoded-file-spilling-one-byte-over-preserves-text-budget", parts: []artifactMultipartEligibilityPart{actor, quotedFile((1 << 20) + 1), artifactMultipartEligibilityText("metadata", text10)}, established: true},
			{name: "later-decoded-file-fitting-remaining-file-budget", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityFile(strings.Repeat("a", 512<<10)), quotedFile(512 << 10), artifactMultipartEligibilityText("metadata", text10)}, status: 413, code: "CAP_EXCEEDED"},
			{name: "later-decoded-file-spilling-preserves-text-budget", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityFile(strings.Repeat("a", 512<<10)), quotedFile((512 << 10) + 1), artifactMultipartEligibilityText("metadata", text10)}, established: true},
			{name: "fitting-final-file-may-exhaust-aggregate-memory", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("metadata", text10), artifactMultipartEligibilityFile(strings.Repeat("a", 1<<20))}, established: true},
			{name: "header-after-fitting-file-sees-exhausted-aggregate-memory", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("metadata", text10), artifactMultipartEligibilityFile(strings.Repeat("a", 1<<20)), {headers: "X-After:\r\n"}}, status: 413, code: "CAP_EXCEEDED"},
		}
	})
}

func TestArtifactMultipartEligibilityMatchesOrdinaryFields(t *testing.T) {
	t.Parallel()
	runArtifactMultipartEligibilityRows(t, artifactMultipartRaisedCounts, func() []artifactMultipartEligibilityRow {
		actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
		wrongActor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityWrongActor)
		return []artifactMultipartEligibilityRow{
			{name: "unnamed-decoding-error-is-skipped", parts: []artifactMultipartEligibilityPart{actor, {headers: "Content-Transfer-Encoding: quoted-printable\r\n", body: "\x01"}}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "filename-bearing-actor-is-not-a-value", parts: []artifactMultipartEligibilityPart{{headers: "Content-Disposition: form-data; name=\"actor\"; filename=\"actor.json\"\r\n", body: artifactMultipartEligibilityWrongActor}, actor}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "empty-filename-actor-is-a-value", parts: []artifactMultipartEligibilityPart{{headers: "Content-Disposition: form-data; name=\"actor\"; filename=\"\"\r\n", body: artifactMultipartEligibilityWrongActor}}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "query-actor-masks-body-actor", parts: []artifactMultipartEligibilityPart{wrongActor}, query: "actor=" + url.QueryEscape(artifactMultipartEligibilityActor), established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "empty-query-actor-masks-invalid-body-actor", parts: []artifactMultipartEligibilityPart{artifactMultipartEligibilityText("actor", "not JSON")}, query: "actor=", established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "extended-name-does-not-rename-the-actor", parts: []artifactMultipartEligibilityPart{{headers: "Content-Disposition: form-data; name=\"actor\"; name*=UTF-8''metadata\r\n", body: artifactMultipartEligibilityWrongActor}}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "extended-name-makes-no-actor", parts: []artifactMultipartEligibilityPart{{headers: "Content-Disposition: form-data; name*=UTF-8''actor\r\n", body: artifactMultipartEligibilityWrongActor}, actor}, established: true, status: 400, code: "INVALID_ARTIFACT"},
			{name: "later-upload-semantic-error-keeps-admission", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("primary", "true")}, established: true, status: 400, code: "ARTIFACT_INPUT"},
		}
	})
}

func TestArtifactMultipartEligibilityErrorOrder(t *testing.T) {
	t.Parallel()
	runArtifactMultipartEligibilityRows(t, artifactMultipartLoweredCounts, func() []artifactMultipartEligibilityRow {
		actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
		text := artifactMultipartEligibilityText("metadata", "")
		badHeader, badDecoded, headerCount := artifactMultipartEligibilityBadHeader, artifactMultipartEligibilityBadDecoded, artifactMultipartEligibilityHeaderCount
		badFile := artifactMultipartEligibilityQuotedPrintable(artifactMultipartEligibilityFile("\x01"))
		invalidOverflow := text
		invalidOverflow.headers += strings.Repeat("X-Count:\r\n", 7) + "X-Bad: invalid\x00value\r\n"
		partsAtLimit := []artifactMultipartEligibilityPart{actor, text, text, text, text}
		return []artifactMultipartEligibilityRow{
			{name: "header-count-before-later-malformed-header", parts: []artifactMultipartEligibilityPart{actor, {headers: headerCount.headers + badHeader.headers}}, status: 413, code: "CAP_EXCEEDED"},
			{name: "malformed-header-before-header-count", parts: []artifactMultipartEligibilityPart{actor, {headers: badHeader.headers + headerCount.headers}}, status: 400, code: "ARTIFACT_INPUT"},
			{name: "overflowing-logical-header-validates-before-count", parts: []artifactMultipartEligibilityPart{actor, invalidOverflow}, status: 400, code: "ARTIFACT_INPUT"},
			{name: "next-part-header-syntax-before-part-count", parts: append(append([]artifactMultipartEligibilityPart{}, partsAtLimit...), badHeader), status: 400, code: "ARTIFACT_INPUT"},
			{name: "part-count-before-decoded-text-error", parts: append(append([]artifactMultipartEligibilityPart{}, partsAtLimit...), badDecoded), status: 413, code: "CAP_EXCEEDED"},
			{name: "part-count-before-decoded-file-error", parts: append(append([]artifactMultipartEligibilityPart{}, partsAtLimit...), badFile), status: 413, code: "CAP_EXCEEDED"},
			{name: "part-count-before-payload-and-later-syntax", parts: append(append([]artifactMultipartEligibilityPart{}, partsAtLimit...), text, badHeader), status: 413, code: "CAP_EXCEEDED"},
			{name: "decoded-text-error-before-later-part-count", parts: []artifactMultipartEligibilityPart{actor, badDecoded, text, text, text, text}, status: 400, code: "ARTIFACT_INPUT"},
			{name: "decoded-file-error-before-later-header-count", parts: []artifactMultipartEligibilityPart{actor, badFile, headerCount}, status: 400, code: "ARTIFACT_INPUT"},
			{name: "header-count-before-decoded-file-error", parts: []artifactMultipartEligibilityPart{actor, headerCount, badFile}, status: 413, code: "CAP_EXCEEDED"},
			{name: "header-count-before-part-count-on-same-part", parts: append(append([]artifactMultipartEligibilityPart{}, partsAtLimit...), headerCount), status: 413, code: "CAP_EXCEEDED"},
			{name: "header-count-before-query-error", parts: []artifactMultipartEligibilityPart{actor, headerCount}, query: "x=;", status: 413, code: "CAP_EXCEEDED"},
			{name: "header-syntax-before-query-error", parts: []artifactMultipartEligibilityPart{actor, badHeader}, query: "x=;", status: 400, code: "ARTIFACT_INPUT", message: "invalid multipart body: malformed MIME header: missing colon: \"not a MIME header\""},
			{name: "decoded-error-before-query-error", parts: []artifactMultipartEligibilityPart{actor, badDecoded}, query: "x=;", status: 400, code: "ARTIFACT_INPUT"},
			{name: "query-error-before-completed-text-invalidity", parts: []artifactMultipartEligibilityPart{actor, artifactMultipartEligibilityText("metadata", "\x00")}, query: "x=;", status: 400, code: "ARTIFACT_INPUT", message: "invalid multipart body: invalid semicolon separator in query"},
			{name: "query-error-before-invalid-actor-json", parts: []artifactMultipartEligibilityPart{artifactMultipartEligibilityText("actor", "not JSON")}, query: "x=;", status: 400, code: "ARTIFACT_INPUT", message: "invalid multipart body: invalid semicolon separator in query"},
			{name: "query-error-keeps-complete-own-actor-admission", parts: []artifactMultipartEligibilityPart{actor}, query: "x=;", established: true, status: 400, code: "ARTIFACT_INPUT", message: "invalid multipart body: invalid semicolon separator in query"},
			{name: "query-error-keeps-complete-wrong-actor-admission", parts: []artifactMultipartEligibilityPart{artifactMultipartEligibilityText("actor", artifactMultipartEligibilityWrongActor)}, query: "x=;", established: true, status: 400, code: "ARTIFACT_INPUT", message: "invalid multipart body: invalid semicolon separator in query"},
		}
	})
}

func TestArtifactMultipartEligibilityErrorOrderAtByteBudget(t *testing.T) {
	t.Parallel()
	runArtifactMultipartEligibilityRows(t, artifactMultipartLoweredCounts, func() []artifactMultipartEligibilityRow {
		actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
		overBytes := artifactMultipartEligibilityText("metadata", strings.Repeat("t", 12<<20))
		badHeader, badDecoded := artifactMultipartEligibilityBadHeader, artifactMultipartEligibilityBadDecoded
		return []artifactMultipartEligibilityRow{
			{name: "byte-budget-before-later-header-syntax", parts: []artifactMultipartEligibilityPart{actor, overBytes, badHeader}, status: 413, code: "CAP_EXCEEDED"},
			{name: "header-syntax-before-later-byte-budget", parts: []artifactMultipartEligibilityPart{actor, badHeader, overBytes}, status: 400, code: "ARTIFACT_INPUT"},
			{name: "byte-budget-before-later-decoded-error", parts: []artifactMultipartEligibilityPart{actor, overBytes, badDecoded}, status: 413, code: "CAP_EXCEEDED"},
			{name: "decoded-error-before-later-byte-budget", parts: []artifactMultipartEligibilityPart{actor, badDecoded, overBytes}, status: 400, code: "ARTIFACT_INPUT"},
			{name: "byte-budget-before-query-error", parts: []artifactMultipartEligibilityPart{actor, overBytes}, query: "x=;", status: 413, code: "CAP_EXCEEDED"},
		}
	})
}

func TestArtifactMultipartEligibilityErrorOrderAtReadCap(t *testing.T) {
	t.Parallel()
	runArtifactMultipartEligibilityRows(t, artifactMultipartLoweredCounts, func() []artifactMultipartEligibilityRow {
		actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
		badHeader, headerCount := artifactMultipartEligibilityBadHeader, artifactMultipartEligibilityHeaderCount
		prefix := artifactMultipartEligibilityText("metadata", strings.Repeat("t", (11<<20)-len("actor")-200-len(artifactMultipartEligibilityActor)-len("metadata")-200-8192))
		capText := func(size int) artifactMultipartEligibilityPart {
			return artifactMultipartEligibilityQuotedPrintable(artifactMultipartEligibilityText("tail",
				strings.Repeat(strings.Repeat("a", 64)+"=\r\n", size/64)+strings.Repeat("a", size%64)+"\x01"))
		}
		return []artifactMultipartEligibilityRow{
			{name: "decoded-error-one-byte-before-text-read-cap", parts: []artifactMultipartEligibilityPart{actor, prefix, capText(7988)}, status: 400, code: "ARTIFACT_INPUT"},
			{name: "text-read-cap-before-decoded-error-at-cap", parts: []artifactMultipartEligibilityPart{actor, prefix, capText(7989)}, status: 413, code: "CAP_EXCEEDED"},
			{name: "header-memory-before-later-count-and-syntax", parts: []artifactMultipartEligibilityPart{actor, prefix, {headers: "X-Memory: " + strings.Repeat("h", 8192) + "\r\n" + headerCount.headers + badHeader.headers}}, status: 413, code: "CAP_EXCEEDED"},
			{name: "header-count-before-later-memory-and-syntax", parts: []artifactMultipartEligibilityPart{actor, prefix, {headers: headerCount.headers + "X-Memory: " + strings.Repeat("h", 8192) + "\r\n" + badHeader.headers}}, status: 413, code: "CAP_EXCEEDED"},
		}
	})
}

type artifactMultipartCountConfiguration struct {
	name    string
	setting string
	parts   int
	headers int
}

var artifactMultipartCountConfigurations = []artifactMultipartCountConfiguration{
	{name: "build-defaults", parts: -1, headers: -1},
	{name: "empty-environment", parts: -1, headers: -1},
	{name: "lowered", setting: artifactMultipartLoweredCounts, parts: 5, headers: 8},
	{name: "raised", setting: "multipartmaxparts=1500,multipartmaxheaders=20000", parts: 1500, headers: 20000},
	{name: "zero", setting: "multipartmaxparts=0,multipartmaxheaders=0", parts: 0, headers: 0},
	{name: "invalid", setting: "multipartmaxparts=invalid,multipartmaxheaders=invalid", parts: -1, headers: -1},
	{name: "negative", setting: "multipartmaxparts=-1,multipartmaxheaders=-1", parts: -1, headers: -1},
	{name: "rightmost-lowered", setting: "multipartmaxparts=1500,multipartmaxparts=5,multipartmaxheaders=20000,multipartmaxheaders=8", parts: 5, headers: 8},
	{name: "rightmost-raised", setting: "multipartmaxparts=5,multipartmaxparts=1500,multipartmaxheaders=8,multipartmaxheaders=20000", parts: 1500, headers: 20000},
	{name: "rightmost-invalid", setting: "multipartmaxparts=5,multipartmaxparts=invalid,multipartmaxheaders=8,multipartmaxheaders=invalid", parts: -1, headers: -1},
}

func TestArtifactMultipartEligibilityCountDefaults(t *testing.T) {
	t.Parallel()
	runArtifactMultipartCountConfigurations(t, func(config artifactMultipartCountConfiguration) bool { return config.parts < 0 })
}

func TestArtifactMultipartEligibilityCountLimits(t *testing.T) {
	t.Parallel()
	runArtifactMultipartCountConfigurations(t, func(config artifactMultipartCountConfiguration) bool { return config.parts >= 0 })
}

func runArtifactMultipartCountConfigurations(t *testing.T, takes func(artifactMultipartCountConfiguration) bool) {
	t.Helper()
	if mode, child := strings.CutPrefix(os.Getenv(artifactMultipartEligibilityChild), "counts/"); child {
		at := slices.IndexFunc(artifactMultipartCountConfigurations, func(config artifactMultipartCountConfiguration) bool { return config.name == mode })
		if at < 0 || !takes(artifactMultipartCountConfigurations[at]) {
			t.Fatalf("unknown multipart eligibility subprocess mode %q", mode)
		}
		config := artifactMultipartCountConfigurations[at]
		checkArtifactMultipartCountConfiguration(t, config.parts, config.headers)
		return
	}
	for _, config := range artifactMultipartCountConfigurations {
		if !takes(config) {
			continue
		}
		t.Run(config.name, func(t *testing.T) {
			var setting *string
			if config.name != "build-defaults" {
				setting = &config.setting
			}
			runArtifactMultipartEligibilityProcess(t, "counts/"+config.name, setting)
		})
	}
}

func TestArtifactMultipartEligibilityCountRuntimeChanges(t *testing.T) {
	if os.Getenv(artifactMultipartEligibilityChild) != "runtime-changes" {
		t.Parallel()
		runArtifactMultipartEligibilityProcess(t, "runtime-changes", nil)
		return
	}
	for _, config := range artifactMultipartCountConfigurations {
		t.Run(config.name, func(t *testing.T) {
			t.Setenv("GODEBUG", config.setting)
			if config.name == "build-defaults" {
				if err := os.Unsetenv("GODEBUG"); err != nil {
					t.Fatal(err)
				}
			}
			checkArtifactMultipartCountConfiguration(t, config.parts, config.headers)
		})
	}
}

func checkArtifactMultipartCountConfiguration(t *testing.T, maxParts, maxHeaders int) {
	t.Helper()
	query := "actor=" + url.QueryEscape(artifactMultipartEligibilityActor)
	for _, unnamed := range []bool{false, true} {
		for _, count := range []int{0, 1, 4, 5, 6, 999, 1000, 1001, 1500, 1501} {
			name := "named-parts-"
			if unnamed {
				name = "unnamed-parts-"
			}
			t.Run(name+strconv.Itoa(count), func(t *testing.T) {
				parts := make([]artifactMultipartEligibilityPart, count)
				for i := range parts {
					parts[i] = artifactMultipartEligibilityText("metadata", "v")
					if unnamed {
						parts[i] = artifactMultipartEligibilityPart{headers: "X-Unnamed:\r\n", body: "v"}
					}
				}
				body, contentType := artifactMultipartEligibilityBody(parts...)
				got := compareArtifactMultipartEligibility(t, body, contentType, query, nil, nil)
				if maxParts >= 0 && maxHeaders != 0 && got.established != (count <= maxParts) {
					t.Errorf("ordinary admission=%v for %d parts under part limit %d", got.established, count, maxParts)
				}
			})
		}
	}
	for _, count := range []int{1, 7, 8, 9, 9999, 10000, 10001, 20000, 20001} {
		t.Run("duplicate-header-entries-"+strconv.Itoa(count), func(t *testing.T) {
			part := artifactMultipartEligibilityText("metadata", "v")
			part.headers += strings.Repeat("X-Count:\r\n", count-1)
			body, contentType := artifactMultipartEligibilityBody(part)
			got := compareArtifactMultipartEligibility(t, body, contentType, query, nil, nil)
			if maxHeaders >= 0 && got.established != (maxParts != 0 && count <= maxHeaders) {
				t.Errorf("ordinary admission=%v for %d header entries under header limit %d and part limit %d", got.established, count, maxHeaders, maxParts)
			}
		})
	}
	text := artifactMultipartEligibilityText("metadata", "v")
	text.headers += strings.Repeat("X-Count:\r\n", 6)
	file := artifactMultipartEligibilityFile("payload")
	file.headers += strings.Repeat("X-Count:\r\n", 3)
	quoted := file
	quoted.headers = strings.Replace(quoted.headers, "X-Count:\r\n", "Content-Transfer-Encoding: quoted-printable\r\n", 1)
	foldedTransfer := file
	foldedTransfer.headers = strings.Replace(foldedTransfer.headers, "X-Count:\r\n", "Content-Transfer-Encoding: quoted-printable\r\n \r\n", 1)
	for _, row := range []struct {
		name  string
		parts []artifactMultipartEligibilityPart
	}{
		{name: "text-header-counts-are-not-cumulative", parts: []artifactMultipartEligibilityPart{text, text, artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)}},
		{name: "file-header-count-exact", parts: []artifactMultipartEligibilityPart{file, file}},
		{name: "file-header-count-exhausts-later-text-header", parts: []artifactMultipartEligibilityPart{file, file, artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)}},
		{name: "quoted-printable-header-removal-leaves-later-header-room", parts: []artifactMultipartEligibilityPart{quoted, file, artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)}},
		{name: "empty-continuation-keeps-transfer-header-in-file-count", parts: []artifactMultipartEligibilityPart{foldedTransfer, file, artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			body, contentType := artifactMultipartEligibilityBody(row.parts...)
			compareArtifactMultipartEligibility(t, body, contentType, query, nil, nil)
		})
	}
}

func TestArtifactMultipartEligibilityHeaderLookahead(t *testing.T) {
	if os.Getenv(artifactMultipartEligibilityChild) != "headers" {
		t.Parallel()
		setting := artifactMultipartLoweredCounts
		runArtifactMultipartEligibilityProcess(t, "headers", &setting)
		return
	}
	actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
	for _, size := range []int{4095, 4096, 4097, 8193} {
		for _, ending := range []string{"\r\n", "\n"} {
			for _, oneByte := range []bool{false, true} {
				name := strconv.Itoa(size) + "-crlf"
				if ending == "\n" {
					name = strconv.Itoa(size) + "-lf"
				}
				var wrap func(io.Reader) io.Reader
				if oneByte {
					name += "-single-byte"
					wrap = iotest.OneByteReader
				}
				t.Run(name, func(t *testing.T) {
					part := artifactMultipartEligibilityText("metadata", "value")
					part.headers += "X-Large: " + strings.Repeat("h", size) + "\r\n9-Next: digit\r\n!Next: punctuation\r\n"
					body, contentType := artifactMultipartEligibilityBody(actor, part)
					if ending == "\n" {
						body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))
					}
					got := compareArtifactMultipartEligibility(t, body, contentType, "", wrap, wrap)
					if !got.established {
						t.Errorf("complete header fixture established no actor: %+v", got)
					}
				})
			}
		}
	}
	for _, row := range []struct {
		name             string
		headers          string
		eof              bool
		status           int
		admittedAtEOF    bool
		earlierParts     int
		omitEarlierActor bool
	}{
		{name: "valid-header-at-eof", headers: "X-Valid: complete\r\n", eof: true, status: 400, admittedAtEOF: true},
		{name: "large-valid-header-at-eof", headers: "X-Valid: " + strings.Repeat("h", 8193) + "\r\n", eof: true, status: 400, admittedAtEOF: true},
		{name: "bare-next-header-at-eof", eof: true, status: 400, admittedAtEOF: true},
		{name: "partial-next-header-at-eof", headers: "X:", eof: true, status: 400, admittedAtEOF: true},
		{name: "bare-header-at-part-limit-eof", eof: true, status: 400, admittedAtEOF: true, earlierParts: 4},
		{name: "actor-only-in-unfinished-part", headers: "Content-Disposition: form-data; name=\"actor\"\r\n", eof: true, status: 400, admittedAtEOF: true, omitEarlierActor: true},
		{name: "over-count-complete-header-at-eof", headers: strings.Repeat("X-Count:\r\n", 9), eof: true, status: 413},
		{name: "count-before-malformed-next-entry", headers: strings.Repeat("X-Count:\r\n", 9) + "!Bad: invalid\x00value\r\n", status: 413},
		{name: "malformed-entry-before-count", headers: "!Bad: invalid\x00value\r\n" + strings.Repeat("X-Count:\r\n", 9), status: 400},
		{name: "large-header-count-before-malformed-next-entry", headers: "X-Large: " + strings.Repeat("h", 8193) + "\r\n" + strings.Repeat("X-Count:\r\n", 8) + "9-Bad: invalid\x00value\r\n", status: 413},
		{name: "folded-header-before-nonletter-entry", headers: "X-Folded: first\r\n\tsecond\r\n9-Next: valid\r\n!Next: valid\r\n"},
		{name: "folded-over-count-header-before-malformed-entry", headers: strings.Repeat("X-Count:\r\n", 8) + "X-Folded: first\r\n\tsecond\r\n!Bad: invalid\x00value\r\n", status: 413},
	} {
		for _, oneByte := range []bool{false, true} {
			name := row.name
			var wrap func(io.Reader) io.Reader
			if oneByte {
				name += "-single-byte"
				wrap = iotest.OneByteReader
			}
			t.Run(name, func(t *testing.T) {
				var parts []artifactMultipartEligibilityPart
				if !row.omitEarlierActor {
					parts = append(parts, actor)
				}
				for range row.earlierParts {
					parts = append(parts, artifactMultipartEligibilityText("metadata", ""))
				}
				parts = append(parts, artifactMultipartEligibilityPart{headers: row.headers})
				body, contentType := artifactMultipartEligibilityBody(parts...)
				if row.eof {
					start := bytes.LastIndex(body, []byte("--artifact-eligibility\r\n"))
					body = body[:start+len("--artifact-eligibility\r\n")+len(row.headers)]
				}
				got := compareArtifactMultipartEligibility(t, body, contentType, "", wrap, wrap)
				admitted := row.status == 0 || row.admittedAtEOF
				if got.established != admitted || row.status != 0 && got.status != row.status {
					t.Errorf("ordinary result=%+v, want admission=%v refusal status=%d", got, admitted, row.status)
				}
			})
		}
	}
}

func TestArtifactMultipartEligibilityCancellationJoinsParser(t *testing.T) {
	if os.Getenv(artifactMultipartEligibilityChild) != "cancellation" {
		t.Parallel()
		setting := artifactMultipartLoweredCounts
		runArtifactMultipartEligibilityProcess(t, "cancellation", &setting)
		return
	}
	actor := artifactMultipartEligibilityText("actor", artifactMultipartEligibilityActor)
	body, contentType := artifactMultipartEligibilityBody(actor, artifactMultipartEligibilityText("metadata", "partial-body"))
	body = body[:bytes.Index(body, []byte("partial-body"))+len("partial")]
	for _, row := range []struct {
		name string
		wrap func(io.Reader) io.Reader
	}{
		{name: "truncated-part"},
		{name: "original-reader-error", wrap: func(source io.Reader) io.Reader {
			return io.MultiReader(source, iotest.ErrReader(errors.New("original upload reader failed")))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := compareArtifactMultipartEligibility(t, body, contentType, "", row.wrap, row.wrap)
				if got.established || got.status != http.StatusBadRequest || got.code != "ARTIFACT_INPUT" {
					t.Errorf("ordinary result=%+v, want unestablished 400 ARTIFACT_INPUT", got)
				}
			})
		})
	}
}
