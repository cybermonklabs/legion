package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
)

func startStubEmbed(t *testing.T, key string) (endpoint string, client *http.Client) {
	t.Helper()
	certOut := filepath.Join(t.TempDir(), "stub-embed.pem")
	stub, err := newStubEmbed(stubEmbedOptions{
		listen: "127.0.0.1:0", certOut: certOut, key: key,
		lg: log.New(io.Discard, "", 0),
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
	return "https://" + stub.addr(), client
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
