package main

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// A PGDG row is an http_archive of type deb whose version lives only in its URL's file name, so a
// row is moved by its URL and sha256. PGDG keeps no dated snapshot: the main suite lists recent
// builds and the archive suite every build, so a row's URL is always the archive's file, which
// outlives the build's removal from the main pool.
//
// A row's bound kind, its value read from the committed row, decides how far `next` moves it:
//
//   - major: builds of the committed upstream major (postgresql-18 stays on 18);
//   - upstream: builds of the committed upstream version, Debian and PGDG rebuilds alone;
//   - newest: the newest build.
//
// `next` moves a row to the newest build within its bound, among the builds newer than the
// committed one and no newer than the main suite's newest within the bound, that the archive
// lists with the SHA-256 the main suite gives it, where the main suite still lists it. A row
// whose main suite holds no build within its bound, or whose candidates the archive does not list
// yet, stays as committed.

// debFile is a pool file's name: <package>_<version without epoch>_<architecture>.deb.
var (
	debFile  = regexp.MustCompile(`^([a-z0-9][a-z0-9.+-]*)_([0-9][A-Za-z0-9.+~-]*)_([a-z0-9]+)\.deb$`)
	poolPath = regexp.MustCompile(`^pool/([A-Za-z0-9][A-Za-z0-9.+_-]*/)+[^/]+$`)
)

// checkPoolFile refuses a Filename that is not a pool file of its own package, version and
// architecture: the form release-push.sh relock-tree holds a moved row's URL to.
func checkPoolFile(s stanza, where string) error {
	m := debFile.FindStringSubmatch(s.filename[strings.LastIndexByte(s.filename, '/')+1:])
	version := s.version
	if colon := strings.IndexByte(version, ':'); colon >= 0 {
		version = version[colon+1:]
	}
	if !poolPath.MatchString(s.filename) || m == nil || m[1] != s.pkg || m[2] != version || m[3] != s.arch {
		return fmt.Errorf("%s lists %s %s for %s at %q, which is not a pool file <package>_<version>_<architecture>.deb of it", where, s.pkg, s.version, s.arch, s.filename)
	}
	return nil
}

type buildKey struct{ pkg, version, arch string }

// suiteIndex is one verified suite's packages.
type suiteIndex struct {
	where     string
	byFile    map[string]stanza
	byBuild   map[buildKey]stanza
	byPackage map[string][]stanza
	suite     suite
}

func newSuiteIndex(s suite, stanzas []stanza, where string) (*suiteIndex, error) {
	idx := &suiteIndex{where: where, suite: s, byFile: map[string]stanza{}, byBuild: map[buildKey]stanza{}, byPackage: map[string][]stanza{}}
	for _, st := range stanzas {
		if old, ok := idx.byFile[st.filename]; ok && old.sha256 != st.sha256 {
			return nil, fmt.Errorf("%s gives %s two SHA-256 values", where, st.filename)
		}
		idx.byFile[st.filename] = st
		key := buildKey{st.pkg, st.version, st.arch}
		if old, ok := idx.byBuild[key]; ok && (old.sha256 != st.sha256 || old.filename != st.filename) {
			return nil, fmt.Errorf("%s lists %s %s for %s twice, as %s and %s", where, st.pkg, st.version, st.arch, old.filename, st.filename)
		}
		if _, ok := idx.byBuild[key]; !ok {
			idx.byPackage[st.pkg+" "+st.arch] = append(idx.byPackage[st.pkg+" "+st.arch], st)
		}
		idx.byBuild[key] = st
	}
	return idx, nil
}

// verifiedSuite fetches and verifies a suite's InRelease with keyring, then its Packages index,
// the first of .xz, .gz, .bz2 and the plain file that the InRelease lists.
func verifiedSuite(d deps, s suite, keyring keyringRef) (*suiteIndex, error) {
	where := s.URI + " " + s.Dist
	data, err := d.fetch(s.URI + "/dists/" + s.Dist + "/InRelease")
	if err != nil {
		return nil, fmt.Errorf("fetching the InRelease of %s: %w", where, err)
	}
	rel, err := verifyRelease(data, keyring.keys, keyring.dir, where, s.Dist)
	if err != nil {
		return nil, err
	}
	for _, ext := range []string{".xz", ".gz", ".bz2", ""} {
		if _, ok := rel.sha256[s.Component+"/binary-"+s.Architecture+"/Packages"+ext]; !ok {
			continue
		}
		stanzas, err := fetchIndex(d.fetch, s.URI, s.Dist, s.Component, s.Architecture, ext, rel)
		if err != nil {
			return nil, err
		}
		return newSuiteIndex(s, stanzas, "the index of "+where)
	}
	return nil, fmt.Errorf("the verified InRelease of %s lists no Packages index of %s/binary-%s", where, s.Component, s.Architecture)
}

// withinBound reports whether candidate is within the bound of kind around committed.
func withinBound(kind, committed, candidate string) bool {
	c, v := parseVersion(committed), parseVersion(candidate)
	switch kind {
	case "major":
		return c.epoch == v.epoch && c.major() == v.major()
	case "upstream":
		return c.epoch == v.epoch && c.upstream == v.upstream
	default:
		return true
	}
}

// pgdgRows checks each committed row an entry names against the verified archive index and, under
// `next`, finds each row's move. The moves come back sorted by row name.
func pgdgRows(d deps, e *entry, rowsText string, move bool) ([]rowMove, error) {
	spec := e.Rows
	keys, err := loadKeyring(d.root, spec.Key)
	if err != nil {
		return nil, err
	}
	ref := keyringRef{keys: keys, dir: spec.Key}
	names := spec.rowNames()
	committed, err := readRows(rowsText, spec.File, names)
	if err != nil {
		return nil, err
	}
	archive, err := verifiedSuite(d, spec.Archive, ref)
	if err != nil {
		return nil, err
	}
	var main *suiteIndex
	if move {
		if main, err = verifiedSuite(d, spec.Main, ref); err != nil {
			return nil, err
		}
	}
	var moves []rowMove
	for _, name := range names {
		r := committed[name]
		file, ok := strings.CutPrefix(r.url, spec.Archive.URI+"/")
		if !ok {
			return nil, fmt.Errorf("%s's row %s has the URL %s, which is not under the archive suite's address %s/", spec.File, name, r.url, spec.Archive.URI)
		}
		held, ok := archive.byFile[file]
		if !ok {
			return nil, fmt.Errorf("%s's row %s names %s, which %s does not list", spec.File, name, file, archive.where)
		}
		if held.sha256 != r.sha256 {
			return nil, fmt.Errorf("%s's row %s has the sha256 %s, and %s gives %s %s", spec.File, name, r.sha256, archive.where, file, held.sha256)
		}
		if err := checkPoolFile(held, archive.where); err != nil {
			return nil, err
		}
		if !move {
			continue
		}
		to, ok, err := rowMoveFor(spec.Rows[name], held, main, archive)
		if err != nil {
			return nil, fmt.Errorf("%s's row %s: %w", spec.File, name, err)
		}
		if ok {
			moves = append(moves, rowMove{Name: name, URL: spec.Archive.URI + "/" + to.filename, SHA256: to.sha256})
		}
	}
	return moves, nil
}

// rowMoveFor is the archive build a row moves to from the committed build held, if any.
func rowMoveFor(kind string, held stanza, main, archive *suiteIndex) (stanza, bool, error) {
	upper := ""
	for _, st := range main.byPackage[held.pkg+" "+held.arch] {
		if withinBound(kind, held.version, st.version) && (upper == "" || compareVersions(st.version, upper) > 0) {
			upper = st.version
		}
	}
	if upper == "" {
		return stanza{}, false, nil
	}
	var candidates []stanza
	for _, st := range archive.byPackage[held.pkg+" "+held.arch] {
		if !withinBound(kind, held.version, st.version) || compareVersions(st.version, held.version) <= 0 || compareVersions(st.version, upper) > 0 {
			continue
		}
		if listed, ok := main.byBuild[buildKey{st.pkg, st.version, st.arch}]; ok && listed.sha256 != st.sha256 {
			continue
		}
		candidates = append(candidates, st)
	}
	if len(candidates) == 0 {
		return stanza{}, false, nil
	}
	sort.Slice(candidates, func(i, j int) bool { return compareVersions(candidates[i].version, candidates[j].version) > 0 })
	if err := checkPoolFile(candidates[0], archive.where); err != nil {
		return stanza{}, false, err
	}
	return candidates[0], true, nil
}

type keyringRef struct {
	keys openpgp.EntityList
	dir  string
}
