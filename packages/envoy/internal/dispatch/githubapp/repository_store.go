package githubapp

import (
	"net/url"
	"strings"
)

// repositoryStore keeps the answers of repository reads (repositoryKey) of a process that serves
// the API, one entry per key, for the process's life: it never evicts an entry to make room, so a
// repository's answer and its validator stay whatever other answers the process reads. Replace and
// Delete are the least-recently-used cache's (bytelru.Cache) less the bound and the order, so
// ConditionalReads' replace and drop rules apply to it unchanged: a 200 with an ETag replaces, a
// 304 replaces only the entry it was sent against, and an answer with no ETag, past the response
// limit or that fails to decode is dropped. ConditionalReads.mu guards it.
type repositoryStore struct {
	entries map[string]repositoryEntry
	bytes   int64
}

type repositoryEntry struct {
	value []byte
	size  int64
}

func newRepositoryStore() *repositoryStore {
	return &repositoryStore{entries: map[string]repositoryEntry{}}
}

func (s *repositoryStore) Get(key string) ([]byte, bool) {
	entry, held := s.entries[key]
	return entry.value, held
}

// Replace keeps value under key, whatever it held, at size (at least value's length, as the
// least-recently-used cache counts an entry).
func (s *repositoryStore) Replace(key string, value []byte, size int64) {
	size = max(size, int64(len(value)))
	s.bytes += size - s.entries[key].size
	s.entries[key] = repositoryEntry{value: value, size: size}
}

func (s *repositoryStore) Delete(key string) {
	if entry, held := s.entries[key]; held {
		s.bytes -= entry.size
		delete(s.entries, key)
	}
}

// Held is the bytes the entries count, each as conditionalEntrySize counts it.
func (s *repositoryStore) Held() int64 { return s.bytes }

// Len is the number of entries.
func (s *repositoryStore) Len() int { return len(s.entries) }

// repositoryKey reports whether key (conditionalKey: scope, Accept and URL) is an installation's
// repository read: a GET of `/repos/{owner}/{repo}`, as Client.Repository, the scoped mint and
// RepositoryAuthorityREST send it, or of `/repositories/{id}`, where GitHub redirects a renamed
// repository's read, with no query. The path may sit under a prefix of the API origin (GitHub
// Enterprise's `/api/v3`) that names no repository itself. The Accept part stays in the key, so a
// raw answer and a JSON answer are two entries, as they are in the least-recently-used cache. A
// key of another scope (a user's access token, the App's JWT, an unscoped token) is not one: its
// answers stay in that cache.
func repositoryKey(key string) bool {
	scope, rest, found := strings.Cut(key, "\x00")
	if !found || !strings.HasPrefix(scope, installationScopePrefix) {
		return false
	}
	_, target, found := strings.Cut(rest, "\x00")
	if !found {
		return false
	}
	u, err := url.Parse(target)
	if err != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	segments := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	n := len(segments)
	var prefix []string
	switch {
	case n >= 3 && segments[n-3] == "repos" && segments[n-2] != "" && segments[n-1] != "":
		prefix = segments[:n-3]
	case n >= 2 && segments[n-2] == "repositories" && allDigits(segments[n-1]):
		prefix = segments[:n-2]
	default:
		return false
	}
	// A prefix that itself names repos or repositories would make the path a deeper resource of a
	// repository (the pulls of an owner named "repos"), not the repository.
	for _, segment := range prefix {
		if segment == "repos" || segment == "repositories" {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
