// Package githubevent reads the repository a GitHub event itself names from its stored envelope,
// by the exact keys the session's plugin reads, and holds the one reader of a frame's top-level
// fields under that read. The edge listener's relay, fan-out and catch-up decide a GitHub event by
// this one read: a subject writes a dot in a name as an underscore
// (contracts.SanitizeSubjectSegment), so acme/a.b and acme/a_b publish on one subject, and only
// the event's own repository tells them apart.
package githubevent

import "strings"

// Repository is the owner and name of the repository a GitHub event names, data being its
// stored envelope: the payload's repo, which every GitHub event carries (contracts' githubPayload,
// and the CI settlement's summary), and false for an event that names none, whose envelope or
// payload is no JSON object encoding/json reads (IsJSON, json.Valid: text JSON.parse refuses
// too, which the plugin shows raw, or a document nested deeper than 10,000), or whose repo is no
// owner/name. The payload and its repo are each read by their exact keys, as the plugin reads the
// event it shows the session (ExactPayload, ExactString), and an event that names either
// under more than one key, or under a key that differs from its name only in case, is
// ErrAmbiguousKey: encoding/json, which read both before, takes the last key of any case, so
// a later "Payload" or "Repo" key passed an event under a repository of the session's projects
// that the session then read as another repository's. An envelope or payload with a top-level
// "__proto__" key is ErrPrototypeKey.
func Repository(data []byte) (owner, name string, named bool, err error) {
	if !IsJSON(data) {
		return "", "", false, nil
	}
	payload, named, err := ExactPayload(data)
	if err != nil || !named {
		return "", "", false, err
	}
	repo, named, err := ExactString(payload, "repo")
	if err != nil || !named {
		return "", "", false, err
	}
	owner, name, found := strings.Cut(repo, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false, nil
	}
	return owner, name, true, nil
}

// Named reports whether one of repositories, each owner/name as Dispatch answers it,
// is owner/name itself, owner and name each compared ignoring case and nothing else: Dispatch
// answers a repository lower-cased (canonicalRepo) while the event keeps GitHub's own case, and
// GitHub's names are case-insensitive, so Acme/Pub's events are acme/pub's; acme/a_b's are not
// acme/a.b's.
func Named(repositories []string, owner, name string) bool {
	for _, repository := range repositories {
		answerOwner, answerName, _ := strings.Cut(repository, "/")
		if strings.EqualFold(answerOwner, owner) && strings.EqualFold(answerName, name) {
			return true
		}
	}
	return false
}
