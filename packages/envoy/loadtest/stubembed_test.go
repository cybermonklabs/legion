package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	query := fmt.Sprintf("model %q, 1 texts, %d bytes, HTTP 200, query role first, query delay %dus\n", "embed-v-4-0", len("the words of a search"), delay.Microseconds())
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
	q := &stubEmbedQueryDelays{times: slices.Clone(want)}
	for pass := range 3 {
		dealt := make([]time.Duration, len(want))
		for i := range dealt {
			dealt[i] = q.deal()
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
	q := &stubEmbedQueryDelays{times: []time.Duration{time.Millisecond, 2 * time.Millisecond}, pairs: true}
	delayAt := func(at time.Time) time.Duration {
		_, delay := q.paired("one", at)
		return delay
	}
	start := time.Now()
	first := delayAt(start)
	if again := delayAt(start.Add(stubEmbedPairWindow - 1)); again != first {
		t.Errorf("a call within the window waited %v, want the first's %v", again, first)
	}
	if later := delayAt(start.Add(stubEmbedPairWindow)); later == first {
		t.Errorf("a search with the same text after the window waited %v again, want a time of its own", later)
	}
	if len(q.recent) != 1 {
		t.Errorf("the stub keeps %d texts, want the one within its window", len(q.recent))
	}
}

func TestStubEmbedDelaysDocuments(t *testing.T) {
	t.Parallel()
	keyFile := credentialFileAt(t, "embed-key", "stub-key\n")
	opts, err := stubEmbedArgs([]string{"-key-file", keyFile, "-query-delays", credentialFileAt(t, "query-us", "1000000\n"), "-delay-documents"})
	if err != nil {
		t.Fatal(err)
	}
	c := clocktest.New(time.Unix(0, 0))
	opts.clock = c
	endpoint, client, logged := serveStubEmbed(t, opts)
	azure := azureClientFor(t, endpoint, "stub-key", client)

	const text = "Which queue takes the nightly export?"
	first := beginStubEmbedCall(t, azure, text, embed.InputDocument)
	second := beginStubEmbedCall(t, azure, text, embed.InputDocument)
	for _, due := range c.AwaitArmed(t, "both document calls' delays", 2) {
		if delay := due.Sub(c.Now()); delay != time.Second {
			t.Errorf("a document call waits %v, want the file's 1s", delay)
		}
	}
	if early := logged.Lines("HTTP 200"); early != "" {
		t.Errorf("the stub answered before the delay was over: %q", early)
	}
	c.Advance(time.Second)
	first()
	second()
	want := fmt.Sprintf("1 texts, %d bytes, HTTP 200, document delay 1000000us\n", len(text))
	if lines := logged.Lines("HTTP 200"); strings.Count(lines, want) != 2 {
		t.Errorf("the stub logged the document calls as %q, want two lines ending %q", lines, want)
	}

	if _, err := stubEmbedArgs([]string{"-key-file", keyFile, "-delay-documents"}); err == nil ||
		!strings.Contains(err.Error(), "-delay-documents needs -query-delays") {
		t.Errorf("-delay-documents with no times: error %v, want a refusal naming -query-delays", err)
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

func stubEmbedDrawOptions(t *testing.T, mode string) stubEmbedOptions {
	t.Helper()
	keyFile := credentialFileAt(t, "embed-key", "stub-key\n")
	delays := credentialFileAt(t, "query-us", "1000000\n2000000\n3000000\n4000000\n5000000\n6000000\n7000000\n")
	args := []string{"-key-file", keyFile, "-query-delays", delays}
	if mode != "" {
		args = append(args, "-query-delay-draw", mode)
	}
	opts, err := stubEmbedArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	return opts
}

func beginStubEmbedQuery(t *testing.T, azure *embed.AzureClient, text string) func() {
	t.Helper()
	return beginStubEmbedCall(t, azure, text, embed.InputQuery)
}

func beginStubEmbedCall(t *testing.T, azure *embed.AzureClient, text string, as embed.InputType) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		vectors, err := azure.Embed(ctx, []string{text}, as)
		if err == nil && (len(vectors) != 1 || len(vectors[0]) != stubEmbedDimension) {
			err = fmt.Errorf("got %d vectors, want one %d-wide vector", len(vectors), stubEmbedDimension)
		}
		done <- err
	}()
	return func() {
		t.Helper()
		if err := testwait.Receive(t, "the "+string(as)+" call's answer", done); err != nil {
			t.Fatalf("the %s call was refused: %v", as, err)
		}
		cancel()
	}
}

func drawStubEmbedQuery(t *testing.T, azure *embed.AzureClient, c *clocktest.Fake, text string) time.Duration {
	t.Helper()
	now := c.Now()
	finish := beginStubEmbedQuery(t, azure, text)
	due := c.AwaitArmed(t, "the query's delay", 1)[0]
	delay := due.Sub(now)
	c.Advance(delay)
	finish()
	return delay
}

func drawStubEmbedPair(t *testing.T, first, second *embed.AzureClient, c *clocktest.Fake, text string) [2]time.Duration {
	t.Helper()
	now := c.Now()
	finishFirst := beginStubEmbedQuery(t, first, text)
	firstDue := c.AwaitArmed(t, "the first call's delay", 1)[0]
	c.Advance(10 * time.Millisecond)
	secondAt := c.Now()
	finishSecond := beginStubEmbedQuery(t, second, text)
	due := c.AwaitArmed(t, "both calls' delays", 2)
	secondDue := due[0]
	if secondDue.Equal(firstDue) {
		secondDue = due[1]
	}
	c.Advance(due[len(due)-1].Sub(c.Now()))
	finishFirst()
	finishSecond()
	return [2]time.Duration{firstDue.Sub(now), secondDue.Sub(secondAt)}
}

func TestStubEmbedDrawsByTextAcrossStubs(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"by-text", "by-text-second-apart"} {
		t.Run(mode, func(t *testing.T) {
			opts := stubEmbedDrawOptions(t, mode)
			clocks := [2]*clocktest.Fake{clocktest.New(time.Unix(0, 0)), clocktest.New(time.Unix(123, 0))}
			var clients [2]*embed.AzureClient
			var logs [2]*logtest.Buffer
			for i := range clients {
				opts.clock = clocks[i]
				endpoint, client, logged := serveStubEmbed(t, opts)
				clients[i], logs[i] = azureClientFor(t, endpoint, "stub-key", client), logged
			}
			seen := map[time.Duration]bool{}
			different := false
			for i := range 32 {
				text := fmt.Sprintf("search text %d", i)
				first := drawStubEmbedPair(t, clients[0], clients[0].ForDeployment("another-deployment"), clocks[0], text)
				second := drawStubEmbedPair(t, clients[1], clients[1], clocks[1], text)
				repeat := drawStubEmbedPair(t, clients[0], clients[0], clocks[0], text)
				if first != second || first != repeat {
					t.Fatalf("%s text %q drew %v, %v and %v across stubs and searches", mode, text, first, second, repeat)
				}
				seen[first[0]] = true
				if first[0] != first[1] {
					different = true
					if mode == "by-text" {
						t.Fatalf("by-text gave equal texts different delays: %v", first)
					}
				}
			}
			if len(seen) < 4 {
				t.Errorf("different texts used only %d of the file's seven times: %v", len(seen), seen)
			}
			if mode == "by-text-second-apart" && !different {
				t.Error("the second call never took its own text-fixed draw")
			}
			for _, logged := range logs {
				if first, second := strings.Count(logged.String(), "query role first,"), strings.Count(logged.String(), "query role second,"); first == 0 || first != second {
					t.Errorf("paired calls logged %d first and %d second roles:\n%s", first, second, logged.String())
				}
			}
		})
	}
}

func TestStubEmbedDrawsOncePerSearch(t *testing.T) {
	t.Parallel()
	opts := stubEmbedDrawOptions(t, "by-search")
	c := clocktest.New(time.Unix(0, 0))
	opts.clock = c
	endpoint, client, _ := serveStubEmbed(t, opts)
	azure := azureClientFor(t, endpoint, "stub-key", client)
	seen := map[time.Duration]bool{}
	for i := range 32 {
		second := azure
		if i%2 == 0 {
			second = azure.ForDeployment("another-deployment")
		}
		pair := drawStubEmbedPair(t, azure, second, c, "the same search text")
		if pair[0] != pair[1] {
			t.Fatalf("the two calls of one search drew different delays: %v", pair)
		}
		seen[pair[0]] = true
	}
	if len(seen) < 2 {
		t.Errorf("later searches of the same text all drew the same time: %v", seen)
	}
}

func TestStubEmbedDrawsEachCallByDefault(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"", "each-call"} {
		opts := stubEmbedDrawOptions(t, mode)
		c := clocktest.New(time.Unix(0, 0))
		opts.clock = c
		endpoint, client, _ := serveStubEmbed(t, opts)
		azure := azureClientFor(t, endpoint, "stub-key", client)
		different := false
		for range 32 {
			pair := drawStubEmbedPair(t, azure, azure, c, "the same search text")
			different = different || pair[0] != pair[1]
		}
		if !different {
			t.Errorf("mode %q never drew separate times for equal-text calls", mode)
		}
	}
}

// The SHA-256 of "abc" is ba7816bf8f01cfea 414140de5dae2223 …, and those two words are 2 and 0
// modulo the file's seven times.
func TestStubEmbedPicksTheLinesAnotherProgramComputes(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string][2]time.Duration{
		"by-text":              {3 * time.Second, 3 * time.Second},
		"by-text-second-apart": {3 * time.Second, 1 * time.Second},
	} {
		opts := stubEmbedDrawOptions(t, mode)
		c := clocktest.New(time.Unix(0, 0))
		opts.clock = c
		endpoint, client, _ := serveStubEmbed(t, opts)
		azure := azureClientFor(t, endpoint, "stub-key", client)
		if got := drawStubEmbedPair(t, azure, azure, c, "abc"); got != want {
			t.Errorf("%s drew %v for the two calls of \"abc\", want %v", mode, got, want)
		}
	}
}

func TestStubEmbedTakesACallAfterTheFirstEndedForANewFirst(t *testing.T) {
	t.Parallel()
	opts := stubEmbedDrawOptions(t, "by-text-second-apart")
	c := clocktest.New(time.Unix(0, 0))
	opts.clock = c
	endpoint, client, logged := serveStubEmbed(t, opts)
	azure := azureClientFor(t, endpoint, "stub-key", client)

	answered := drawStubEmbedQuery(t, azure, c, "abc")
	late := drawStubEmbedQuery(t, azure.ForDeployment("another-deployment"), c, "abc")
	if answered != late {
		t.Errorf("a call after the first was answered drew %v, want the first call's %v", late, answered)
	}

	gaveUp, cancel := context.WithCancel(testwait.Context(t))
	ended := make(chan error, 1)
	go func() {
		_, err := azure.Embed(gaveUp, []string{"abc"}, embed.InputQuery)
		ended <- err
	}()
	c.AwaitArmed(t, "the delay of a call its caller gives up on", 1)
	cancel()
	if err := testwait.Receive(t, "the call its caller gave up on", ended); err == nil {
		t.Error("a call its caller gave up on was answered")
	}
	testwait.Until(t, "the stub to log the call its caller gave up on", func() (string, bool) {
		return logged.String(), strings.Count(logged.String(), "query role") == 3
	})
	if next := drawStubEmbedQuery(t, azure, c, "abc"); next != answered {
		t.Errorf("a call after the first's caller gave up drew %v, want the first call's %v", next, answered)
	}
	if firsts := strings.Count(logged.String(), "query role first, query delay 3000000us\n"); firsts != 4 {
		t.Errorf("the stub logged %d first calls of 3 s, want each of the four calls with no partner:\n%s", firsts, logged.String())
	}
}

func TestStubEmbedPairsCallsThatWaitTogether(t *testing.T) {
	t.Parallel()
	opts := stubEmbedDrawOptions(t, "by-text-second-apart")
	c := clocktest.New(time.Unix(0, 0))
	opts.clock = c
	endpoint, client, logged := serveStubEmbed(t, opts)
	azure := azureClientFor(t, endpoint, "stub-key", client)
	const calls = 16
	finish := make([]func(), calls)
	for i := range finish {
		finish[i] = beginStubEmbedQuery(t, azure, "abc")
	}
	c.AwaitArmed(t, "every call's delay", calls)
	c.Advance(3 * time.Second)
	for _, answered := range finish {
		answered()
	}
	firsts := strings.Count(logged.String(), "query role first, query delay 3000000us\n")
	seconds := strings.Count(logged.String(), "query role second, query delay 1000000us\n")
	if firsts != calls/2 || seconds != calls/2 {
		t.Errorf("%d calls of one text that wait together logged %d first and %d second, want half of each:\n%s", calls, firsts, seconds, logged.String())
	}
}

func TestStubEmbedRefusesAnInvalidDrawSelector(t *testing.T) {
	t.Parallel()
	keyFile := credentialFileAt(t, "embed-key", "stub-key\n")
	delays := credentialFileAt(t, "query-us", "1000000\n")
	for _, mode := range []string{"each-call", "by-text", "by-text-second-apart", "by-search"} {
		_, err := stubEmbedArgs([]string{"-key-file", keyFile, "-query-delay-draw", mode})
		if err == nil || !strings.Contains(err.Error(), "-query-delay-draw") || !strings.Contains(err.Error(), "-query-delays") {
			t.Errorf("selector %q without a file: error %v, want a refusal naming both flags", mode, err)
		}
	}
	for _, mode := range []string{"unknown", ""} {
		_, err := stubEmbedArgs([]string{"-key-file", keyFile, "-query-delays", delays, "-query-delay-draw", mode})
		if err == nil || !strings.Contains(err.Error(), "-query-delay-draw") || !strings.Contains(err.Error(), fmt.Sprintf("%q", mode)) {
			t.Errorf("unknown selector %q: error %v, want a refusal naming the flag and value", mode, err)
		}
	}
}
