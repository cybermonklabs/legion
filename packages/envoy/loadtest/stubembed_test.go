package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// startStubEmbed starts a stub on a loopback port and gives back what an operator has: the https
// endpoint Dispatch would be pointed at, and a client that trusts the certificate the stub wrote
// as PEM, which is what SSL_CERT_FILE gives Dispatch. Nothing here trusts the stub any other way:
// the client's root pool holds the written file and nothing else.
func startStubEmbed(t *testing.T, key string) (endpoint string, client *http.Client) {
	t.Helper()
	return startStubEmbedWith(t, stubEmbedOptions{key: key})
}

// startStubEmbedWith is startStubEmbed for a stub of the options given, served on a loopback port
// with its certificate in a temporary directory.
func startStubEmbedWith(t *testing.T, opts stubEmbedOptions) (endpoint string, client *http.Client) {
	t.Helper()
	certOut := filepath.Join(t.TempDir(), "stub-embed.pem")
	opts.listen, opts.certOut, opts.lg = "127.0.0.1:0", certOut, log.New(io.Discard, "", 0)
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
	return "https://" + stub.addr(), client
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

// TestStubEmbedAnswersEachKindOfCallAtItsOwnTime: a query's embeddings call, the one a meaning
// search makes and its request line times, reaches Dispatch's own client no sooner than the query's
// answer time, and a document batch of the embedding queue no sooner than its own stated time,
// which no meaning search's time stands for: a stub that gives one kind a time answers the other
// well inside it. Each is counted under its own stand-ins.json key.
//
//nolint:paralleltest // its 400 ms bound on the call that waits no stated time is time the load of tests running beside it could use up.
func TestStubEmbedAnswersEachKindOfCallAtItsOwnTime(t *testing.T) {
	const latency = 400 * time.Millisecond
	took := func(opts stubEmbedOptions) (query, document time.Duration, served map[string]standInServed) {
		opts.key = "stub-key"
		endpoint, client := startStubEmbedWith(t, opts)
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

// TestStubEmbedRefusesAWrongAPIKey: the stub checks the api-key header Dispatch sends for the key
// form of credential (internal/dispatch/embed/azure.go:211), and 401 says nothing about the text.
func TestStubEmbedRefusesAWrongAPIKey(t *testing.T) {
	endpoint, client := startStubEmbed(t, "stub-key")
	azure := azureClientFor(t, endpoint, "another-key", client)
	_, err := azure.Embed(context.Background(), []string{"a text"}, embed.InputDocument)
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("error %v, want a 401 naming unauthorized", err)
	}
	t.Logf("a wrong api-key: %v", err)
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
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{}, "-key-file is required"},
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
