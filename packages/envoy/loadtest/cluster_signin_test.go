package main

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/signin"
)

// copySignInSettings are production's sign-in settings, which infra/gcp's render sets for
// production's stack (agent-infra dispatch/Pulumi.prod.yaml at d20bd5f8: signIn, signInClientId,
// signInDomain), each with the value the copy's Dispatch and its migrate Job set and why: Google's
// issuer as production's, and the run's own client, secret and domain, which loadgen stub-identity
// signs people in for.
var copySignInSettings = []struct{ name, value, why string }{
	{"DISPATCH_SIGNIN_ISSUER", stubIdentityGoogleIssuer, "production's: Google's issuer, the one boot takes a Workspace domain under, whose host the Dispatch pods resolve to the stand-in"},
	{"DISPATCH_SIGNIN_CLIENT_ID", "dispatch-copy", "the run's client, the one cluster.sh starts loadgen stub-identity for (standins.sh SIGN_IN_CLIENT_ID)"},
	{"DISPATCH_SIGNIN_CLIENT_SECRET", "secretKeyRef dispatch-credentials/SIGN_IN_CLIENT_SECRET", "the run's throwaway secret, from the run's Secret, which the stand-in checks"},
	{"DISPATCH_SIGNIN_DOMAIN", "example.com", "the run's Workspace domain, the one cluster.sh starts loadgen stub-identity for (standins.sh SIGN_IN_DOMAIN)"},
}

// manifestHostAliases is each hostAliases entry of a manifest: its IP and its host names.
var manifestHostAliases = regexp.MustCompile(`(?m)^\s+hostAliases:\n\s+- ip: (\S+)\n\s+hostnames: \[([^\]]*)\]$`)

// TestTheCopySignsPeopleInWithGoogleAtTheStandIn: the copy's Dispatch and its migrate Job set
// production's sign-in settings (copySignInSettings) and no header identity; the Dispatch pods
// alone, of every manifest of the copy, resolve the host of the issuer to the stand-in's Service,
// whose port 443 is the issuer URL's and reaches the stand-in; and the runner and the drive, whose
// people sign in there, name the stand-in at its own port and trust the certificate it writes.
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
	// The scratch-instance tool's Job aliases sqladmin.googleapis.com to Google's private API
	// address; only the sign-in host must resolve to the stand-in, and only in Dispatch's pods.
	var aliased []string
	for _, path := range manifests {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		entries := manifestHostAliases.FindAllStringSubmatch(string(body), -1)
		if !slices.ContainsFunc(entries, func(e []string) bool { return strings.TrimSpace(e[2]) == issuer.Hostname() }) {
			continue
		}
		aliased = append(aliased, filepath.Base(path))
		if len(entries) != 1 || entries[0][1] != `"__SIGN_IN_ISSUER_IP__"` {
			t.Errorf("%s's host aliases are %q, want the one entry resolving %s to the stand-in's cluster IP (__SIGN_IN_ISSUER_IP__)", filepath.Base(path), entries, issuer.Hostname())
		}
	}
	if !slices.Equal(aliased, []string{"dispatch.yaml"}) {
		t.Errorf("the manifests resolving %s are %v, want dispatch.yaml's Dispatch pods alone", issuer.Hostname(), aliased)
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
	// The runner's people reach the stand-in in their own pod on loopback, since a pod's connection
	// to itself through its own Service times out under GKE Dataplane V2; another pod's reach it at
	// its Service.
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
