package main

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ulikunitz/xz"
)

var fingerprintFile = regexp.MustCompile(`^([0-9A-F]{40})\.asc$`)

// loadKeyring reads a key directory: each file is one armored public key named <fingerprint>.asc,
// the fingerprint in upper-case hex, and the key it holds has that fingerprint.
func loadKeyring(root, dir string) (openpgp.EntityList, error) {
	files, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return nil, fmt.Errorf("reading the key directory %s: %w", dir, err)
	}
	var keyring openpgp.EntityList
	for _, file := range files {
		m := fingerprintFile.FindStringSubmatch(file.Name())
		if m == nil || !file.Type().IsRegular() {
			return nil, fmt.Errorf("%s/%s is not a regular file <fingerprint>.asc, the fingerprint in 40 upper-case hex digits", dir, file.Name())
		}
		data, err := os.ReadFile(filepath.Join(root, dir, file.Name()))
		if err != nil {
			return nil, err
		}
		entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("%s/%s holds no armored public key: %v", dir, file.Name(), err)
		}
		if len(entities) != 1 {
			return nil, fmt.Errorf("%s/%s holds %d keys, not one", dir, file.Name(), len(entities))
		}
		if got := fmt.Sprintf("%X", entities[0].PrimaryKey.Fingerprint); got != m[1] {
			return nil, fmt.Errorf("%s/%s holds the key %s, not the one its name pins", dir, file.Name(), got)
		}
		keyring = append(keyring, entities[0])
	}
	if len(keyring) == 0 {
		return nil, fmt.Errorf("the key directory %s holds no key", dir)
	}
	return keyring, nil
}

// release is what a verified InRelease says: the SHA256 of each file it lists.
type release struct {
	where  string
	sha256 map[string]string
}

// verifyRelease checks that data, a suite's InRelease, is one clearsigned message signed by a key
// of keyring, written for dist, and reads its SHA256 lines from the signed text alone.
func verifyRelease(data []byte, keyring openpgp.EntityList, keyDir, where, dist string) (*release, error) {
	if !bytes.HasPrefix(data, []byte("-----BEGIN PGP SIGNED MESSAGE-----")) {
		return nil, fmt.Errorf("the InRelease of %s is no clearsigned message from its first byte", where)
	}
	block, rest := clearsign.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("the InRelease of %s is no clearsigned message", where)
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("the InRelease of %s holds text after its signature", where)
	}
	if _, err := block.VerifySignature(keyring, nil); err != nil {
		return nil, fmt.Errorf("the InRelease of %s is not signed by a key of %s: %v", where, keyDir, err)
	}
	fields, err := releaseFields(block.Plaintext)
	if err != nil {
		return nil, fmt.Errorf("the InRelease of %s: %v", where, err)
	}
	if fields["Codename"] != dist && fields["Suite"] != dist {
		return nil, fmt.Errorf("the InRelease of %s is for the suite %q, codename %q, not %s", where, fields["Suite"], fields["Codename"], dist)
	}
	r := &release{where: where, sha256: map[string]string{}}
	for _, line := range strings.Split(fields["SHA256"], "\n") {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		if len(words) != 3 || !sha256Pattern.MatchString(words[0]) {
			return nil, fmt.Errorf("the InRelease of %s holds the SHA256 line %q, not <sha256> <size> <path>", where, line)
		}
		if old, ok := r.sha256[words[2]]; ok && old != words[0] {
			return nil, fmt.Errorf("the InRelease of %s gives %s two SHA256 values", where, words[2])
		}
		r.sha256[words[2]] = words[0]
	}
	return r, nil
}

// releaseFields reads a Release file's one stanza: each field's value, a multi-line one with its
// continuation lines joined by newlines.
func releaseFields(text []byte) (map[string]string, error) {
	fields := map[string]string{}
	last := ""
	scanner := bufio.NewScanner(bytes.NewReader(text))
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last == "" {
				return nil, fmt.Errorf("a continuation line opens the release text")
			}
			fields[last] += "\n" + strings.TrimSpace(line)
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("the release text holds the line %q, which is no field", line)
		}
		if _, ok := fields[name]; ok {
			return nil, fmt.Errorf("the release text gives the field %s twice", name)
		}
		last = name
		fields[name] = strings.TrimSpace(value)
	}
	return fields, scanner.Err()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// stanza is one package of a Packages index.
type stanza struct {
	pkg      string
	version  string
	arch     string
	filename string
	sha256   string
}

// fetchIndex downloads a suite's Packages index with the extension ext, checks its bytes against
// the SHA256 line of the verified release, and reads its packages.
func fetchIndex(fetch func(string) ([]byte, error), uri, dist, component, arch, ext string, rel *release) ([]stanza, error) {
	path := component + "/binary-" + arch + "/Packages" + ext
	signed, ok := rel.sha256[path]
	if !ok {
		return nil, fmt.Errorf("the verified InRelease of %s lists no %s", rel.where, path)
	}
	url := uri + "/dists/" + dist + "/" + path
	data, err := fetch(url)
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", url, err)
	}
	if got := sha256Hex(data); got != signed {
		return nil, fmt.Errorf("%s has the SHA-256 %s, and the verified InRelease of %s gives %s", url, got, rel.where, signed)
	}
	plain, err := decompress(data, ext)
	if err != nil {
		return nil, fmt.Errorf("decompressing %s: %w", url, err)
	}
	if signedPlain, ok := rel.sha256[component+"/binary-"+arch+"/Packages"]; ok && ext != "" && sha256Hex(plain) != signedPlain {
		return nil, fmt.Errorf("%s decompresses to bytes whose SHA-256 is not the one the verified InRelease of %s gives for the plain index", url, rel.where)
	}
	return parsePackages(plain, url)
}

func decompress(data []byte, ext string) ([]byte, error) {
	var r io.Reader
	switch ext {
	case "":
		return data, nil
	case ".xz":
		xr, err := xz.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		r = xr
	case ".gz":
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer gr.Close()
		r = gr
	case ".bz2":
		r = bzip2.NewReader(bytes.NewReader(data))
	default:
		return nil, fmt.Errorf("no reader for the extension %q", ext)
	}
	return io.ReadAll(r)
}

// parsePackages reads the fields this command uses out of each stanza of a Packages index.
func parsePackages(data []byte, where string) ([]stanza, error) {
	var stanzas []stanza
	for _, block := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		var s stanza
		for _, line := range strings.Split(block, "\n") {
			if line == "" || line[0] == ' ' || line[0] == '\t' {
				continue
			}
			name, value, ok := strings.Cut(line, ":")
			if !ok {
				return nil, fmt.Errorf("%s holds the line %q, which is no field", where, line)
			}
			value = strings.TrimSpace(value)
			switch name {
			case "Package":
				s.pkg = value
			case "Version":
				s.version = value
			case "Architecture":
				s.arch = value
			case "Filename":
				s.filename = value
			case "SHA256":
				s.sha256 = value
			}
		}
		if s.pkg == "" || s.version == "" || s.arch == "" || s.filename == "" || !sha256Pattern.MatchString(s.sha256) {
			return nil, fmt.Errorf("%s holds a stanza without its Package, Version, Architecture, Filename and SHA256: %q", where, firstLine(block))
		}
		stanzas = append(stanzas, s)
	}
	return stanzas, nil
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

// byFilename maps each Filename of the stanzas to its SHA-256, refusing one file given two.
func byFilename(stanzas []stanza, where string, into map[string]string) error {
	for _, s := range stanzas {
		if old, ok := into[s.filename]; ok && old != s.sha256 {
			return fmt.Errorf("%s gives %s two SHA-256 values", where, s.filename)
		}
		into[s.filename] = s.sha256
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
