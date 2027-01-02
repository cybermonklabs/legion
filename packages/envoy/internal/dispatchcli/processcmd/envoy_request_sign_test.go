package processcmd_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const listener = "http://127.0.0.1:9020"

func envoyEnv(t *testing.T, extra ...string) map[string]string {
	t.Helper()
	env := map[string]string{"ENVOY_CONFIG_FILE": filepath.Join(t.TempDir(), "envoy.json"), "ENVOY_URL": listener}
	for i := 0; i+1 < len(extra); i += 2 {
		env[extra[i]] = extra[i+1]
	}
	return env
}

func TestSignPrintsTheBearerAsOneAuthorizationLine(t *testing.T) {
	t.Parallel()
	x, err := run(t, "envoy-request sign", envoyEnv(t, "ENVOY_TOKEN", "listener-token-1"),
		"--method", "post", "--url", listener+"/v1/messages/send")
	if err != nil {
		t.Fatalf("Run() = %v", err)
	}
	if got := printed(x); got != "Authorization: Bearer listener-token-1\n" {
		t.Fatalf("stdout = %q", got)
	}
	if len(x.Warnings) != 0 || len(x.Calls) != 0 || x.SessionReads != 0 {
		t.Fatalf("warnings %q, steps %v, session reads %d; want none", x.Warnings, x.Names(), x.SessionReads)
	}
}

func TestSignComparesOriginsAsABrowserDoes(t *testing.T) {
	t.Parallel()
	env := envoyEnv(t, "ENVOY_TOKEN", "listener-token-2")
	env["ENVOY_URL"] = "http://listener.test/"
	x, err := run(t, "envoy-request sign", env, "--method=GET", "--url=HTTP://LISTENER.test:80/v1/sessions")
	if err != nil || printed(x) != "Authorization: Bearer listener-token-2\n" {
		t.Fatalf("Run() = %v, stdout %q; the default port and the case of scheme and host name the same origin", err, printed(x))
	}
}

func TestSignRefusesEachUsageWithExit2AndItsPrefix(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"missing method", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"--url", listener + "/x"}, "dispatch envoy-request sign: --method is required. Run dispatch envoy-request sign --help."},
		{"missing url", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"--method", "GET"}, "dispatch envoy-request sign: --url is required. Run dispatch envoy-request sign --help."},
		{"empty method", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"--method=", "--url", listener + "/x"}, "dispatch envoy-request sign: --method needs a value. Run dispatch envoy-request sign --help."},
		{"blank session", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"--method", "GET", "--url", listener + "/x", "--session", "  "}, "dispatch envoy-request sign: --session needs a value. Run dispatch envoy-request sign --help."},
		{"url of no http scheme", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"--method", "GET", "--url", "ftp://127.0.0.1:9020/x"}, "dispatch envoy-request sign: --url must be an http or https URL"},
		{"url with a space", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"--method", "GET", "--url", listener + "/a b"}, "dispatch envoy-request sign: --url must be an http or https URL"},
		{"url with credentials", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"--method", "GET", "--url", "http://user@127.0.0.1:9020/x"}, "dispatch envoy-request sign: --url must be an http or https URL"},
		{"another origin", envoyEnv(t, "ENVOY_TOKEN", "t"), []string{"--method", "GET", "--url", "http://127.0.0.1:9021/x"}, "dispatch envoy-request sign: --url names another origin than the Envoy listener the settings name (ENVOY_URL or envoy.url), and no credential goes to it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x, err := run(t, "envoy-request sign", row.env, row.args...)
			wantExit(t, err, 2)
			if len(x.Warnings) != 1 || x.Warnings[0] != row.want || len(x.Printed) != 0 {
				t.Fatalf("stderr %q, stdout %q; want %q and no stdout", x.Warnings, printed(x), row.want)
			}
		})
	}
}

func TestSignSaysEnvoyIsOffWithExit2(t *testing.T) {
	t.Parallel()
	env := envoyEnv(t)
	delete(env, "ENVOY_URL")
	x, err := run(t, "envoy-request sign", env, "--method", "GET", "--url", listener+"/x")
	wantExit(t, err, 2)
	if len(x.Warnings) != 1 || !strings.HasPrefix(x.Warnings[0], "dispatch envoy-request sign: Envoy is off: ") || len(x.Printed) != 0 {
		t.Fatalf("stderr %q, stdout %q", x.Warnings, printed(x))
	}
}

func TestSignSaysAnUnreadableBearerFileTurnsEnvoyOffAndNamesNoValue(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "secret-path-marker")
	x, err := run(t, "envoy-request sign", envoyEnv(t, "ENVOY_TOKEN_FILE", missing), "--method", "GET", "--url", listener+"/x")
	wantExit(t, err, 2)
	if len(x.Warnings) != 1 || !strings.HasPrefix(x.Warnings[0], "dispatch envoy-request sign: Envoy is off: ENVOY_TOKEN_FILE") || len(x.Printed) != 0 {
		t.Fatalf("stderr %q, stdout %q", x.Warnings, printed(x))
	}
}

func TestSignWithNoBearerAndNoBrokerRouteExits3AndNamesTheGap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"no broker", nil, "dispatch envoy-request sign: no credential: ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and AGENT_SECRETS_URL names no secrets broker to trade it at"},
		{"no identity", []string{"AGENT_SECRETS_URL", "http://broker.test"}, "dispatch envoy-request sign: no credential: ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and AGENT_SECRETS_MACHINE_IDENTITY names no identity this machine proves"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x, err := run(t, "envoy-request sign", envoyEnv(t, row.extra...), "--method", "GET", "--url", listener+"/x")
			wantExit(t, err, 3)
			if len(x.Warnings) != 1 || x.Warnings[0] != row.want || len(x.Printed) != 0 {
				t.Fatalf("stderr %q, stdout %q; want %q", x.Warnings, printed(x), row.want)
			}
		})
	}
}

func tokenFileEnv(t *testing.T, expiry time.Time) (map[string]string, *ecdsa.PrivateKey) {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := json.Marshal(map[string]any{"access_token": "file-access-token", "token_type": "DPoP", "expires_at": expiry.UTC().Format(time.RFC3339), "session": "session-one"})
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(dir, "credential.json")
	if err := os.WriteFile(tokenPath, file, 0o600); err != nil {
		t.Fatal(err)
	}
	return envoyEnv(t,
		"ENVOY_TOKEN", "bearer-that-token-file-skips",
		"AGENT_SECRETS_MACHINE_IDENTITY", "token-file",
		"CIPHER_TOKEN_FILE", tokenPath,
		"AGENT_SECRETS_SESSION", "session-one",
		"AGENT_SECRETS_KEY_DIR", dir,
	), key
}

func TestSignWithATokenFilePrintsTheDPoPTokenAndAProofForTheMethodAndURL(t *testing.T) {
	t.Parallel()
	env, key := tokenFileEnv(t, time.Now().Add(time.Hour))
	target := listener + "/v1/messages/send"
	x, err := run(t, "envoy-request sign", env, "--method", "post", "--url", target)
	if err != nil {
		t.Fatalf("Run() = %v; stderr %q", err, x.Warnings)
	}
	lines := strings.Split(strings.TrimSuffix(printed(x), "\n"), "\n")
	if len(lines) != 2 || lines[0] != "Authorization: DPoP file-access-token" || !strings.HasPrefix(lines[1], "DPoP: ") {
		t.Fatalf("stdout lines %q; want the DPoP token, then its proof", lines)
	}
	parts := strings.Split(strings.TrimPrefix(lines[1], "DPoP: "), ".")
	if len(parts) != 3 {
		t.Fatalf("proof %q is no compact JWS", lines[1])
	}
	var header struct {
		Type string `json:"typ"`
		Alg  string `json:"alg"`
	}
	var claims struct {
		Method string `json:"htm"`
		URL    string `json:"htu"`
		Hash   string `json:"ath"`
	}
	decode(t, parts[0], &header)
	decode(t, parts[1], &claims)
	sum := sha256.Sum256([]byte("file-access-token"))
	if header.Type != "dpop+jwt" || header.Alg != "ES256" || claims.Method != "POST" || claims.URL != target ||
		claims.Hash != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Fatalf("proof header %+v claims %+v; want a dpop+jwt ES256 proof of POST %s bound to the token (RFC 9449)", header, claims, target)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) != 64 {
		t.Fatalf("signature %q: %v", parts[2], err)
	}
	signed := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.PublicKey, signed[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Fatal("the proof is not signed by the key in AGENT_SECRETS_KEY_DIR")
	}
}

func TestSignExits1WhenTheCredentialCannotBeMinted(t *testing.T) {
	t.Parallel()
	env, _ := tokenFileEnv(t, time.Now().Add(-time.Hour))
	x, err := run(t, "envoy-request sign", env, "--method", "GET", "--url", listener+"/x")
	wantExit(t, err, 1)
	if len(x.Warnings) != 1 || !strings.HasPrefix(x.Warnings[0], "dispatch envoy-request sign: this machine's Envoy credential could not be minted: ") || len(x.Printed) != 0 {
		t.Fatalf("stderr %q, stdout %q", x.Warnings, printed(x))
	}
	if strings.Contains(x.Warnings[0], "file-access-token") {
		t.Fatalf("stderr %q holds the token", x.Warnings[0])
	}
}

func decode(t *testing.T, part string, into any) {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		t.Fatalf("decode %q: %v", part, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
}
