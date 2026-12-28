package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/logtest"
)

func startStubEmbed(t *testing.T, key string) (endpoint string, client *http.Client) {
	t.Helper()
	return startStubEmbedWith(t, stubEmbedOptions{key: key})
}

func startStubEmbedWith(t *testing.T, opts stubEmbedOptions) (endpoint string, client *http.Client) {
	t.Helper()
	endpoint, client, _ = serveStubEmbed(t, opts)
	return endpoint, client
}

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

func TestStubEmbedRefusesAWrongAPIKey(t *testing.T) {
	endpoint, client := startStubEmbed(t, "stub-key")
	azure := azureClientFor(t, endpoint, "another-key", client)
	_, err := azure.Embed(context.Background(), []string{"a text"}, embed.InputDocument)
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("error %v, want a 401 naming unauthorized", err)
	}
	t.Logf("a wrong api-key: %v", err)
}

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

func TestAStubEmbedThatStartsAgainServesTheCertificateItsServersTrust(t *testing.T) {
	dir := t.TempDir()
	pair := filepath.Join(dir, "stub", "pair.pem")
	start := func(host string) ([]byte, error) {
		ln, config, certPEM, err := listenStandInTLS("127.0.0.1:0", []string{host}, "", pair)
		if err != nil {
			return nil, err
		}
		defer ln.Close()
		if len(config.Certificates) != 1 || config.Certificates[0].PrivateKey == nil {
			t.Fatalf("it serves %d certificates, want one with its key", len(config.Certificates))
		}
		return certPEM, nil
	}
	first, err := start("embed.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := start("embed.example.test"); err != nil || !bytes.Equal(again, first) {
		t.Errorf("the second start serves another certificate (%v), which a server that read its roots before does not trust", err)
	}
	if _, err := start("other.example.test"); err == nil {
		t.Error("a start for a host the kept certificate does not cover was taken")
	}
	if info, err := os.Stat(pair); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the kept key's file is %v (%v), want it readable by its owner alone", info, err)
	}
}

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

func TestStubEmbedReadsItsKeyFromAFile(t *testing.T) {
	const key = "stub-embed-api-key"
	path := credentialFileAt(t, "embed-key", key+" \t\n")
	opts, err := stubEmbedArgs([]string{"-key-file", path})
	if err != nil {
		t.Fatalf("-key-file was refused: %v", err)
	}
	if opts.key != key {
		t.Errorf("the key is %q, want the file's content with its trailing white space trimmed", opts.key)
	}

	absent := filepath.Join(t.TempDir(), "absent-key")
	for _, bad := range []string{absent, credentialFileAt(t, "empty-key", " \n")} {
		if _, err := stubEmbedArgs([]string{"-key-file", bad}); err == nil ||
			!strings.Contains(err.Error(), "-key-file") || !strings.Contains(err.Error(), bad) {
			t.Errorf("-key-file %s: refusal %v, want one naming the flag and the path", bad, err)
		}
	}
}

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

func TestStubEmbedDealsEachQueryDelayOnceBeforeItRepeatsOne(t *testing.T) {
	want := make([]time.Duration, 200)
	for i := range want {
		want[i] = time.Duration(i) * time.Millisecond
	}
	s := &stubEmbedder{queryDelays: slices.Clone(want)}
	for pass := range 3 {
		dealt := make([]time.Duration, len(want))
		for i := range dealt {
			dealt[i] = s.drawQueryDelay()
		}
		if slices.IsSorted(dealt) {
			t.Errorf("pass %d dealt the delays in the file's order", pass)
		}
		slices.Sort(dealt)
		if !slices.Equal(dealt, want) {
			t.Errorf("pass %d dealt %v, want each delay once", pass, dealt)
		}
	}
}

// TestStubEmbedAnswersBothCallsOfASearchAfterOneTime: a server that sends each search's text twice
// takes the first answer, and production's time of a pair is already that one.
func TestStubEmbedAnswersBothCallsOfASearchAfterOneTime(t *testing.T) {
	drawn := regexp.MustCompile(`query delay (\d+)us`)
	delaysOf := func(pairs bool, texts ...string) []string {
		t.Helper()
		endpoint, client, logged := serveStubEmbed(t, stubEmbedOptions{key: "stub-key", queryPairs: pairs,
			queryDelays: []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond, 4 * time.Millisecond}})
		azure := azureClientFor(t, endpoint, "stub-key", client)
		var calls sync.WaitGroup
		for _, text := range texts {
			calls.Go(func() {
				if _, err := azure.Embed(context.Background(), []string{text}, embed.InputQuery); err != nil {
					t.Errorf("the query call was refused: %v", err)
				}
			})
		}
		calls.Wait()
		var out []string
		for _, m := range drawn.FindAllStringSubmatch(logged.String(), -1) {
			out = append(out, m[1])
		}
		slices.Sort(out)
		if len(out) != len(texts) {
			t.Fatalf("%d query calls logged the delays %v, want one each", len(texts), out)
		}
		return out
	}
	if got := delaysOf(true, "the words of a search", "the words of a search"); got[0] != got[1] {
		t.Errorf("two calls of one text waited %v us, want one time for both", got)
	}
	if got := delaysOf(true, "the words of a search", "the words of another"); got[0] == got[1] {
		t.Errorf("two calls of two texts at once waited %v us, want a time each", got)
	}
	if got := delaysOf(false, "the words of a search", "the words of a search"); got[0] == got[1] {
		t.Errorf("with single calls' times, two calls of one text waited %v us, want a time each", got)
	}
}

func TestStubEmbedDrawsAgainForATextAskedLater(t *testing.T) {
	s := &stubEmbedder{queryDelays: []time.Duration{time.Millisecond, 2 * time.Millisecond}, queryPairs: true}
	start := time.Now()
	first := s.queryDelayOf("one", start)
	if again := s.queryDelayOf("one", start.Add(stubEmbedPairWindow-1)); again != first {
		t.Errorf("a call within the window waited %v, want the first's %v", again, first)
	}
	if later := s.queryDelayOf("one", start.Add(stubEmbedPairWindow)); later == first {
		t.Errorf("a search with the same text after the window waited %v again, want a time of its own", later)
	}
	if len(s.queryRecent) != 1 {
		t.Errorf("the stub keeps %d texts, want the one within its window", len(s.queryRecent))
	}
}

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
	if opts.queryPairs {
		t.Error("the stub read single calls' times as those of pairs")
	}
	pairs := queryDelaysOfPairs + "\n" + strings.Repeat("412000\n", queryDelaysPairsLeast)
	if opts, err := stubEmbedArgs([]string{"-key-file", keyFile, "-query-delays", write("pairs", pairs)}); err != nil || !opts.queryPairs || len(opts.queryDelays) != queryDelaysPairsLeast {
		t.Errorf("a file of pairs read as %d times, of pairs %t (%v)", len(opts.queryDelays), opts.queryPairs, err)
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
		{write("few-pairs", queryDelaysOfPairs+"\n412000\n"), "1 times of pairs"},
		{write("late-pairs", "412000\n"+queryDelaysOfPairs+"\n"), "line 2"},
	} {
		_, err := stubEmbedArgs([]string{"-key-file", keyFile, "-query-delays", bad.path})
		if err == nil || !strings.Contains(err.Error(), "-query-delays") || !strings.Contains(err.Error(), bad.path) ||
			!strings.Contains(err.Error(), bad.want) {
			t.Errorf("-query-delays %s: refusal %v, want one naming the flag, the file and %q", bad.path, err, bad.want)
		}
	}
}
