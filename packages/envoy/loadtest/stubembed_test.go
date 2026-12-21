package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/logtest"
)

// startStubEmbed starts a stub on a loopback port and gives back what an operator has: the https
// endpoint Dispatch would be pointed at, and a client that trusts the certificate the stub wrote
// as PEM, which is what SSL_CERT_FILE gives Dispatch. Nothing here trusts the stub any other way:
// the client's root pool holds the written file and nothing else.
func startStubEmbed(t *testing.T, key string, throttleEvery int) (endpoint string, client *http.Client, logged *logtest.Buffer) {
	t.Helper()
	return startStubEmbedWith(t, stubEmbedOptions{key: key, throttleEvery: throttleEvery})
}

// startStubEmbedWith is startStubEmbed for a stub of the options given, served on a loopback port
// with its certificate in a temporary directory.
func startStubEmbedWith(t *testing.T, opts stubEmbedOptions) (endpoint string, client *http.Client, logged *logtest.Buffer) {
	t.Helper()
	certOut := filepath.Join(t.TempDir(), "stub-embed.pem")
	logged = &logtest.Buffer{}
	opts.listen, opts.certOut, opts.lg = "127.0.0.1:0", certOut, log.New(logged, "", 0)
	stub, err := newStubEmbed(opts)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- stub.serve() }()
	t.Cleanup(func() {
		if err := stub.close(); err != nil {
			t.Errorf("close the stub: %v", err)
		}
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	certPEM, err := os.ReadFile(certOut)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatalf("%s holds no certificate:\n%s", certOut, certPEM)
	}
	client = &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		Timeout:   30 * time.Second,
	}
	return "https://" + stub.addr(), client, logged
}

// azureClientFor is Dispatch's own Azure client pointed at the stub, built as cmd/dispatch builds
// it for the key form of credential (cmd/dispatch/embedder.go:newEmbedder).
func azureClientFor(t *testing.T, endpoint, key string, client *http.Client) *embed.AzureClient {
	t.Helper()
	azure, err := embed.NewAzure(embed.AzureConfig{
		Endpoint:        endpoint,
		Deployment:      "embed-v-4-0",
		TokensPerMinute: 1_000_000,
		APIKey:          key,
		HTTPClient:      client,
	})
	if err != nil {
		t.Fatal(err)
	}
	return azure
}

// norm is a vector's length, which the stub's vectors are scaled to 1.
func norm(vector []float32) float64 {
	square := 0.0
	for _, component := range vector {
		square += float64(component) * float64(component)
	}
	return math.Sqrt(square)
}

// TestStubEmbedAnswersDispatchsOwnAzureClient: embed.AzureClient, over https it trusts only
// through the PEM the stub wrote, gets one unit-length vector of embed.Dimension floats per text,
// and the same text embeds to the same vector in a later call.
func TestStubEmbedAnswersDispatchsOwnAzureClient(t *testing.T) {
	endpoint, client, logged := startStubEmbed(t, "stub-key", 0)
	azure := azureClientFor(t, endpoint, "stub-key", client)
	texts := []string{"the seeded spec loop", "a comment on a quote row", "the seeded spec loop, again"}
	vectors, err := azure.Embed(context.Background(), texts, embed.InputDocument)
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) != len(texts) {
		t.Fatalf("%d vectors for %d texts", len(vectors), len(texts))
	}
	for i, vector := range vectors {
		if len(vector) != embed.Dimension {
			t.Fatalf("vector %d is %d wide, want %d", i, len(vector), embed.Dimension)
		}
		if length := norm(vector); math.Abs(length-1) > 1e-6 {
			t.Errorf("vector %d has length %v, want 1", i, length)
		}
	}
	if slices.Equal(vectors[0], vectors[1]) {
		t.Error("two different texts embed to the same vector")
	}
	again, err := azure.Embed(context.Background(), []string{texts[0]}, embed.InputDocument)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(again[0], vectors[0]) {
		t.Error("the same text embedded to a different vector in a second call")
	}
	if identity := azure.Identity(); !strings.HasPrefix(identity, "azure:127.0.0.1:") || !strings.HasSuffix(identity, "/embed-v-4-0") {
		t.Errorf("identity %q, want azure:<stub host>/embed-v-4-0", identity)
	}
	t.Logf("%d vectors of %d floats, each of length %v; %q embedded to the same vector twice (first components %v); identity %s",
		len(vectors), len(vectors[0]), norm(vectors[0]), texts[0], vectors[0][:3], azure.Identity())
	if want := fmt.Sprintf("%d texts, %d bytes, HTTP 200", len(texts), len(texts[0])+len(texts[1])+len(texts[2])); !strings.Contains(logged.String(), want) {
		t.Errorf("the stub's log lacks %q:\n%s", want, logged.String())
	}
	t.Logf("the stub logged: %s", strings.TrimSpace(logged.String()))
}

// TestStubEmbedAnswersEachKindOfCallAtItsOwnTime: a query's embeddings call, the one a meaning
// search makes and its request line times, reaches Dispatch's own client no sooner than the query's
// answer time, and a document batch of the embedding queue no sooner than its own stated time,
// which no meaning search's time stands for: a stub that gives one kind a time answers the other
// well inside it. Each is counted under its own stand-ins.json key.
func TestStubEmbedAnswersEachKindOfCallAtItsOwnTime(t *testing.T) {
	const latency = 400 * time.Millisecond
	took := func(opts stubEmbedOptions) (query, document time.Duration, served map[string]standInServed) {
		opts.key = "stub-key"
		endpoint, client, _ := startStubEmbedWith(t, opts)
		azure := azureClientFor(t, endpoint, "stub-key", client)
		call := func(input embed.InputType) time.Duration {
			started := time.Now()
			if _, err := azure.Embed(context.Background(), []string{"a text"}, input); err != nil {
				t.Fatal(err)
			}
			return time.Since(started)
		}
		query, document = call(embed.InputQuery), call(embed.InputDocument)
		response, err := client.Get(endpoint + standInServedRoute)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		if err := json.NewDecoder(response.Body).Decode(&served); err != nil {
			t.Fatal(err)
		}
		return query, document, served
	}
	query, document, served := took(stubEmbedOptions{latency: latency})
	if query < latency || document >= latency {
		t.Errorf("a stub whose queries wait %s answered a query in %s and a document batch in %s, want the query alone to wait", latency, query, document)
	}
	if want := (standInServed{Alive: true, Answered: 1}); served[stubEmbedKey] != want || served[stubEmbedDocumentsKey] != want {
		t.Errorf("the stub served %+v, want one answer under %q and one under %q", served, stubEmbedKey, stubEmbedDocumentsKey)
	}
	query, document, _ = took(stubEmbedOptions{documentsLatency: latency})
	if document < latency || query >= latency {
		t.Errorf("a stub whose document batches wait %s answered a document batch in %s and a query in %s, want the batch alone to wait", latency, document, query)
	}
	opts, err := stubEmbedArgs([]string{"-describe", "-latency", "300ms", "-no-record", "no meaning search of the day", "-documents-latency", "2s"})
	if err != nil {
		t.Fatal(err)
	}
	described, _ := json.Marshal(stubEmbedDescription{Embed: opts.answerTime, Documents: opts.documentsAnswerTime})
	if want := `{"embed":{"answer_time":"fallback","latency":"300ms","why":"no meaning search of the day"},"embed_documents":{"answer_time":"fallback","latency":"2s","why":"` +
		stubEmbedDocumentsWhy + `"}}`; string(described) != want {
		t.Errorf("-describe prints %s, want %s", described, want)
	}
}

// TestStubEmbedRefusesABatchPastAzuresByteLimit: more than 320,000 bytes of input is refused with
// a code and a status that is not 2xx, which Dispatch's client reports rather than decodes.
func TestStubEmbedRefusesABatchPastAzuresByteLimit(t *testing.T) {
	endpoint, client, _ := startStubEmbed(t, "stub-key", 0)
	azure := azureClientFor(t, endpoint, "stub-key", client)
	// 11 texts of 30,000 bytes: 330,000, past the limit and under the 96-text one. Each is also
	// under the 32,000 runes the client truncates a text to, so the stub sees every byte.
	texts := make([]string, 11)
	for i := range texts {
		texts[i] = strings.Repeat("a", 30_000)
	}
	_, err := azure.Embed(context.Background(), texts, embed.InputDocument)
	if err == nil || !strings.Contains(err.Error(), "input_too_large") || !strings.Contains(err.Error(), "413") {
		t.Fatalf("error %v, want a 413 naming input_too_large", err)
	}
	if embed.IsThrottled(err) {
		t.Error("a batch past the byte limit was reported as a throttle")
	}
	t.Logf("11 texts of 30,000 bytes: %v", err)
}

// TestStubEmbedRefusesAWrongAPIKey: the stub checks the api-key header Dispatch sends for the key
// form of credential (internal/dispatch/embed/azure.go:211), and 401 says nothing about the text.
func TestStubEmbedRefusesAWrongAPIKey(t *testing.T) {
	endpoint, client, _ := startStubEmbed(t, "stub-key", 0)
	azure := azureClientFor(t, endpoint, "another-key", client)
	_, err := azure.Embed(context.Background(), []string{"a text"}, embed.InputDocument)
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("error %v, want a 401 naming unauthorized", err)
	}
	t.Logf("a wrong api-key: %v", err)
}

// TestStubEmbedThrottlesEveryNthBatch: -throttle-every makes the stub answer 429, which
// embed.IsThrottled reads as the throttle the queue backs off from and retries.
func TestStubEmbedThrottlesEveryNthBatch(t *testing.T) {
	endpoint, client, _ := startStubEmbed(t, "stub-key", 2)
	azure := azureClientFor(t, endpoint, "stub-key", client)
	if _, err := azure.Embed(context.Background(), []string{"the first batch"}, embed.InputDocument); err != nil {
		t.Fatalf("the first batch was refused: %v", err)
	}
	_, err := azure.Embed(context.Background(), []string{"the second batch"}, embed.InputDocument)
	if err == nil || !strings.Contains(err.Error(), "429") || !strings.Contains(err.Error(), "rate_limit_exceeded") {
		t.Fatalf("error %v, want a 429 naming rate_limit_exceeded", err)
	}
	if !embed.IsThrottled(err) {
		t.Errorf("error %v is not a throttle, so the queue would not back off", err)
	}
	t.Logf("every second batch: %v (a throttle: %t)", err, embed.IsThrottled(err))
}

// postStubEmbed sends one request the way Dispatch's client does and returns the status and the
// error code the body names. It is how the refusals that client never reaches are exercised: it
// refuses a batch past 96 texts itself (boundBatch), and it always asks for embed.Dimension.
func postStubEmbed(t *testing.T, client *http.Client, endpoint, key string, body embed.AzureEmbedRequest) (int, string) {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	url := endpoint + stubEmbedRoute + "?api-version=" + stubEmbedAPIVersion
	request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(stubEmbedKeyHeader, key)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var refusal stubEmbedRefusal
	if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	return response.StatusCode, refusal.Error.Code
}

// TestStubEmbedRefusesABatchAndAWidthAzureWouldRefuse: 97 texts and a width other than 1536, each
// answered with a code and a status that is not 2xx.
func TestStubEmbedRefusesABatchAndAWidthAzureWouldRefuse(t *testing.T) {
	endpoint, client, _ := startStubEmbed(t, "stub-key", 0)
	tooMany := make([]string, stubEmbedMaxTexts+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("text %d", i)
	}
	for _, c := range []struct {
		name    string
		request embed.AzureEmbedRequest
		status  int
		code    string
	}{
		{"97 texts", embed.AzureEmbedRequest{Model: "embed-v-4-0", Input: tooMany, InputType: "document", Dimensions: stubEmbedDimension, EncodingFormat: "float"}, http.StatusBadRequest, "too_many_inputs"},
		{"1024 wide", embed.AzureEmbedRequest{Model: "embed-v-4-0", Input: []string{"a text"}, InputType: "document", Dimensions: 1024, EncodingFormat: "float"}, http.StatusBadRequest, "unsupported_dimensions"},
		{"no input", embed.AzureEmbedRequest{Model: "embed-v-4-0", Input: nil, InputType: "document", Dimensions: stubEmbedDimension, EncodingFormat: "float"}, http.StatusBadRequest, "no_input"},
	} {
		status, code := postStubEmbed(t, client, endpoint, "stub-key", c.request)
		if status != c.status || code != c.code {
			t.Errorf("%s: HTTP %d %q, want HTTP %d %q", c.name, status, code, c.status, c.code)
		}
		t.Logf("%s: HTTP %d %q", c.name, status, code)
	}
}

// TestStubEmbedVectorOfIsDeterministicAndUnitLength: a text's vector is the same every time and
// on every machine (nothing but the text goes into it), different texts differ, and every vector
// is unit length, which is what cosine distance expects.
func TestStubEmbedVectorOfIsDeterministicAndUnitLength(t *testing.T) {
	// The first components of "spec loop", fixed here so a change to the derivation is noticed:
	// a vector that drifts would silently re-rank a seed embedded by an earlier build.
	want := []float32{0.023218982, -0.014978888, 0.024942707}
	vector := stubEmbedVectorOf("spec loop")
	if len(vector) != stubEmbedDimension {
		t.Fatalf("a vector is %d wide, want %d", len(vector), stubEmbedDimension)
	}
	if !slices.Equal(vector[:len(want)], want) {
		t.Errorf("the first components of \"spec loop\" are %v, want %v", vector[:len(want)], want)
	}
	if !slices.Equal(vector, stubEmbedVectorOf("spec loop")) {
		t.Error("the same text gave two different vectors")
	}
	if slices.Equal(vector, stubEmbedVectorOf("spec loop ")) {
		t.Error("two texts a space apart gave the same vector")
	}
	for _, text := range []string{"", "spec loop", strings.Repeat("x", 40_000)} {
		if length := norm(stubEmbedVectorOf(text)); math.Abs(length-1) > 1e-6 {
			t.Errorf("the vector of a %d-byte text has length %v, want 1", len(text), length)
		}
	}
}

// TestStubEmbedCertificateCoversItsHostsAndIsItsOwnRoot: every -host value becomes a name or an
// IP on the certificate, and the certificate verifies against itself, which is what makes the
// written PEM enough for Dispatch's SSL_CERT_FILE.
func TestStubEmbedCertificateCoversItsHostsAndIsItsOwnRoot(t *testing.T) {
	hosts := []string{"dispatch-loadtest.internal", "127.0.0.1", "10.4.1.7"}
	certificate, certPEM, err := standInCertificate(hosts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(leaf.DNSNames, []string{"dispatch-loadtest.internal"}) {
		t.Errorf("certificate names %q, want the one name", leaf.DNSNames)
	}
	var ips []string
	for _, ip := range leaf.IPAddresses {
		ips = append(ips, ip.String())
	}
	if !slices.Equal(ips, []string{"127.0.0.1", "10.4.1.7"}) {
		t.Errorf("certificate covers IPs %q, want 127.0.0.1 and 10.4.1.7", ips)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatalf("the PEM holds no certificate:\n%s", certPEM)
	}
	for _, host := range []string{"dispatch-loadtest.internal", "10.4.1.7"} {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
			t.Errorf("verify as %s: %v", host, err)
		}
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "another.host", Roots: roots}); err == nil {
		t.Error("the certificate verified for a host it does not cover")
	}
}

// TestRunStubEmbedRefusesWhatItCannotServe: every input is checked before the port is taken, so a
// run that cannot serve says why rather than listening and refusing every request.
func TestRunStubEmbedRefusesWhatItCannotServe(t *testing.T) {
	keyFile := credentialFileAt(t, "embed-key", "k\n")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{}, "-key-file is required"},
		{[]string{"-key-file", keyFile, "-listen", ""}, "-listen is required"},
		{[]string{"-key-file", keyFile, "-throttle-every", "-1"}, "-throttle-every must be 0 or more"},
		{[]string{"-key-file", keyFile, "-latency", "-1s"}, "-latency must be 0 or more"},
		{[]string{"-key-file", keyFile, "-documents-latency", "-1s"}, "-documents-latency must be 0 or more"},
		{[]string{"-key-file", keyFile, "extra"}, `unexpected argument "extra"`},
	} {
		err := runStubEmbed(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("loadgen stub-embed %q: error %v, want %q", c.args, err, c.want)
		}
	}
}

// TestStubEmbedReadsItsKeyFromAFile: the embedder's api-key comes from a file, because a key
// given as -key would be in this process's argv, and in the argv of the ssh that started it, for
// the whole life of the deployment (dispatch://INFRA-988). The file's content with its trailing
// white space trimmed is the key, the refusals of an unusable file are the ones every credential
// of this package is read with (readCredentials), and -key itself is refused as a removed flag
// (TestACredentialOnTheCommandLineIsRefused).
func TestStubEmbedReadsItsKeyFromAFile(t *testing.T) {
	const key = "stub-embed-api-key"
	// The file ends in white space, as one written with printf does (vm/vm.sh writes it on the
	// load machine).
	path := credentialFileAt(t, "embed-key", key+" \t\n")
	opts, err := stubEmbedArgs([]string{"-key-file", path})
	if err != nil {
		t.Fatalf("-key-file was refused: %v", err)
	}
	if opts.key != key {
		t.Errorf("the key is %q, want the file's content with its trailing white space trimmed", opts.key)
	}

	// A file that cannot be read, and one that holds no credential: each refused by the flag and
	// the path, before the port is taken.
	absent := filepath.Join(t.TempDir(), "absent-key")
	for _, bad := range []string{absent, credentialFileAt(t, "empty-key", " \n")} {
		if _, err := stubEmbedArgs([]string{"-key-file", bad}); err == nil ||
			!strings.Contains(err.Error(), "-key-file") || !strings.Contains(err.Error(), bad) {
			t.Errorf("-key-file %s: refusal %v, want one naming the flag and the path", bad, err)
		}
	}
}

// TestNewStubEmbedWritesItsCertificateAndTakesItsPort: the certificate is on disk and the port is
// taken before anything is served, so neither a path that cannot be written nor a port already in
// use is found only once Dispatch is already pointed at the stub.
func TestNewStubEmbedWritesItsCertificateAndTakesItsPort(t *testing.T) {
	certOut := filepath.Join(t.TempDir(), "certs", "stub-embed.pem")
	lg := log.New(&logtest.Buffer{}, "", 0)
	stub, err := newStubEmbed(stubEmbedOptions{listen: "127.0.0.1:0", certOut: certOut, key: "stub-key", lg: lg})
	if err != nil {
		t.Fatal(err)
	}
	defer stub.close()
	written, err := os.ReadFile(certOut)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written, stub.certPEM) || !bytes.HasPrefix(written, []byte("-----BEGIN CERTIFICATE-----")) {
		t.Errorf("%s does not hold the served certificate as PEM:\n%s", certOut, written)
	}
	if _, _, err := net.SplitHostPort(stub.addr()); err != nil {
		t.Errorf("the stub listens on %q: %v", stub.addr(), err)
	}
	if _, err := newStubEmbed(stubEmbedOptions{listen: stub.addr(), certOut: certOut, key: "stub-key", lg: lg}); err == nil {
		t.Error("a second stub took the same port")
	}
}
