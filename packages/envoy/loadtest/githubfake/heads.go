package githubfake

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// defaultBranch is the default branch of every repository the fake serves (repositoryPayload).
const defaultBranch = "main"

// repositoryHeads is what the fake knows of one repository's pull requests: its name as the heads
// first spelled it; the head commit the copy's heads list for each number; its open pull requests,
// in the order of their numbers, and their heads; each closed one (closed) and each merged one
// (merged); and the default branch's line: the place of each commit it holds, earlier commits at
// lower places, and its tip.
//
// The line holds the copy's merged heads in the order of their merge times, each head before its
// merge commit and both before the tip the branch had when the fake started (place 0), then each
// merge the fake is told of after it, its head then its merge commit, which becomes the tip. A
// commit the heads do not name is taken as one of the branch's history before all of them, as
// production's commits a copy's deploys and results name are; an open head's commit is on no line.
type repositoryHeads struct {
	name      string
	shas      map[int]string
	open      []int
	openHeads map[string]bool
	closed    map[int]bool
	merged    map[int]merged
	line      map[string]int
	tip       string
	told      int
}

// merged is one merged pull request: when it merged and its merge commit, and, for a merge the
// fake was told of, the pull request's author and labels; a merged head of the copy has neither.
type merged struct {
	at     time.Time
	commit string
	author string
	labels []string
}

// MergeCommitSHA is the commit a merge of pull request number of repository (owner/name) makes on
// its default branch: the fake answers it as the pull request's merge commit, and the merges
// driver names it in the merge's envelopes and its deploy's run.
func MergeCommitSHA(repository string, number int) string {
	return shaOf(repository + "#" + strconv.Itoa(number) + "@merge")
}

// mergedWindow is the window before the fake started in which its merged heads were merged: the
// 28 days the server's delivery reconcile backfills (delivery.BackfillWindow), less two hours, so
// a backfill that starts within two hours of the fake finds every merged head.
const mergedWindow = 28*24*time.Hour - 2*time.Hour

// repositoryOf is the heads of repository full, made empty where the fake holds none. The caller
// holds headsMu for writing.
func (f *Fake) repositoryOf(full string) *repositoryHeads {
	key := strings.ToLower(full)
	held := f.heads[key]
	if held == nil {
		held = &repositoryHeads{
			name: full, shas: map[int]string{}, openHeads: map[string]bool{}, closed: map[int]bool{}, merged: map[int]merged{},
			line: map[string]int{}, tip: shaOf(full + "@" + defaultBranch),
		}
		held.line[held.tip] = 0
		f.heads[key] = held
	}
	return held
}

// seedHeads takes the copy's heads: each open head's number and commit, each closed one, and each
// merged head, merged at a time drawn from its commit over mergedWindow before the fake started,
// and placed on its repository's line in the order of those times.
func (f *Fake) seedHeads(heads []Head) {
	for _, head := range heads {
		held := f.repositoryOf(head.Repository)
		if head.SHA != "" {
			held.shas[head.Number] = head.SHA
		}
		switch head.State {
		case "open":
			held.open = append(held.open, head.Number)
		case "closed":
			held.closed[head.Number] = true
		case "merged":
			sum := sha256.Sum256([]byte("merged " + held.shaOf(held.name, head.Number)))
			drawn := binary.BigEndian.Uint64(sum[:8])
			at := f.started.Add(-time.Duration(drawn%uint64(mergedWindow/time.Second)) * time.Second)
			held.merged[head.Number] = merged{at: at, commit: MergeCommitSHA(held.name, head.Number)}
		}
	}
	for _, held := range f.heads {
		slices.Sort(held.open)
		held.open = slices.Compact(held.open)
		for _, number := range held.open {
			held.openHeads[held.shaOf(held.name, number)] = true
		}
		numbers := make([]int, 0, len(held.merged))
		for number := range held.merged {
			numbers = append(numbers, number)
		}
		slices.SortFunc(numbers, func(a, b int) int {
			return cmp.Or(held.merged[a].at.Compare(held.merged[b].at), a-b)
		})
		for i, number := range numbers {
			place := -2 * (len(numbers) - i)
			held.line[held.shaOf(held.name, number)] = place
			held.line[held.merged[number].commit] = place + 1
		}
	}
}

// shaOf is the head commit of pull request number: the one the copy's heads list for it, or
// HeadSHA of repository (owner/name) and number for one they do not.
func (held *repositoryHeads) shaOf(repository string, number int) string {
	if held != nil {
		if sha, ok := held.shas[number]; ok {
			return sha
		}
	}
	return HeadSHA(repository, number)
}

// pull is what the fake answers of pull request number of repository full: its head commit, whether
// the copy holds it closed, and, where it merged, its merge.
type pull struct {
	head   string
	closed bool
	merged *merged
}

// pullOf is pull request number of repository full as the fake knows it.
func (f *Fake) pullOf(full string, number int) pull {
	f.headsMu.RLock()
	defer f.headsMu.RUnlock()
	held := f.heads[strings.ToLower(full)]
	answer := pull{head: held.shaOf(full, number)}
	if held != nil {
		answer.closed = held.closed[number]
		if fact, ok := held.merged[number]; ok {
			answer.merged = &fact
		}
	}
	return answer
}

// openPulls is the numbers of repository full's open pull requests, in order.
func (f *Fake) openPulls(full string) []int {
	f.headsMu.RLock()
	defer f.headsMu.RUnlock()
	if held := f.heads[strings.ToLower(full)]; held != nil {
		return slices.Clone(held.open)
	}
	return nil
}

// mergedPulls is the merged pull requests of repository full, by number.
func (f *Fake) mergedPulls(full string) (numbers []int, facts map[int]merged) {
	f.headsMu.RLock()
	defer f.headsMu.RUnlock()
	held := f.heads[strings.ToLower(full)]
	if held == nil {
		return nil, nil
	}
	facts = make(map[int]merged, len(held.merged))
	for number, fact := range held.merged {
		numbers = append(numbers, number)
		facts[number] = fact
	}
	slices.Sort(numbers)
	return numbers, facts
}

// branchSHA is the commit branch of repository full points at: for the default branch, its
// tip, the merge commit of the last merge the fake was told of; for any other, a commit made of
// its name.
func (f *Fake) branchSHA(full, branch string) string {
	if branch == defaultBranch {
		f.headsMu.RLock()
		defer f.headsMu.RUnlock()
		if held := f.heads[strings.ToLower(full)]; held != nil {
			return held.tip
		}
	}
	return shaOf(full + "@" + branch)
}

// compare is GitHub's status of a comparison of base with head in repository full, each a commit
// or a branch (its tip, on the default branch's line), from where the heads put each: identical
// for one commit; behind where base's history holds head; ahead where head's holds base; and
// diverged where neither holds the other. A commit's history holds every commit at or before its
// place on the line, and every commit the heads do not name; an open head's holds itself and the
// line up to the tip the branch had when the fake started, which it began from, and no commit's
// but its own holds it.
func (f *Fake) compare(full, base, head string) string {
	f.headsMu.RLock()
	defer f.headsMu.RUnlock()
	held := f.heads[strings.ToLower(full)]
	if held == nil {
		held = &repositoryHeads{}
	}
	from, to := held.side(full, base), held.side(full, head)
	switch {
	case from.commit == to.commit:
		return "identical"
	case holds(from, to):
		return "behind"
	case holds(to, from):
		return "ahead"
	default:
		return "diverged"
	}
}

// side is one side of a comparison: its commit, its place on the default branch's line, and
// whether it is an open head's commit.
type side struct {
	commit string
	place  int
	open   bool
}

// side is ref, a whole commit or a branch, as one side of a comparison in repository full.
func (held *repositoryHeads) side(full, ref string) side {
	commit := ref
	if !wholeSHA.MatchString(ref) {
		commit = shaOf(full + "@" + ref)
		if ref == defaultBranch && held.tip != "" {
			commit = held.tip
		}
	}
	if held.openHeads[commit] {
		return side{commit: commit, open: true}
	}
	if place, ok := held.line[commit]; ok {
		return side{commit: commit, place: place}
	}
	return side{commit: commit, place: math.MinInt}
}

// holds reports whether a's history holds b.
func holds(a, b side) bool {
	switch {
	case b.open:
		return false
	case a.open:
		return b.place <= 0
	default:
		return b.place <= a.place
	}
}

// Merge is a merge the fake is told of before the merge's envelopes are published (TellMerge), so
// the server's read of the pull request finds it merged: its repository (owner/name), its number,
// its author and labels, which GitHub answers with it, and when it merged.
type Merge struct {
	Repository string    `json:"repo"`
	Number     int       `json:"number"`
	Author     string    `json:"author"`
	Labels     []string  `json:"labels"`
	MergedAt   time.Time `json:"merged_at"`
}

// takeMerge is POST MergesPath: it takes the Merge r's body holds (merge), and answers 204, or 400
// naming what it refuses.
func (f *Fake) takeMerge(r *http.Request) answer {
	var told Merge
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&told); err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: a merge's body is no Merge: " + err.Error()})
	}
	if err := f.merge(told); err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": err.Error()})
	}
	return noContent()
}

// merge closes told's pull request as merged by its author, at its time, with its labels: it is
// no longer open, a search of its repository's merged pull requests finds it, its head and its
// merge commit (MergeCommitSHA) go on the default branch's line after every commit there, and the
// merge commit is the branch's tip. A pull request told merged again keeps its place on the line.
// It refuses a repository that is not owner/name, a number below 1, no author and no time.
func (f *Fake) merge(told Merge) error {
	if _, err := ownerOf(told.Repository); err != nil {
		return err
	}
	switch {
	case told.Number < 1:
		return fmt.Errorf("githubfake: a merge of %s names the pull request %d", told.Repository, told.Number)
	case told.Author == "":
		return fmt.Errorf("githubfake: a merge of %s#%d names no author", told.Repository, told.Number)
	case told.MergedAt.IsZero():
		return fmt.Errorf("githubfake: a merge of %s#%d names no time", told.Repository, told.Number)
	}
	f.headsMu.Lock()
	defer f.headsMu.Unlock()
	held := f.repositoryOf(told.Repository)
	head := held.shaOf(told.Repository, told.Number)
	fact := merged{at: told.MergedAt, commit: MergeCommitSHA(told.Repository, told.Number), author: told.Author, labels: slices.Clone(told.Labels)}
	if before, ok := held.merged[told.Number]; ok {
		fact.commit = before.commit
		held.merged[told.Number] = fact
		return nil
	}
	held.merged[told.Number] = fact
	if at, ok := slices.BinarySearch(held.open, told.Number); ok {
		held.open = slices.Delete(held.open, at, at+1)
	}
	delete(held.openHeads, head)
	held.told++
	held.line[head] = 2*held.told - 1
	held.line[fact.commit] = 2 * held.told
	held.tip = fact.commit
	return nil
}

// TellMerge tells the fake at base of m with client (POST MergesPath), and refuses any answer but
// 204, quoting the fake's.
func TellMerge(ctx context.Context, client *http.Client, base string, m Merge) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(base, "/")+MergesPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("tell the GitHub fake of the merge of %s#%d: %w", m.Repository, m.Number, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusNoContent {
		answer, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("tell the GitHub fake of the merge of %s#%d: it answered %s %s", m.Repository, m.Number, response.Status, bytes.TrimSpace(answer))
	}
	return nil
}

// selectHeads reads the copy's open, closed and merged pull request heads.
const selectHeads = `select repo, number, head_sha, state from pull_request_heads where state in ('open', 'closed', 'merged') order by repo, number`

// ReadHeads reads the open, closed and merged pull request heads of the copy's dispatch database at
// pg, as loadgen pr-heads left them: each one's repository, number, head commit and state.
func ReadHeads(ctx context.Context, pg string) ([]Head, error) {
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return nil, fmt.Errorf("connect to the copy's database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := conn.Query(ctx, selectHeads)
	if err != nil {
		return nil, fmt.Errorf("read pull_request_heads: %w", err)
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Head, error) {
		var head Head
		err := row.Scan(&head.Repository, &head.Number, &head.SHA, &head.State)
		return head, err
	})
	if err != nil {
		return nil, fmt.Errorf("read pull_request_heads: %w", err)
	}
	if len(heads) == 0 {
		return nil, errors.New("the copy's pull_request_heads holds no open or merged head")
	}
	return heads, nil
}
