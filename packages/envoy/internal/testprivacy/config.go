//go:build privacyharness

// Package testprivacy is a recording GitHub peer for the process harness only.
// No production binary imports it. All credentials and trust material belong to
// one run; evidence contains their classes, never their values.
package testprivacy

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type App struct {
	Name          string           `json:"name"`
	ID            int64            `json:"id"`
	Slug          string           `json:"slug"`
	BotID         int64            `json:"bot_id"`
	Installations map[string]int64 `json:"installations"`
}

type Repository struct {
	Name          string `json:"name"`
	ID            int64  `json:"id"`
	DefaultBranch string `json:"default_branch"`
	// BareDir is an existing bare repository. Empty makes a seeded repository.
	BareDir string `json:"bare_dir,omitempty"`
}

type Config struct {
	Root               string       `json:"root"`
	Git                string       `json:"git"`
	Captures           string       `json:"captures"`
	RepositoryCaptures string       `json:"repository_captures"`
	RefCaptures        string       `json:"ref_captures"`
	Mint               MintOptions  `json:"mint"`
	Apps               []App        `json:"apps"`
	Repositories       []Repository `json:"repositories"`
}

// Listeners may be held sockets supplied by the process owner. Nil binds zero;
// neither form releases a reservation before its server starts listening.
type Listeners struct{ API, Git, Proxy, Control net.Listener }

type Installation struct {
	ID        int64     `json:"installation_id"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type release struct {
	Installations map[string]Installation `json:"installations"`
}

type credential struct {
	App      string `json:"app"`
	Owner    string `json:"owner"`
	ReadOnly bool   `json:"read_only"`
	Installation
}

type privateInventory struct {
	Credentials []credential      `json:"credentials"`
	Keys        map[string]string `json:"keys"`
	CAKeyFile   string            `json:"ca_key_file"`
	Minted      []credential      `json:"minted,omitempty"`
}

var loginPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$`)
var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_.-]+$`)
var objectPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func validate(c Config) error {
	if !filepath.IsAbs(c.Root) || !filepath.IsAbs(c.Git) || !filepath.IsAbs(c.Captures) || !filepath.IsAbs(c.RepositoryCaptures) || !filepath.IsAbs(c.RefCaptures) {
		return errors.New("root, git and capture paths must be absolute")
	}
	if err := c.Mint.validate(); err != nil {
		return err
	}
	if len(c.Apps) == 0 || len(c.Repositories) == 0 {
		return errors.New("apps and repositories must be explicit and nonempty")
	}
	apps, ids, slugs := map[string]bool{}, map[int64]bool{}, map[string]bool{}
	for _, a := range c.Apps {
		if !loginPattern.MatchString(a.Name) || !loginPattern.MatchString(a.Slug) || a.ID <= 0 || a.BotID <= 0 || len(a.Installations) == 0 || apps[a.Name] || ids[a.ID] || slugs[a.Slug] {
			return errors.New("invalid or duplicate App configuration")
		}
		apps[a.Name], ids[a.ID], slugs[a.Slug] = true, true, true
		inst := map[int64]bool{}
		for owner, id := range a.Installations {
			if !loginPattern.MatchString(owner) || owner != strings.ToLower(owner) || id <= 0 || inst[id] {
				return errors.New("invalid installation configuration")
			}
			inst[id] = true
		}
	}
	repos := map[string]bool{}
	for _, r := range c.Repositories {
		if !repositoryPattern.MatchString(r.Name) || strings.HasSuffix(r.Name, "/.") || strings.HasSuffix(r.Name, "/..") || r.Name != strings.ToLower(r.Name) || r.ID <= 0 || repos[r.Name] || (r.BareDir != "" && !filepath.IsAbs(r.BareDir)) {
			return errors.New("invalid or duplicate repository configuration")
		}
		repos[r.Name] = true
	}
	return nil
}

func atomicJSON(path string, value any) error {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".privacy-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(append(body, '\n'))
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, path)
}

func readPrivate(path string, into any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return errors.New("private JSON must be a regular owner-only file")
	}
	decoder := json.NewDecoder(io.LimitReader(file, 4<<20))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(into); err != nil {
		return errors.New("invalid private JSON")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return errors.New("private JSON has trailing content")
	}
	return nil
}

func ReadConfig(path string) (Config, error) {
	var c Config
	err := readPrivate(path, &c)
	return c, err
}

// WriteRelease is the fixture token_command implementation, not a synthetic
// daemon outcome. The two arguments are exactly the daemon's owner/read flags.
func WriteRelease(out io.Writer, path, app, owner, readOnly string) error {
	if readOnly != "" && readOnly != "1" {
		return errors.New("invalid read-only flag")
	}
	if owner != "" && !loginPattern.MatchString(owner) {
		return errors.New("invalid installation owner")
	}
	var inventory privateInventory
	if err := readPrivate(path, &inventory); err != nil {
		return err
	}
	answer := release{Installations: map[string]Installation{}}
	for _, c := range inventory.Credentials {
		if c.App == app && c.ReadOnly == (readOnly == "1") && (owner == "" || strings.EqualFold(owner, c.Owner)) {
			if !c.ExpiresAt.After(time.Now()) {
				return errors.New("fixture release expired")
			}
			answer.Installations[c.Owner] = c.Installation
		}
	}
	if len(answer.Installations) == 0 {
		return errors.New("fixture App has no installation on requested owner")
	}
	return json.NewEncoder(out).Encode(answer)
}

func makeInventory(c Config) (privateInventory, error) {
	path := filepath.Join(c.Root, "credentials.json")
	var inventory privateInventory
	if err := readPrivate(path, &inventory); err == nil {
		// A peer restart is the same run. Keep the token command and clients valid.
		for _, a := range c.Apps {
			if inventory.Keys[a.Name] == "" {
				return inventory, errors.New("saved inventory does not match Apps")
			}
		}
		return inventory, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return inventory, err
	}
	inventory.Keys = map[string]string{}
	inventory.CAKeyFile = filepath.Join(c.Root, "ca-key.pem")
	for _, a := range c.Apps {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return inventory, err
		}
		keyPath := filepath.Join(c.Root, a.Name+"-app.pem")
		if err = os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600); err != nil {
			return inventory, err
		}
		inventory.Keys[a.Name] = keyPath
		for owner, id := range a.Installations {
			for _, read := range []bool{false, true} {
				var bytes [24]byte
				if _, err := rand.Read(bytes[:]); err != nil {
					return inventory, err
				}
				inventory.Credentials = append(inventory.Credentials, credential{App: a.Name, Owner: owner, ReadOnly: read, Installation: Installation{ID: id, Token: "ghs_" + hex.EncodeToString(bytes[:]), ExpiresAt: time.Now().UTC().Add(normalTokenLifetime)}})
			}
		}
	}
	if err := atomicJSON(path, inventory); err != nil {
		return inventory, fmt.Errorf("persist private inventory: %w", err)
	}
	return inventory, nil
}
