// Package explore is the schedule explorer of GitHub reads: a fake GitHub whose answers the test
// holds and releases one at a time, a virtual clock, seeded random schedules of reads and GitHub
// events, a model of main's conditional-read cache written from main's source lines, and the
// checks that compare a run of the code under test with the model's run of the same schedule.
//
// It imports no package of Dispatch, so the model shares no code with what it checks: a test builds
// the clients under test from the Transport a Harness gives it (RunSystem).
package explore

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Base is the API origin of the fake GitHub. It has no path, as api.github.com has none.
const Base = "http://github.explore"

// ResponseLimit is main's responseLimit (githubapp/client.go:71): the largest body a read keeps.
const ResponseLimit = 1 << 20

// BodyLength is the length of every repository and filler body the fake answers, so each kept
// answer's encoded size falls in one allocation size class and the cache's bound counts entries.
const BodyLength = 1580

const (
	// AcceptJSON is the Accept every read sends unless it names another (githubapp/rest.go:892-895).
	AcceptJSON = "application/vnd.github+json"
	// AcceptRaw is a second media type of the same URL, which main's cache keys apart.
	AcceptRaw = "application/vnd.github.raw+json"
)

// RepoConfig is a repository of the fake at the start of a schedule.
type RepoConfig struct {
	ID            int64
	Owner, Name   string
	DefaultBranch string
}

// FillerConfig is a pull listing (`/repos/{owner}/{name}/pulls?state=open`) the fake serves: an
// answer that is no repository read and competes for the least-recently-used cache's room.
type FillerConfig struct {
	Owner, Name string
}

// Path is the filler's API path.
func (f FillerConfig) Path() string { return "/repos/" + f.Owner + "/" + f.Name + "/pulls?state=open" }

type repo struct {
	RepoConfig
	fork        bool
	version     int
	hdr         int
	weak        bool
	formerNames []string
}

type filler struct {
	FillerConfig
	version int
}

// GitHub is the fake's state: what it answers a request at the moment the test releases it.
type GitHub struct {
	repos    []*repo
	fillers  []*filler
	untagged bool
	oversize bool
	outage   int
}

// NewGitHub is the fake at the start of a schedule of cfg.
func NewGitHub(cfg Config) *GitHub {
	g := &GitHub{}
	for _, r := range cfg.Repos {
		g.repos = append(g.repos, &repo{RepoConfig: r})
	}
	for _, f := range cfg.Fillers {
		g.fillers = append(g.fillers, &filler{FillerConfig: f})
	}
	return g
}

// Apply changes the fake's state by one GitHub event. An event of another kind, or naming a
// repository or filler the fake does not have, changes nothing.
func (g *GitHub) Apply(e Event) {
	switch e.Kind {
	case Untagged:
		g.untagged = !g.untagged
		return
	case Oversize:
		g.oversize = !g.oversize
		return
	case Outage:
		g.outage += e.K
		return
	case FillerBump:
		if e.Repo >= 0 && e.Repo < len(g.fillers) {
			g.fillers[e.Repo].version++
		}
		return
	}
	if e.Repo < 0 || e.Repo >= len(g.repos) {
		return
	}
	r := g.repos[e.Repo]
	switch e.Kind {
	case Bump:
		r.version++
	case Header:
		r.hdr++
	case FlipWeak:
		r.weak = !r.weak
	case SetDefault:
		r.DefaultBranch = e.Name
		r.version++
	case Fork:
		r.fork = !r.fork
		r.version++
	case Rename:
		owner, name, found := strings.Cut(e.Name, "/")
		if !found || owner == "" || name == "" {
			return
		}
		r.formerNames = append(r.formerNames, r.Owner+"/"+r.Name)
		r.Owner, r.Name = owner, name
		r.version++
	}
}

// FullName is repository i's name now.
func (g *GitHub) FullName(i int) string {
	if i < 0 || i >= len(g.repos) {
		return ""
	}
	return g.repos[i].Owner + "/" + g.repos[i].Name
}

// FormerName is a name repository i had, which now redirects, or "".
func (g *GitHub) FormerName(i int) string {
	if i < 0 || i >= len(g.repos) || len(g.repos[i].formerNames) == 0 {
		return ""
	}
	return g.repos[i].formerNames[0]
}

// ETag is the ETag GitHub answers now for the read of repository i by name.
func (g *GitHub) ETag(i int) string {
	if i < 0 || i >= len(g.repos) {
		return ""
	}
	r := g.repos[i]
	opaque := fmt.Sprintf("v%d", r.version)
	if g.oversize {
		opaque += "big"
	}
	return tag(opaque, r.weak)
}

// Answer is what GitHub answers a request it computes now: the status on the wire, its headers and
// its body. The validator is the If-None-Match the client sent with the request, when it sent it.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// Answer computes GitHub's answer to a GET of target (an absolute URL under Base) with accept and
// validator from the fake's state now. It counts down an outage.
func (g *GitHub) Answer(target, accept, validator string) Answer {
	if g.outage > 0 {
		g.outage--
		header := http.Header{}
		header.Set("Content-Type", "text/plain")
		return Answer{Status: http.StatusBadGateway, Header: header, Body: []byte("outage")}
	}
	u, err := url.Parse(target)
	if err != nil {
		return notFound()
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	switch {
	case len(parts) == 3 && parts[0] == "repos" && u.RawQuery == "":
		full := parts[1] + "/" + parts[2]
		for _, r := range g.repos {
			if strings.EqualFold(r.Owner+"/"+r.Name, full) {
				return g.represent(fmt.Sprintf("v%d", r.version), r.weak, r.hdr, r.body(), accept, validator)
			}
		}
		for _, r := range g.repos {
			for _, former := range r.formerNames {
				if strings.EqualFold(former, full) {
					header := http.Header{}
					header.Set("Location", Base+"/repositories/"+strconv.FormatInt(r.ID, 10))
					return Answer{Status: http.StatusMovedPermanently, Header: header}
				}
			}
		}
	case len(parts) == 2 && parts[0] == "repositories" && u.RawQuery == "":
		for _, r := range g.repos {
			if strconv.FormatInt(r.ID, 10) == parts[1] {
				return g.represent(fmt.Sprintf("i%dv%d", r.ID, r.version), r.weak, r.hdr, r.body(), accept, validator)
			}
		}
	case len(parts) == 4 && parts[0] == "repos" && parts[3] == "pulls":
		for _, f := range g.fillers {
			if f.Owner == parts[1] && f.Name == parts[2] {
				return g.represent(fmt.Sprintf("f-%s-%s-v%d", f.Owner, f.Name, f.version), false, 0, f.body(), accept, validator)
			}
		}
	}
	return notFound()
}

func notFound() Answer {
	header := http.Header{}
	header.Set("Content-Type", "application/json; charset=utf-8")
	return Answer{Status: http.StatusNotFound, Header: header, Body: []byte(`{"message":"Not Found"}`)}
}

func tag(opaque string, weak bool) string {
	t := `"` + opaque + `"`
	if weak {
		t = "W/" + t
	}
	return t
}

// represent is a resource's answer: a 304 where the validator names the current representation
// (GitHub compares If-None-Match weakly), else a 200 with the body. An untagged GitHub sends no
// ETag and answers every read in full; an oversize one answers a body past ResponseLimit, which is
// another representation, so it carries another ETag: a validator of the small body never matches
// it, and no strong ETag names two bodies.
func (g *GitHub) represent(opaque string, weak bool, hdr int, body []byte, accept, validator string) Answer {
	if accept == AcceptRaw {
		body = append([]byte("raw:"), body...)
		opaque += "r"
	}
	if g.oversize {
		opaque += "big"
	}
	etag := tag(opaque, weak)
	header := http.Header{}
	header.Set("X-Explore-Hdr", strconv.Itoa(hdr))
	if !g.untagged {
		header.Set("ETag", etag)
		if validator != "" && strings.TrimPrefix(validator, "W/") == strings.TrimPrefix(etag, "W/") {
			return Answer{Status: http.StatusNotModified, Header: header}
		}
	}
	header.Set("Content-Type", "application/json; charset=utf-8")
	if g.oversize {
		grown := make([]byte, ResponseLimit+1)
		copy(grown, body)
		for i := len(body); i < len(grown); i++ {
			grown[i] = ' '
		}
		body = grown
	}
	return Answer{Status: http.StatusOK, Header: header, Body: body}
}

func (r *repo) body() []byte {
	return padded(fmt.Sprintf(`{"id":%d,"full_name":%q,"default_branch":%q,"fork":%t,"visibility":"private","version":%d,"pad":"`,
		r.ID, r.Owner+"/"+r.Name, r.DefaultBranch, r.fork, r.version))
}

func (f *filler) body() []byte {
	return padded(fmt.Sprintf(`{"filler":%q,"version":%d,"pad":"`, f.Owner+"/"+f.Name, f.version))
}

// padded closes a JSON object whose last string is open at BodyLength bytes.
func padded(open string) []byte {
	pad := BodyLength - len(open) - len(`"}`)
	if pad < 0 {
		pad = 0
	}
	return []byte(open + strings.Repeat("p", pad) + `"}`)
}

// CredentialOf is the credential GitHub charges a request made with token: `installation:<id>`
// for an installation token `ghs_<id>_…`, `user:<id>` for a user token `ghu_<id>`, else `none`.
func CredentialOf(token string) string {
	parts := strings.Split(token, "_")
	switch {
	case len(parts) >= 2 && parts[0] == "ghs":
		return "installation:" + parts[1]
	case len(parts) >= 2 && parts[0] == "ghu":
		return "user:" + parts[1]
	}
	return "none"
}
