package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// brokerIntrospection is the broker's answer to an introspection of one token, as the broker
// stand-in serves it from introspections.json: the fields of oauthwire.Introspection the mint
// sets, under their JSON names. The load test may import no Cipher package (dispatch-modules'
// dispatch-cipher-published-only), so TestTheMintedCredentialsAreTheBrokersEncoding holds these
// and the names below to oauthwire's.
type brokerIntrospection struct {
	Active       bool     `json:"active"`
	Session      string   `json:"session,omitempty"`
	Person       string   `json:"person,omitempty"`
	ProjectScope string   `json:"project_scope,omitempty"`
	Projects     []string `json:"projects,omitempty"`
	Scope        string   `json:"scope,omitempty"`
	ExpiresAt    int64    `json:"exp,omitempty"`
	ClientID     string   `json:"client_id,omitempty"`
	Thumbprint   string   `json:"jkt,omitempty"`
}

const (
	brokerExchangeClientID          = "dispatch-token-exchange"
	brokerProjectScopePerson        = "person"
	brokerProjectScopeNamed         = "named"
	brokerLegionDaemonSessionPrefix = "legion-daemon:"
	brokerScopeLegionStatus         = "legion-status"
)

// mixPersonalTokenScopes are the scopes of the replay's personal token: person, approve, p0 and
// issue-create.
var mixPersonalTokenScopes = []string{"person", "approve", "p0", "issue-create"}

func runMixCredentialsCommand(args []string) error {
	fs := newCommandFlagSet("mix-credentials", "-pg-file <file> -copy <copy.json> -out <directory> -target cloudsql|incluster [flags]", "Creates throwaway replay credentials only after the copy target guard passes. The output directory must be private. Start the broker stand-in with introspections.json before replaying requests.")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL (required)")
	copyPath := fs.String("copy", "", "copy.json naming the copy's projects (required)")
	out := fs.String("out", "", "private output directory for personal-token, broker-token, broker-key.pem, daemon-broker-tokens.json and introspections.json (required)")
	lifetime := fs.Duration("lifetime", 24*time.Hour, "lifetime of the broker tokens; must cover every replay window")
	var cfg copyCLIConfig
	fs.StringVar(&cfg.target, "target", "", "guarded copy target: incluster or cloudsql (required)")
	fs.StringVar(&cfg.namespace, "namespace", "", "namespace of the copy's Postgres Service")
	fs.StringVar(&cfg.pgService, "pg-service", copyDefaultPGService, "copy's Postgres Service")
	fs.StringVar(&cfg.serviceRun, "service-run", "", "Postgres Service's dispatch-loadtest/run label, with -lock-run")
	fs.StringVar(&cfg.lockRun, "lock-run", "", "copy lock ConfigMap's run id, with -service-run")
	fs.StringVar(&cfg.instance, "instance", "", "Cloud SQL copy instance name")
	fs.StringVar(&cfg.prodAddress, "prod-address", "", "production IP address the Cloud SQL guard refuses")
	fs.StringVar(&cfg.instancePrefix, "instance-prefix", "", "required Cloud SQL copy instance name prefix")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("mix-credentials takes flags only")
	}
	if *pgFile == "" || *copyPath == "" || *out == "" || *lifetime <= 0 {
		return fmt.Errorf("-pg-file, -copy and -out are required, and -lifetime must be positive")
	}
	var pg string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	target, err := buildCopyTargetFromConfig(cfg, pg)
	if err != nil {
		return err
	}
	rec, _, err := readCopyRecordPath(*copyPath)
	if err != nil {
		return err
	}
	return mintMixCredentials(context.Background(), target, rec, *out, *lifetime)
}

func mintMixCredentials(ctx context.Context, target copyTarget, rec copyRecord, out string, lifetime time.Duration) error {
	if target == nil || lifetime <= 0 || len(rec.ProjectSpans) == 0 {
		return fmt.Errorf("credential mint requires a guarded target, project spans and a positive lifetime")
	}
	database := target.existingStore()
	if database == nil {
		opened, err := store.Open(ctx, target.targetDSN())
		if err != nil {
			return fmt.Errorf("open the credential mint's copy database: %w", err)
		}
		database = opened
		defer opened.Pool.Close()
	}
	if _, err := target.guard(ctx, pgCopyProbe{pool: database.Pool}); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(out)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("credential output directory must be a directory of mode 700")
	}
	var owner string
	if err := database.Pool.QueryRow(ctx, `select email from people order by email limit 1`).Scan(&owner); err != nil {
		return fmt.Errorf("the copy must hold a person to own its replay credentials: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	jkt, err := jwkThumbprint(&key.PublicKey)
	if err != nil {
		return err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	personal, err := newMixOpaqueToken("dsp_")
	if err != nil {
		return err
	}
	ordinary, err := newMixOpaqueToken("loadgen_")
	if err != nil {
		return err
	}
	expires := time.Now().Add(lifetime).Unix()
	introspections := map[string]brokerIntrospection{
		ordinary: {Active: true, Session: "ses_loadgen_replay", Person: owner, ProjectScope: brokerProjectScopePerson,
			ExpiresAt: expires, ClientID: brokerExchangeClientID, Thumbprint: jkt},
	}
	daemons := map[string]string{}
	for _, span := range rec.ProjectSpans {
		if span.Issues <= 0 {
			continue
		}
		token, err := newMixOpaqueToken("loadgen_")
		if err != nil {
			return err
		}
		daemons[span.Project] = token
		introspections[token] = brokerIntrospection{Active: true, Session: brokerLegionDaemonSessionPrefix + span.Project,
			Person: owner, ProjectScope: brokerProjectScopeNamed, Projects: []string{span.Project}, Scope: brokerScopeLegionStatus,
			ExpiresAt: expires, ClientID: brokerExchangeClientID, Thumbprint: jkt}
	}
	files := map[string]string{"personal-token": personal, "broker-token": ordinary,
		"broker-key.pem": string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))}
	for name, value := range map[string]any{"daemon-broker-tokens.json": daemons, "introspections.json": introspections} {
		b, err := json.Marshal(value)
		if err != nil {
			return err
		}
		files[name] = string(b)
	}
	// A failed file write must not leave a usable database token whose plaintext was never saved.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	hash := sha256.Sum256([]byte(personal))
	if _, err := tx.Exec(ctx, `insert into agent_tokens (owner, name, token_hash, prefix, scopes) values ($1, 'loadgen replay', $2, $3, $4)`,
		owner, hash[:], personal[:12], mixPersonalTokenScopes); err != nil {
		return fmt.Errorf("store the copy's personal replay token: %w", err)
	}
	for _, name := range sortedKeys(files) {
		if err := writeTokenFile(filepath.Join(out, name), files[name]); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func newMixOpaqueToken(prefix string) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// jwkThumbprint is RFC 7638's thumbprint of pub, base64url without padding: the cnf.jkt a broker
// token is bound to. It is computed here because loadtest may import no Cipher package.
func jwkThumbprint(pub *ecdsa.PublicKey) (string, error) {
	jwk := jose.JSONWebKey{Key: pub}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}
