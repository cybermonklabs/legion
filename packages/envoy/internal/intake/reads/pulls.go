package reads

import (
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Pull is the processor's record of one pull request, as the newest source named it: the
// reconcile's last listing of its repository, or a pull_request delivery processed since.
type Pull struct {
	// Number is the pull request's number.
	Number string
	// Open says the source named the pull request open; a closed or merged one is not.
	Open bool
	// SHA is the head commit the source named.
	SHA string
}

// PullRecord is the processor's record of pull requests, which a verify request held for a running
// suite needs a readable row of before its currentness read (R10 rule 1). Pull answers the row of
// one pull request and whether there is one; an error is a row the processor cannot read, which
// keeps the hold.
type PullRecord interface {
	Pull(owner, repo, number string) (Pull, bool, error)
}

// Pulls is the processor's record of pull requests, held in memory alone (P3): the reconcile's last
// listing of each repository (Listed), and each pull_request delivery the processor processed since
// (Delivered). No key of envoy_intake_state holds it, so after a restart a head is unknown until
// the next listing or delivery names it, and an unknown head is open.
type Pulls struct {
	mu sync.Mutex
	// rows is each pull request's row, by its repository, lower-cased as GitHub compares it, and
	// then its number.
	rows map[string]map[string]Pull
}

// NewPulls is an empty record: every head is unknown, and so open.
func NewPulls() *Pulls { return &Pulls{rows: map[string]map[string]Pull{}} }

// repositoryKey is the key of owner/repo in the record.
func repositoryKey(owner, repo string) string { return strings.ToLower(owner + "/" + repo) }

// Listed replaces the rows of owner/repo with the pull requests a listing of it named: a pull
// request the listing does not name is unknown from then on.
func (p *Pulls) Listed(owner, repo string, pulls []Pull) {
	rows := make(map[string]Pull, len(pulls))
	for _, pull := range pulls {
		rows[pull.Number] = pull
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows[repositoryKey(owner, repo)] = rows
}

// Delivered writes the row a pull_request delivery processed since the last listing names.
func (p *Pulls) Delivered(owner, repo string, pull Pull) {
	if pull.Number == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	key := repositoryKey(owner, repo)
	if p.rows[key] == nil {
		p.rows[key] = map[string]Pull{}
	}
	p.rows[key][pull.Number] = pull
}

// PullOf reads the repository and pull-request state a pull_request delivery's payload names.
// A payload that names no valid pull request returns an empty Pull.Number.
func PullOf(payload map[string]any) (owner, repo string, result Pull) {
	pull, _ := payload["pull_request"].(map[string]any)
	repository, _ := payload["repository"].(map[string]any)
	fullName, _ := repository["full_name"].(string)
	owner, repo, ok := strings.Cut(fullName, "/")
	if pull == nil || !ok {
		return "", "", Pull{}
	}
	number := jsonNumber(pull["number"])
	if number == "" {
		return "", "", Pull{}
	}
	head, _ := pull["head"].(map[string]any)
	sha, _ := head["sha"].(string)
	state, _ := pull["state"].(string)
	return owner, repo, Pull{Number: number, Open: state == "open", SHA: sha}
}

// DeliveredPayload writes the row a pull_request delivery's payload names: its repository, its
// number, its state and its head commit. A payload that names none of them writes nothing.
func (p *Pulls) DeliveredPayload(payload map[string]any) {
	owner, repo, pull := PullOf(payload)
	p.Delivered(owner, repo, pull)
}

// Pull answers the row of owner/repo's pull request number. An in-memory record is always
// readable.
func (p *Pulls) Pull(owner, repo, number string) (Pull, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	row, ok := p.rows[repositoryKey(owner, repo)][number]
	return row, ok, nil
}

// Open reports whether head counts as open: the row of its pull request names it open at head's
// commit, or no row names its pull request at all, since a head no source names is taken as open
// (R10). A row that names the pull request closed or merged, or open at another commit, makes it
// not open.
func (p *Pulls) Open(head contracts.CIHead) bool {
	row, ok, _ := p.Pull(head.Owner, head.Repo, head.Number)
	return !ok || (row.Open && row.SHA == head.SHA)
}

// jsonNumber is a JSON number as a decoded object carries it, written in decimal, "" for none.
func jsonNumber(value any) string {
	number, ok := value.(float64)
	if !ok || number <= 0 || number != float64(int64(number)) {
		return ""
	}
	return strconv.FormatInt(int64(number), 10)
}
