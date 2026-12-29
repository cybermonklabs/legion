package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubappjwt"
)

type AppConfig struct {
	ID          int64    `json:"id,omitempty"`
	Slug        string   `json:"slug,omitempty"`
	Name        string   `json:"name,omitempty"`
	HTMLURL     string   `json:"htmlUrl,omitempty"`
	ClientID    string   `json:"clientId"`
	PEM         string   `json:"pem,omitempty"`
	OwnerLogin  string   `json:"ownerLogin,omitempty"`
	Permissions AppPerms `json:"permissions,omitempty"`
}

type AppPerms struct {
	Issues       string `json:"issues,omitempty"`
	PullRequests string `json:"pull_requests,omitempty"`
	Contents     string `json:"contents,omitempty"`
	Metadata     string `json:"metadata,omitempty"`
	Actions      string `json:"actions,omitempty"`
	Statuses     string `json:"statuses,omitempty"`
}

func ReadApp(path string) (*AppConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var cfg AppConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.ClientID == "" {
		return nil, fmt.Errorf("%s missing required field clientId", path)
	}
	return &cfg, nil
}

func LoadAppFromEnv(getenv func(string) string) (*AppConfig, error) {
	clientID := getenv("DISPATCH_APP_CLIENT_ID")
	if clientID == "" {
		return nil, nil
	}

	pem := ""
	if value := getenv("DISPATCH_APP_PEM_B64"); value != "" {
		var err error
		if pem, err = AppKey("DISPATCH_APP_PEM_B64", value); err != nil {
			return nil, err
		}
	}
	var appID int64
	if raw := getenv("DISPATCH_APP_ID"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("DISPATCH_APP_ID: %w", err)
		}
		appID = n
	}
	return &AppConfig{
		ID:       appID,
		Slug:     getenv("DISPATCH_APP_SLUG"),
		Name:     getenv("DISPATCH_APP_NAME"),
		ClientID: clientID,
		PEM:      pem,
	}, nil
}

func AppKey(variable, value string) (string, error) {
	form, pem := "plain PEM", value
	if !strings.Contains(value, "-----BEGIN") {
		decoded, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return "", fmt.Errorf("%s: %w", variable, err)
		}
		form, pem = "base64 of a PEM", string(decoded)
	}
	if _, err := githubappjwt.ParseKey(pem); err != nil {
		return "", fmt.Errorf("%s: %s: %w", variable, form, err)
	}
	return pem, nil
}
