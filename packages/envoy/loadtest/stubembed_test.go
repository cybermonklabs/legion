package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// syncBuffer collects the stub's log while its server goroutines write it and the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// startStubEmbed starts a stub on a loopback port and gives back what an operator has: the https
// endpoint Dispatch would be pointed at, and a client that trusts the certificate the stub wrote
// as PEM, which is what SSL_CERT_FILE gives Dispatch. Nothing here trusts the stub any other way:
// the client's root pool holds the written file and nothing else. deployments are the ones the
// stub serves, its default one when none is given.
func startStubEmbed(t *testing.T, key string, throttleEvery int, deployments ...string) (endpoint string, client *http.Client, logged *syncBuffer) {
	t.Helper()
	certOut := filepath.Join(t.TempDir(), "stub-embed.pem")
	logged = &syncBuffer{}
	stub, err := newStubEmbed(stubEmbedOptions{
		listen: "127.0.0.1:0", certOut: certOut, key: key, throttleEvery: throttleEvery,
		deployments: deployments, lg: log.New(logged, "", 0),
	})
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
// it for the key form of credential (cmd/dispatch/embedder.go:newEmbedder), for deployment and
// asking for vectors of size floats (0 asks for embed.DefaultDimension), as the client of a
// vector set of that size does.
func azureClientFor(t *testing.T, endpoint, key string, client *http.Client, deployment string, size int) *embed.AzureClient {
	t.Helper()
	azure, err := embed.NewAzure(embed.AzureConfig{
		Endpoint:        endpoint,
		Deployment:      deployment,
		Dimensions:      size,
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
// through the PEM the stub wrote, gets one unit-length vector of embed.DefaultDimension floats per text,
// and the same text embeds to the same vector in a later call.
func TestStubEmbedAnswersDispatchsOwnAzureClient(t *testing.T) {
	endpoint, client, logged := startStubEmbed(t, "stub-key", 0)
	azure := azureClientFor(t, endpoint, "stub-key", client, stubEmbedDefaultDeployment, 0)
	texts := []string{"the seeded spec loop", "a comment on a quote row", "the seeded spec loop, again"}
	vectors, err := azure.Embed(context.Background(), texts, embed.InputDocument)
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) != len(texts) {
		t.Fatalf("%d vectors for %d texts", len(vectors), len(texts))
	}
	for i, vector := range vectors {
		if len(vector) != embed.DefaultDimension {
			t.Fatalf("vector %d is %d wide, want %d", i, len(vector), embed.DefaultDimension)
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

// TestStubEmbedRefusesABatchPastAzuresByteLimit: more than 320,000 bytes of input is refused with
// a code and a status that is not 2xx, which Dispatch's client reports rather than decodes.
func TestStubEmbedRefusesABatchPastAzuresByteLimit(t *testing.T) {
	endpoint, client, _ := startStubEmbed(t, "stub-key", 0)
	azure := azureClientFor(t, endpoint, "stub-key", client, stubEmbedDefaultDeployment, 0)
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
	azure := azureClientFor(t, endpoint, "another-key", client, stubEmbedDefaultDeployment, 0)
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
	azure := azureClientFor(t, endpoint, "stub-key", client, stubEmbedDefaultDeployment, 0)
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

// postStubEmbed sends one request the way Dispatch's client does and returns the status, the
// error code the body names and the width of each vector it answers. It is how the refusals that
// client never reaches are exercised: it refuses a batch past 96 texts itself (boundBatch), and
// it asks for the one size it is built with.
func postStubEmbed(t *testing.T, client *http.Client, endpoint, key string, body stubEmbedRequest) (int, string, []int) {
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
	var answer struct {
		stubEmbedRefusal
		stubEmbedResponse
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	var widths []int
	for _, vector := range answer.Data {
		widths = append(widths, len(vector.Embedding))
	}
	return response.StatusCode, answer.Error.Code, widths
}

// TestStubEmbedAnswersEachSizeItServesAndRefusesWhatAzureWould: a request for 1,024 floats, the
// size of the next vector set scripts/e2e/dispatch-next-vector-set.sh configures, is answered at
// that size, and 97 texts, a size the stub does not serve (768), no input and a deployment it does
// not serve are each answered with a code and a status that is not 2xx.
func TestStubEmbedAnswersEachSizeItServesAndRefusesWhatAzureWould(t *testing.T) {
	endpoint, client, _ := startStubEmbed(t, "stub-key", 0)
	tooMany := make([]string, stubEmbedMaxTexts+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("text %d", i)
	}
	for _, c := range []struct {
		name    string
		request stubEmbedRequest
		status  int
		code    string
		widths  []int
	}{
		{"97 texts", stubEmbedRequest{Model: "embed-v-4-0", Input: tooMany, InputType: "document", Dimensions: 1536, EncodingFormat: "float"}, http.StatusBadRequest, "too_many_inputs", nil},
		{"1024 wide", stubEmbedRequest{Model: "embed-v-4-0", Input: []string{"a text", "another text"}, InputType: "document", Dimensions: 1024, EncodingFormat: "float"}, http.StatusOK, "", []int{1024, 1024}},
		{"768 wide", stubEmbedRequest{Model: "embed-v-4-0", Input: []string{"a text"}, InputType: "document", Dimensions: 768, EncodingFormat: "float"}, http.StatusBadRequest, "unsupported_dimensions", nil},
		{"no input", stubEmbedRequest{Model: "embed-v-4-0", Input: nil, InputType: "document", Dimensions: 1536, EncodingFormat: "float"}, http.StatusBadRequest, "no_input", nil},
		{"another deployment", stubEmbedRequest{Model: "embed-v-5-0", Input: []string{"a text"}, InputType: "document", Dimensions: 1536, EncodingFormat: "float"}, http.StatusNotFound, "deployment_not_found", nil},
	} {
		status, code, widths := postStubEmbed(t, client, endpoint, "stub-key", c.request)
		if status != c.status || code != c.code || !slices.Equal(widths, c.widths) {
			t.Errorf("%s: HTTP %d %q, vectors %v wide; want HTTP %d %q, vectors %v wide", c.name, status, code, widths, c.status, c.code, c.widths)
		}
		t.Logf("%s: HTTP %d %q, vectors %v wide", c.name, status, code, widths)
	}
}

// getStubCalls reads GET /calls with key as the api-key header, and returns its status and the
// counts it answered.
func getStubCalls(t *testing.T, client *http.Client, endpoint, key string) (int, stubEmbedCalls) {
	t.Helper()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint+stubEmbedCallsRoute, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(stubEmbedKeyHeader, key)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var calls stubEmbedCalls
	if err := json.NewDecoder(response.Body).Decode(&calls); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	return response.StatusCode, calls
}

// TestStubEmbedServesTwoDeploymentsAndCountsTheCallsOfEach: Dispatch's own client for each of two
// deployments the stub serves, one asking for 1,536 floats and one for 1,024, as a current and a
// next embedder do, gets vectors of its own size; a client of a deployment the stub does not serve
// is refused 404; and GET /calls answers, behind the api-key, each deployment's answered batches
// and their texts by input type, which counts neither the refusal nor the other deployment's
// calls. -deployment names the deployments, and a stub given none serves Dispatch's default one.
func TestStubEmbedServesTwoDeploymentsAndCountsTheCallsOfEach(t *testing.T) {
	endpoint, client, logged := startStubEmbed(t, "stub-key", 0, "embed-v-4-0", "embed-next")
	current := azureClientFor(t, endpoint, "stub-key", client, "embed-v-4-0", 0)
	next := azureClientFor(t, endpoint, "stub-key", client, "embed-next", 1024)
	ctx := context.Background()
	for _, c := range []struct {
		azure     *embed.AzureClient
		texts     []string
		inputType embed.InputType
		width     int
	}{
		{current, []string{"a passage", "another passage", "a third passage"}, embed.InputDocument, 1536},
		{next, []string{"a passage", "another passage"}, embed.InputDocument, 1024},
		{next, []string{"a third passage", "a fourth passage"}, embed.InputDocument, 1024},
		{next, []string{"a query"}, embed.InputQuery, 1024},
	} {
		vectors, err := c.azure.Embed(ctx, c.texts, c.inputType)
		if err != nil {
			t.Fatalf("%s: %v", c.azure.Identity(), err)
		}
		for i, vector := range vectors {
			if len(vector) != c.width || math.Abs(norm(vector)-1) > 1e-6 {
				t.Errorf("%s: vector %d is %d wide with length %v, want %d wide with length 1", c.azure.Identity(), i, len(vector), norm(vector), c.width)
			}
		}
	}
	other := azureClientFor(t, endpoint, "stub-key", client, "embed-v-5-0", 0)
	if _, err := other.Embed(ctx, []string{"a passage"}, embed.InputDocument); err == nil ||
		!strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "deployment_not_found") {
		t.Errorf("a deployment the stub does not serve: error %v, want a 404 naming deployment_not_found", err)
	}

	status, calls := getStubCalls(t, client, endpoint, "stub-key")
	want := map[string]stubEmbedDeploymentCalls{
		"embed-v-4-0": {Document: stubEmbedCount{Calls: 1, Texts: 3}},
		"embed-next":  {Document: stubEmbedCount{Calls: 2, Texts: 4}, Query: stubEmbedCount{Calls: 1, Texts: 1}},
	}
	if status != http.StatusOK || !maps.Equal(calls.Deployments, want) {
		t.Errorf("GET /calls: HTTP %d %+v, want HTTP 200 %+v", status, calls.Deployments, want)
	}
	if status, calls := getStubCalls(t, client, endpoint, "another-key"); status != http.StatusUnauthorized || calls.Deployments != nil {
		t.Errorf("GET /calls with another key: HTTP %d %+v, want HTTP 401 and no counts", status, calls.Deployments)
	}
	if want := `deployment "embed-next", input type "query", 1 texts`; !strings.Contains(logged.String(), want) {
		t.Errorf("the stub's log lacks %q:\n%s", want, logged.String())
	}

	keyFile := credentialFileAt(t, "embed-key", "k\n")
	opts, err := stubEmbedArgs([]string{"-key-file", keyFile, "-deployment", "embed-v-4-0", "-deployment", " embed-next "})
	if err != nil || !slices.Equal(opts.deployments, []string{"embed-v-4-0", "embed-next"}) {
		t.Errorf("two -deployment flags: deployments %q, error %v; want embed-v-4-0 and embed-next", opts.deployments, err)
	}
	stub, err := newStubEmbed(stubEmbedOptions{listen: "127.0.0.1:0", key: "stub-key", lg: log.New(&syncBuffer{}, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer stub.close()
	if !slices.Equal(stub.deployments, []string{stubEmbedDefaultDeployment}) {
		t.Errorf("a stub given no deployment serves %q, want %s alone", stub.deployments, stubEmbedDefaultDeployment)
	}
}

// TestStubEmbedVectorOfIsDeterministicAndUnitLength: a text's vector is the same every time and
// on every machine (nothing but the text and its size go into it), different texts differ, and
// every vector of each size the stub serves is unit length, which is what cosine distance
// expects.
func TestStubEmbedVectorOfIsDeterministicAndUnitLength(t *testing.T) {
	// The first components of "spec loop" at 1,536 floats, fixed here so a change to the
	// derivation is noticed: a vector that drifts would silently re-rank a seed embedded by an
	// earlier build.
	want := []float32{0.023218982, -0.014978888, 0.024942707}
	vector := stubEmbedVectorOf("spec loop", 1536)
	if len(vector) != 1536 {
		t.Fatalf("a vector is %d wide, want 1536", len(vector))
	}
	if !slices.Equal(vector[:len(want)], want) {
		t.Errorf("the first components of \"spec loop\" are %v, want %v", vector[:len(want)], want)
	}
	for _, size := range stubEmbedSizes {
		vector := stubEmbedVectorOf("spec loop", size)
		if len(vector) != size {
			t.Errorf("a vector asked at %d floats is %d wide", size, len(vector))
		}
		if !slices.Equal(vector, stubEmbedVectorOf("spec loop", size)) {
			t.Errorf("at %d floats the same text gave two different vectors", size)
		}
		if slices.Equal(vector, stubEmbedVectorOf("spec loop ", size)) {
			t.Errorf("at %d floats two texts a space apart gave the same vector", size)
		}
		for _, text := range []string{"", "spec loop", strings.Repeat("x", 40_000)} {
			if length := norm(stubEmbedVectorOf(text, size)); math.Abs(length-1) > 1e-6 {
				t.Errorf("the %d-float vector of a %d-byte text has length %v, want 1", size, len(text), length)
			}
		}
	}
}

// TestStubEmbedCertificateCoversItsHostsAndIsItsOwnRoot: every -host value becomes a name or an
// IP on the certificate, and the certificate verifies against itself, which is what makes the
// written PEM enough for Dispatch's SSL_CERT_FILE.
func TestStubEmbedCertificateCoversItsHostsAndIsItsOwnRoot(t *testing.T) {
	hosts := []string{"dispatch-loadtest.internal", "127.0.0.1", "10.4.1.7"}
	certificate, certPEM, err := stubEmbedCertificate(hosts, time.Now())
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
		{[]string{"-key-file", keyFile, "extra"}, `unexpected argument "extra"`},
		{[]string{"-key-file", keyFile, "-deployment", " "}, "-deployment takes the name of an Azure deployment, not an empty one"},
		{[]string{"-key-file", keyFile, "-deployment", "embed-next", "-deployment", "embed-next"}, `-deployment "embed-next" is given twice`},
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
	lg := log.New(&syncBuffer{}, "", 0)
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
