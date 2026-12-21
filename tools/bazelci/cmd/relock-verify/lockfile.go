package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// What rules_distroless 0.9.4 keeps in MODULE.bazel.lock (its apt/extensions.bzl and
// apt/private/util.bzl): under the lock's `facts`, for the apt extension, `indices` maps each
// index of a snapshot suite to the integrity of the file it downloaded, and `formats` the same key
// to that file's extension (.xz, .gz, .bz2 or none). The key is
// `<dist>/<component>/<architecture>/<Packages|Contents>/<url>[|<url>...]`. Under
// `moduleExtensions`, each package is a deb_import repository whose `urls` are the suite's
// addresses joined to the package's Filename and whose `sha256` is its index's SHA256.
const (
	aptExtension  = "@@rules_distroless+//apt:extensions.bzl%apt"
	debImportRule = "@@rules_distroless+//apt/private:deb_import.bzl%deb_import"
)

type indexFact struct {
	key       string
	dist      string
	component string
	arch      string
	kind      string
	urls      []string
	sha256    string
	ext       string
}

// path is the index's path under its suite's dists/<dist>/, as its InRelease names it.
func (f indexFact) path() string {
	if f.kind == "Packages" {
		return f.component + "/binary-" + f.arch + "/Packages" + f.ext
	}
	return f.component + "/Contents-" + f.arch + f.ext
}

type lockedDeb struct {
	repo   string
	urls   []string
	sha256 string
}

type lockJSON struct {
	Facts            map[string]json.RawMessage            `json:"facts"`
	ModuleExtensions map[string]map[string]json.RawMessage `json:"moduleExtensions"`
}

type aptFacts struct {
	Indices map[string]string `json:"indices"`
	Formats map[string]string `json:"formats"`
}

type extensionEntry struct {
	GeneratedRepoSpecs map[string]struct {
		RepoRuleID string `json:"repoRuleId"`
		Attributes struct {
			URLs   []string `json:"urls"`
			SHA256 string   `json:"sha256"`
		} `json:"attributes"`
	} `json:"generatedRepoSpecs"`
}

// sriSHA256 turns an integrity `sha256-<base64>` into lower-case hex.
func sriSHA256(integrity string) (string, error) {
	encoded, ok := strings.CutPrefix(integrity, "sha256-")
	if !ok {
		return "", fmt.Errorf("the integrity %q is no sha256 integrity", integrity)
	}
	sum, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(sum) != 32 {
		return "", fmt.Errorf("the integrity %q is no sha256 integrity", integrity)
	}
	return hex.EncodeToString(sum), nil
}

// readLock reads the apt extension's index facts and packages out of MODULE.bazel.lock.
func readLock(data []byte) ([]indexFact, []lockedDeb, error) {
	var lock lockJSON
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, nil, fmt.Errorf("%s is no JSON lock: %v", mainLock, err)
	}
	var facts []indexFact
	if raw, ok := lock.Facts[aptExtension]; ok {
		var apt aptFacts
		if err := json.Unmarshal(raw, &apt); err != nil {
			return nil, nil, fmt.Errorf("%s's facts of %s: %v", mainLock, aptExtension, err)
		}
		for key, integrity := range apt.Indices {
			parts := strings.SplitN(key, "/", 5)
			if len(parts) != 5 || (parts[3] != "Packages" && parts[3] != "Contents") {
				return nil, nil, fmt.Errorf("%s holds the index fact %q, which is not <dist>/<component>/<architecture>/<Packages|Contents>/<urls>", mainLock, key)
			}
			sum, err := sriSHA256(integrity)
			if err != nil {
				return nil, nil, fmt.Errorf("%s's index fact %s: %v", mainLock, key, err)
			}
			ext, ok := apt.Formats[key]
			if !ok || (ext != ".xz" && ext != ".gz" && ext != ".bz2" && ext != "") {
				return nil, nil, fmt.Errorf("%s keeps no format of the index %s, or one that is not .xz, .gz, .bz2 or none: %q", mainLock, key, ext)
			}
			facts = append(facts, indexFact{
				key: key, dist: parts[0], component: parts[1], arch: parts[2], kind: parts[3],
				urls: strings.Split(parts[4], "|"), sha256: sum, ext: ext,
			})
		}
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].key < facts[j].key })
	var debs []lockedDeb
	if raw, ok := lock.ModuleExtensions[aptExtension]; ok {
		for _, part := range raw {
			var ext extensionEntry
			if err := json.Unmarshal(part, &ext); err != nil {
				return nil, nil, fmt.Errorf("%s's repositories of %s: %v", mainLock, aptExtension, err)
			}
			for name, spec := range ext.GeneratedRepoSpecs {
				if spec.RepoRuleID != debImportRule {
					continue
				}
				debs = append(debs, lockedDeb{repo: name, urls: spec.Attributes.URLs, sha256: spec.Attributes.SHA256})
			}
		}
	}
	sort.Slice(debs, func(i, j int) bool { return debs[i].repo < debs[j].repo })
	return facts, debs, nil
}
