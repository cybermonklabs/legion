package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/githubappjwt"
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

func LoadAppFromEnv(getenv func(string) string, appID int64) (*AppConfig, error) {
	pem := getenv("DISPATCH_APP_PEM_B64")
	if pem != "" {
		form := "plain PEM"
		if !strings.Contains(pem, "-----BEGIN") {
			decoded, err := base64.StdEncoding.DecodeString(pem)
			if err != nil {
				return nil, fmt.Errorf("DISPATCH_APP_PEM_B64: %w", err)
			}
			form, pem = "base64 of a PEM", string(decoded)
		}
		if _, err := githubappjwt.ParseKey(pem); err != nil {
			return nil, fmt.Errorf("DISPATCH_APP_PEM_B64: %s: %w", form, err)
		}
	}
	return &AppConfig{
		ID:       appID,
		Slug:     getenv("DISPATCH_APP_SLUG"),
		Name:     getenv("DISPATCH_APP_NAME"),
		ClientID: getenv("DISPATCH_APP_CLIENT_ID"),
		PEM:      pem,
	}, nil
}
