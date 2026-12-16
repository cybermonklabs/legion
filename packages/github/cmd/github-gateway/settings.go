package main

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/github/gateway"
)

// settings is the command's configuration, read from its environment (load). Each variable is
// documented on the line that reads it.
type settings struct {
	listen, adminListen string
	appID, appSource    string
	appKey              *rsa.PrivateKey
	sealKey             []byte
	databaseURL         string
	bucket              string
	issuers             []string
	audience            string
	delegators          []gateway.Delegator
	apiURL              string
	memoryBytes         int64
}

// load reads and checks every setting, and refuses the first it cannot use, naming its variable and
// quoting no byte of a key.
func load(getenv func(string) string) (settings, error) {
	s := settings{
		// GITHUB_GATEWAY_LISTEN: the address of the API the airlock forwards to.
		listen: withDefault(getenv("GITHUB_GATEWAY_LISTEN"), ":8080"),
		// GITHUB_GATEWAY_ADMIN_LISTEN: the address of /healthz and /metrics.
		adminListen: withDefault(getenv("GITHUB_GATEWAY_ADMIN_LISTEN"), ":9090"),
		// GITHUB_GATEWAY_AUDIENCE: the audience a caller's projected token must carry.
		audience: withDefault(getenv("GITHUB_GATEWAY_AUDIENCE"), "github-gateway"),
		// GITHUB_GATEWAY_GITHUB_API_URL: GitHub's REST API.
		apiURL: withDefault(getenv("GITHUB_GATEWAY_GITHUB_API_URL"), "https://api.github.com"),
	}
	required := func(name string) (string, error) {
		value := strings.TrimSpace(getenv(name))
		if value == "" {
			return "", fmt.Errorf("%s is required", name)
		}
		return value, nil
	}
	var err error
	// GITHUB_GATEWAY_APP_ID: the id of the GitHub App whose installation tokens the gateway holds.
	if s.appID, err = required("GITHUB_GATEWAY_APP_ID"); err != nil {
		return settings{}, err
	}
	// GITHUB_GATEWAY_APP_SOURCE: the broker's stored github-app secret of that App; a delegation
	// cut from another is refused.
	if s.appSource, err = required("GITHUB_GATEWAY_APP_SOURCE"); err != nil {
		return settings{}, err
	}
	// GITHUB_GATEWAY_APP_KEY_FILE: the App's RSA private key, PEM, PKCS #1 or PKCS #8.
	keyFile, err := required("GITHUB_GATEWAY_APP_KEY_FILE")
	if err != nil {
		return settings{}, err
	}
	if s.appKey, err = readAppKey(keyFile); err != nil {
		return settings{}, fmt.Errorf("GITHUB_GATEWAY_APP_KEY_FILE: %w", err)
	}
	// GITHUB_GATEWAY_TOKEN_SEAL_KEY_FILE: 32 raw bytes, the AES-256-GCM key installation tokens are
	// sealed with in the database.
	sealFile, err := required("GITHUB_GATEWAY_TOKEN_SEAL_KEY_FILE")
	if err != nil {
		return settings{}, err
	}
	if s.sealKey, err = os.ReadFile(sealFile); err != nil {
		return settings{}, fmt.Errorf("GITHUB_GATEWAY_TOKEN_SEAL_KEY_FILE: %w", err)
	}
	if len(s.sealKey) != 32 {
		return settings{}, fmt.Errorf("GITHUB_GATEWAY_TOKEN_SEAL_KEY_FILE: %s holds %d bytes, want 32", sealFile, len(s.sealKey))
	}
	// GITHUB_GATEWAY_DATABASE_URL: the gateway's Postgres database.
	if s.databaseURL, err = required("GITHUB_GATEWAY_DATABASE_URL"); err != nil {
		return settings{}, err
	}
	if _, err := pgxpool.ParseConfig(s.databaseURL); err != nil {
		// pgx's error can quote the URL, password and all.
		return settings{}, errors.New("GITHUB_GATEWAY_DATABASE_URL does not parse as a Postgres URL")
	}
	// GITHUB_GATEWAY_BUCKET: the Cloud Storage bucket immutable answers are kept in.
	if s.bucket, err = required("GITHUB_GATEWAY_BUCKET"); err != nil {
		return settings{}, err
	}
	// GITHUB_GATEWAY_OIDC_ISSUERS: the cluster issuers whose projected tokens the gateway takes,
	// separated by white space.
	issuers, err := required("GITHUB_GATEWAY_OIDC_ISSUERS")
	if err != nil {
		return settings{}, err
	}
	for _, issuer := range strings.Fields(issuers) {
		if u, err := url.Parse(issuer); err != nil || u.Scheme != "https" || u.Host == "" {
			return settings{}, fmt.Errorf("GITHUB_GATEWAY_OIDC_ISSUERS: %q is not an https URL", issuer)
		}
		s.issuers = append(s.issuers, issuer)
	}
	// GITHUB_GATEWAY_DELEGATORS: the workloads that may state a delegation, separated by white
	// space, each <namespace>/<serviceaccount>@<issuer URL> of an issuer above.
	delegators, err := required("GITHUB_GATEWAY_DELEGATORS")
	if err != nil {
		return settings{}, err
	}
	for _, entry := range strings.Fields(delegators) {
		workload, issuer, _ := strings.Cut(entry, "@")
		namespace, account, ok := strings.Cut(workload, "/")
		if !ok || namespace == "" || account == "" || strings.Contains(account, "/") || issuer == "" {
			return settings{}, fmt.Errorf("GITHUB_GATEWAY_DELEGATORS: %q is not <namespace>/<serviceaccount>@<issuer URL>", entry)
		}
		if !slices.Contains(s.issuers, issuer) {
			return settings{}, fmt.Errorf("GITHUB_GATEWAY_DELEGATORS: %q names an issuer GITHUB_GATEWAY_OIDC_ISSUERS does not", entry)
		}
		s.delegators = append(s.delegators, gateway.Delegator{Issuer: issuer, Namespace: namespace, ServiceAccount: account})
	}
	if u, err := url.Parse(s.apiURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return settings{}, fmt.Errorf("GITHUB_GATEWAY_GITHUB_API_URL: %q is not an http or https URL", s.apiURL)
	}
	// GITHUB_GATEWAY_MEMORY_BYTES: the memory the validators and the immutable answers are held in,
	// split evenly between the two.
	s.memoryBytes = 512 << 20
	if memory := strings.TrimSpace(getenv("GITHUB_GATEWAY_MEMORY_BYTES")); memory != "" {
		if s.memoryBytes, err = strconv.ParseInt(memory, 10, 64); err != nil || s.memoryBytes <= 0 {
			return settings{}, fmt.Errorf("GITHUB_GATEWAY_MEMORY_BYTES: %q is not a positive number of bytes", memory)
		}
	}
	return s, nil
}

func withDefault(value, otherwise string) string {
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return otherwise
}

// readAppKey reads an RSA private key from a PEM file; an error names the file and what it holds,
// never its bytes.
func readAppKey(path string) (*rsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("%s holds no PEM block", path)
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%s holds an RSA PRIVATE KEY block that does not parse", path)
		}
		return key, nil
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%s holds a PRIVATE KEY block that does not parse", path)
		}
		key, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("%s holds a private key that is not RSA", path)
		}
		return key, nil
	}
	return nil, fmt.Errorf("%s holds a PEM block of type %q, not an RSA private key", path, block.Type)
}
