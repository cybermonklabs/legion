// Package githubevent reads the repository a GitHub event itself names from its stored envelope,
// by the exact keys the session's plugin reads, and holds the one reader of a frame's top-level
// fields under that read. The edge listener's relay, catch-up and fan-out decide a GitHub event by
// this one read, and by one compare of the repository it names with a project's repositories
// (NamedOne): a subject writes a dot in a name as an underscore (contracts.SanitizeSubjectSegment),
// so acme/a.b and acme/a_b publish on one subject, and only the event's own repository tells them
// apart.
package githubevent

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Repository is the owner and name of the repository a GitHub event on subject names, data being
// its stored envelope, and false for an event that names none, whose envelope or payload is no
// JSON object encoding/json reads (IsJSON, json.Valid: text JSON.parse refuses too, which the
// plugin shows raw, or a document nested deeper than 10,000), or whose repository is no
// owner/name. An event under the CI kind (contracts.IsGithubCIKindSubject) names it in GitHub's
// own payload (ciRepository), and only when the subject's repository tokens are that repository's
// as contracts.SanitizeSubjectSegment writes them; every other GitHub event names it in its
// payload's repo (contracts' githubPayload, and the CI settlement's summary). The payload and
// each field are read by their exact keys, as the plugin reads the event it shows the session
// (ExactPayload, ExactString), and an event that names one under more than one key, or under a
// key that differs from its name only in case, is ErrAmbiguousKey: encoding/json takes the last
// key of any case, so a later "Payload" or "Repo" key would admit an event under a repository of
// the session's projects that the session reads as another repository's. An envelope or payload
// with a top-level "__proto__" key is ErrPrototypeKey.
func Repository(subject string, data []byte) (owner, name string, named bool, err error) {
	if !IsJSON(data) {
		return "", "", false, nil
	}
	payload, named, err := ExactPayload(data)
	if err != nil || !named {
		return "", "", false, err
	}
	var repo string
	ci := contracts.IsGithubCIKindSubject(subject)
	if ci {
		repo, named, err = ciRepository(payload)
	} else {
		repo, named, err = ExactString(payload, "repo")
	}
	if err != nil || !named {
		return "", "", false, err
	}
	owner, name, found := strings.Cut(repo, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false, nil
	}
	if ci {
		subjectOwner, subjectRepo, ok := SubjectRepository(subject)
		if !ok || !strings.EqualFold(subjectOwner, contracts.SanitizeSubjectSegment(owner)) ||
			!strings.EqualFold(subjectRepo, contracts.SanitizeSubjectSegment(name)) {
			return "", "", false, nil
		}
	}
	return owner, name, true, nil
}

// ciRepository is the repository a CI event's payload names: GitHub's raw repository object, by
// its full_name or its owner's login and its name, or the oversize marker's repository string
// beside its body_omitted. A CI payload carries no normalized repo, and a repo field does not stand
// for either form.
func ciRepository(payload []byte) (string, bool, error) {
	repository, found, err := exactJSONField(payload, "repository")
	if err != nil || !found {
		return "", false, err
	}
	var markerRepo string
	if err := json.Unmarshal(repository, &markerRepo); err == nil && markerRepo != "" {
		_, marker, err := ExactString(payload, "body_omitted")
		return markerRepo, marker, err
	}
	fullName, found, err := ExactString(repository, "full_name")
	if err != nil || found {
		return fullName, found, err
	}
	holder, found, err := exactJSONField(repository, "owner")
	if err != nil || !found {
		return "", false, err
	}
	owner, found, err := ExactString(holder, "login")
	if err != nil || !found {
		return "", false, err
	}
	name, found, err := ExactString(repository, "name")
	if err != nil || !found {
		return "", false, err
	}
	return owner + "/" + name, true, nil
}

// SubjectRepository is the owner and name a GitHub subject or topic names, its third and fourth
// tokens, or for a merge-state copy, whose third and fourth tokens are _, the owner and name tokens
// after its session (native.ParseMergeStateSubject); and false for one that names no single
// repository: fewer tokens, a wildcard or an empty token in either place, or _ in both of a subject
// that is no merge-state copy.
func SubjectRepository(subject string) (owner, name string, ok bool) {
	if owner, name, _, _, ok := native.ParseMergeStateSubject(subject); ok {
		return owner, name, true
	}
	rest, found := strings.CutPrefix(subject, contracts.GithubTopicPrefix)
	if !found {
		return "", "", false
	}
	tokens := strings.SplitN(rest, ".", 3)
	if len(tokens) < 2 || !isRepositoryToken(tokens[0]) || !isRepositoryToken(tokens[1]) || (tokens[0] == "_" && tokens[1] == "_") {
		return "", "", false
	}
	return tokens[0], tokens[1], true
}

// isRepositoryToken reports whether token names one owner or one name: neither empty nor a
// wildcard.
func isRepositoryToken(token string) bool {
	return token != "" && token != "*" && token != ">"
}

// Named reports whether one of repositories, each owner/name as Dispatch answers it, is owner/name
// itself (NamedOne).
func Named(repositories []string, owner, name string) bool {
	for _, repository := range repositories {
		answerOwner, answerName, _ := strings.Cut(repository, "/")
		if NamedOne(answerOwner, answerName, owner, name) {
			return true
		}
	}
	return false
}

// NamedOne reports whether the repository answerOwner/answerName, as a project's answer names it,
// is owner/name itself, owner and name each compared ignoring case and nothing else: the one
// compare by which the edge relay, catch-up and fan-out decide a GitHub event's repository.
// Dispatch answers a repository lower-cased (canonicalRepo) while the event keeps GitHub's own
// case, and GitHub's names are case-insensitive, so Acme/Pub's events are acme/pub's; acme/a_b's
// are not acme/a.b's.
func NamedOne(answerOwner, answerName, owner, name string) bool {
	return strings.EqualFold(answerOwner, owner) && strings.EqualFold(answerName, name)
}
