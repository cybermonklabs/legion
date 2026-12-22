package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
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
func startStubEmbed(t *testing.T, key string) (endpoint string, client *http.Client) {
	t.Helper()
	endpoint, client, _ = serveStubEmbed(t, stubEmbedOptions{key: key})
	return endpoint, client
}

// serveStubEmbed is startStubEmbed for the options opts gives, served on a loopback port, with its
// certificate in a directory of the test's and its log in the buffer it answers.
func serveStubEmbed(t *testing.T, opts stubEmbedOptions) (endpoint string, client *http.Client, logged *logtest.Buffer) {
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

// TestStubEmbedAnswersAQueryCallAfterADrawnDelayAndABatchAtOnce: given production's query
// embedding times (-query-delays), the stub holds each query call's answer (input_type query) for
// a time drawn from them and logs that time on the call's line, in whole microseconds as
// /api/v2/search-records gives embed_us; a batch the embedding queue sends (input_type document)
// is answered with no wait, and its line names none. Each line names the model (deployment) the
// request named. The times are one value, so every draw is that value, and the query's answer
// comes no sooner than it.
func TestStubEmbedAnswersAQueryCallAfterADrawnDelayAndABatchAtOnce(t *testing.T) {
	const delay = 300 * time.Millisecond
	endpoint, client, logged := serveStubEmbed(t, stubEmbedOptions{key: "stub-key", queryDelays: []time.Duration{delay}})
	azure := azureClientFor(t, endpoint, "stub-key", client)

	if _, err := azure.Embed(context.Background(), []string{"a document the queue embeds"}, embed.InputDocument); err != nil {
		t.Fatalf("the batch was refused: %v", err)
	}
	batch := fmt.Sprintf("model %q, 1 texts, %d bytes, HTTP 200\n", "embed-v-4-0", len("a document the queue embeds"))
	if line := logged.Lines("HTTP 200"); !strings.HasSuffix(line, batch) {
		t.Fatalf("the stub logged the batch call as %q, want a line ending %q, which names no delay", line, batch)
	}

	started := time.Now()
	if _, err := azure.Embed(context.Background(), []string{"the words of a search"}, embed.InputQuery); err != nil {
		t.Fatalf("the query call was refused: %v", err)
	}
	took := time.Since(started)
	if took < delay {
		t.Errorf("the query call was answered in %v, before the %v drawn for it", took, delay)
	}
	query := fmt.Sprintf("model %q, 1 texts, %d bytes, HTTP 200, query delay %dus\n", "embed-v-4-0", len("the words of a search"), delay.Microseconds())
	if line := logged.Lines("query delay"); !strings.HasSuffix(line, query) || strings.Count(line, "\n") != 1 {
		t.Errorf("the stub logged the query calls as %q, want one line ending %q:\n%s", line, query, logged.String())
	}
	t.Logf("a query call answered in %v after a drawn %v; the stub logged:\n%s", took, delay, logged.String())
}

// TestStubEmbedAnswersAQueryCallAtOnceWithNoTimesGiven: without -query-delays a query call is
// answered as a batch is, with no wait and no delay on its line, which is the stub every run before
// this option had.
func TestStubEmbedAnswersAQueryCallAtOnceWithNoTimesGiven(t *testing.T) {
	endpoint, client, logged := serveStubEmbed(t, stubEmbedOptions{key: "stub-key"})
	azure := azureClientFor(t, endpoint, "stub-key", client)
	if _, err := azure.Embed(context.Background(), []string{"the words of a search"}, embed.InputQuery); err != nil {
		t.Fatalf("the query call was refused: %v", err)
	}
	want := fmt.Sprintf("1 texts, %d bytes, HTTP 200\n", len("the words of a search"))
	if line := logged.Lines("HTTP 200"); !strings.HasSuffix(line, want) {
		t.Errorf("the stub logged the query call as %q, want a line ending %q, which names no delay", line, want)
	}
}

// TestStubEmbedReadsItsQueryDelaysFromAFile: -query-delays names a file of production's query
// embedding times, one embed_us a line, which the stub reads into the times it draws from, a blank
// line passed over. A file that cannot be read, a line that is no whole number of microseconds or
// is less than 0, and a file that holds no time are each refused naming the flag and the file
// before the port is taken; with no -query-delays the stub draws nothing.
func TestStubEmbedReadsItsQueryDelaysFromAFile(t *testing.T) {
	keyFile := credentialFileAt(t, "embed-key", "k\n")
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	opts, err := stubEmbedArgs([]string{"-key-file", keyFile, "-query-delays", write("embed-us", "412000\n\n1250\n0\n")})
	if err != nil {
		t.Fatalf("-query-delays was refused: %v", err)
	}
	if want := []time.Duration{412 * time.Millisecond, 1250 * time.Microsecond, 0}; !slices.Equal(opts.queryDelays, want) {
		t.Errorf("the stub read %v, want %v", opts.queryDelays, want)
	}
	if opts, err := stubEmbedArgs([]string{"-key-file", keyFile}); err != nil || opts.queryDelays != nil {
		t.Errorf("with no -query-delays the stub read %v (%v), want none", opts.queryDelays, err)
	}
	for _, bad := range []struct{ path, want string }{
		{filepath.Join(t.TempDir(), "absent"), "no such file"},
		{write("words", "412000\nfast\n"), `line 2: "fast"`},
		{write("fraction", "41.2\n"), `line 1: "41.2"`},
		{write("negative", "-5\n"), `line 1: "-5"`},
		{write("empty", "\n\n"), "holds no time"},
	} {
		_, err := stubEmbedArgs([]string{"-key-file", keyFile, "-query-delays", bad.path})
		if err == nil || !strings.Contains(err.Error(), "-query-delays") || !strings.Contains(err.Error(), bad.path) ||
			!strings.Contains(err.Error(), bad.want) {
			t.Errorf("-query-delays %s: refusal %v, want one naming the flag, the file and %q", bad.path, err, bad.want)
		}
	}
}
