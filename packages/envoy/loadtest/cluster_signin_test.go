package main

import (
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/signin"
)

var copySignInSettings = []struct{ name, value, why string }{
	{"DISPATCH_SIGNIN_ISSUER", stubIdentityGoogleIssuer, "production's: Google's issuer, the one boot takes a Workspace domain under, whose host the Dispatch pods resolve to the stand-in"},
	{"DISPATCH_SIGNIN_CLIENT_ID", "dispatch-copy", "the run's client, the one cluster.sh starts loadgen stub-identity for (standins.sh SIGN_IN_CLIENT_ID)"},
	{"DISPATCH_SIGNIN_CLIENT_SECRET", "secretKeyRef dispatch-credentials/SIGN_IN_CLIENT_SECRET", "the run's throwaway secret, from the run's Secret, which the stand-in checks"},
	{"DISPATCH_SIGNIN_DOMAIN", "example.com", "the run's Workspace domain, the one cluster.sh starts loadgen stub-identity for (standins.sh SIGN_IN_DOMAIN)"},
}

var manifestHostAlias = regexp.MustCompile(`(?m)^\s+- ip: (\S+)\n\s+hostnames: \[([^\]]*)\]$`)

// TestTheCopySignsPeopleInWithGoogleAtTheStandIn: the copy's Dispatch and its migrate Job set
// production's sign-in settings (copySignInSettings) and no header identity; the Dispatch pods
// alone, of every manifest of the copy, resolve the host of the issuer to the stand-in's Service,
// whose port 443 is the issuer URL's and reaches the stand-in, and the other host aliases on the
// Dispatch pods and the migrate Job are the file store's, the stub embedder's and, on the Dispatch
// pods, the SQL proxy's; and the runner and the drive, whose people sign in there, name the
// stand-in at its own port and trust the certificate it writes.
func TestTheCopySignsPeopleInWithGoogleAtTheStandIn(t *testing.T) {
	t.Parallel()
	for _, manifest := range []string{"dispatch.yaml", "dispatch-migrate.yaml"} {
		values := manifestValues(t, manifest)
		for _, setting := range copySignInSettings {
			if values[setting.name] != setting.value {
				t.Errorf("%s sets %s to %q, want %q: %s", manifest, setting.name, values[setting.name], setting.value, setting.why)
			}
		}
		for _, header := range []string{"DISPATCH_IDENTITY", "DISPATCH_IDENTITY_HEADER_TRUSTED"} {
			if value, set := values[header]; set {
				t.Errorf("%s sets %s to %q: the copy takes a person from Google sign-in alone, as production does", manifest, header, value)
			}
		}
	}

	issuer, err := url.Parse(stubIdentityGoogleIssuer)
	if err != nil {
		t.Fatal(err)
	}
	manifests, err := filepath.Glob(filepath.Join("cluster", "manifests", "*"))
	if err != nil {
		t.Fatal(err)
	}
	issuerAlias := [2]string{`"__SIGN_IN_ISSUER_IP__"`, issuer.Hostname()}
	fileStoreAlias := [2]string{`"__FILE_STORE_IP__"`, "storage.__NAMESPACE__.svc.cluster.local"}
	stubEmbedAlias := [2]string{`"__STUB_EMBED_IP__"`, `"__STUB_EMBED_ALIAS__"`}
	sqlProxyAlias := [2]string{`"__SQL_PROXY_ADMIN_ADDRESS__"`, "sqladmin.googleapis.com"}
	want := map[string][][2]string{
		"dispatch.yaml":         {issuerAlias, fileStoreAlias, stubEmbedAlias, sqlProxyAlias},
		"dispatch-migrate.yaml": {fileStoreAlias, stubEmbedAlias},
	}
	aliases := map[string][][2]string{}
	for _, path := range manifests {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(path)
		for _, entry := range manifestHostAlias.FindAllStringSubmatch(string(body), -1) {
			alias := [2]string{entry[1], strings.TrimSpace(entry[2])}
			if _, ok := want[name]; ok || slices.Contains([]string{issuerAlias[1], fileStoreAlias[1], stubEmbedAlias[1]}, alias[1]) {
				aliases[name] = append(aliases[name], alias)
			}
		}
	}
	if !maps.EqualFunc(aliases, want, slices.Equal) {
		t.Errorf("the manifests' host aliases are %q, want %q: the issuer's host resolved to the stand-in's cluster IP on dispatch.yaml's Dispatch pods alone, and the file store's and the stub embedder's hosts on the Dispatch pods and the migrate Job", aliases, want)
	}

	service, err := os.ReadFile(filepath.Join("cluster", "manifests", "stub-identity.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"      port: 443\n      targetPort: 8445\n", "      port: 8445\n      targetPort: 8445\n"} {
		if !strings.Contains(string(service), port) {
			t.Errorf("stub-identity.yaml's Service does not serve %q: Dispatch dials the issuer's https port, the people the stand-in's own, and the stand-in listens on 8445", port)
		}
	}
	for _, manifest := range []struct{ name, issuer, roots string }{
		{"runner.yaml", "https://127.0.0.1:8445", "/work/stub-identity/cert.pem"},
		{"drive.yaml", "https://stub-identity.__NAMESPACE__.svc:8445", "/var/run/stub-identity/cert.pem"},
	} {
		values := manifestValues(t, manifest.name)
		if got := values[signin.IssuerEnv]; got != manifest.issuer {
			t.Errorf("%s sets %s to %q, want %q", manifest.name, signin.IssuerEnv, got, manifest.issuer)
		}
		if got := values[signin.RootsEnv]; got != manifest.roots {
			t.Errorf("%s sets %s to %q, want %q, the certificate the stand-in writes", manifest.name, signin.RootsEnv, got, manifest.roots)
		}
	}
}
