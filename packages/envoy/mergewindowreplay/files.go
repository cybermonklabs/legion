package mergewindowreplay

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// MaxFileEntries is the most questions or answers one questions or answers file holds, conflict,
// listing and carry entries together. A reader refuses a file of more, and a writer never writes
// one.
const MaxFileEntries = 5_000_000

// fileEntryBound is MaxFileEntries, which a test of this package lowers.
var fileEntryBound = MaxFileEntries

// QuestionFile is the distinct Git questions a recorded run planned for one repository: the
// directional conflict questions at each base, the forward-merge carry questions, and the merge
// lister's questions (Listing), a second family of directional questions asked at the base just
// before and just after a recorded merge. It holds the repository's name and commit SHAs only: no
// pull request, issue, title, branch, time or path. Repo and Bases have the shape
// merge-window-replay's questions reader reads. A file with no Listing omits the key, so a file
// written before the field existed reads as one with none.
type QuestionFile struct {
	Repo    string          `json:"Repo"`
	Bases   []BaseQuestions `json:"Bases"`
	Carries []BaseCarry     `json:"Carries"`
	Listing []BaseQuestions `json:"Listing,omitempty"`
}

// BaseQuestions is the conflict questions asked at one base commit.
type BaseQuestions struct {
	Base      string     `json:"Base"`
	Questions []Question `json:"Questions"`
}

// BaseCarry is one forward-merge carry question: whether To carries From forward at Base.
type BaseCarry struct {
	Base string `json:"Base"`
	From string `json:"From"`
	To   string `json:"To"`
}

// AnswerFile is the canonical worker's answers to a QuestionFile's questions, which a run reads
// in place of a captured clone: Conflicts answers its Bases, Carries its Carries and Listing its
// Listing. Method is the worker's MethodVersion; every conflict and listing answer carries it too.
type AnswerFile struct {
	Repo      string            `json:"Repo"`
	Method    int               `json:"Method"`
	Conflicts []BaseAnswer      `json:"Conflicts"`
	Carries   []BaseCarryAnswer `json:"Carries"`
	Listing   []BaseAnswer      `json:"Listing,omitempty"`
}

// BaseAnswer is the answer to one conflict question asked at Base.
type BaseAnswer struct {
	Base   string `json:"Base"`
	Answer Answer `json:"Answer"`
}

// BaseCarryAnswer is the answer to one carry question asked at Base.
type BaseCarryAnswer struct {
	Base   string             `json:"Base"`
	Answer ForwardMergeAnswer `json:"Answer"`
}

// WriteQuestionFile writes f to path as a new file of mode 0600, gzipped where path ends in
// .gz. It refuses a path that exists, whatever it names, and a file ReadQuestionFile refuses.
// The file appears whole or not at all: it is written beside path and linked there last.
func WriteQuestionFile(path string, f QuestionFile) error {
	if err := f.check(); err != nil {
		return err
	}
	return writeNew(path, func(w *jsonWriter) {
		w.raw(`{"Repo":`)
		w.value(f.Repo)
		w.raw(`,"Bases":`)
		writeList(w, f.Bases)
		w.raw(`,"Carries":`)
		writeList(w, f.Carries)
		if len(f.Listing) > 0 {
			w.raw(`,"Listing":`)
			writeList(w, f.Listing)
		}
		w.raw("}\n")
	})
}

// ReadQuestionFile reads a questions file, plain or gzipped, and refuses one whose Repo is no
// owner/name, whose commits are not all 40 lowercase hex digits (an empty below excepted),
// that repeats a question at its base within one family, or that holds more than MaxFileEntries
// questions of every family together. No refusal names a commit.
func ReadQuestionFile(path string) (QuestionFile, error) {
	var f QuestionFile
	if err := readJSON(path, &f); err != nil {
		return QuestionFile{}, err
	}
	if err := f.check(); err != nil {
		return QuestionFile{}, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// WriteAnswerFile writes f to path as WriteQuestionFile writes a questions file, refusing a path
// that exists and a file ReadAnswerFile refuses for its own Repo.
func WriteAnswerFile(path string, f AnswerFile) error {
	if err := f.check(f.Repo); err != nil {
		return err
	}
	return writeNew(path, func(w *jsonWriter) {
		w.raw(`{"Repo":`)
		w.value(f.Repo)
		w.raw(`,"Method":`)
		w.value(f.Method)
		w.raw(`,"Conflicts":`)
		writeList(w, f.Conflicts)
		w.raw(`,"Carries":`)
		writeList(w, f.Carries)
		if len(f.Listing) > 0 {
			w.raw(`,"Listing":`)
			writeList(w, f.Listing)
		}
		w.raw("}\n")
	})
}

// ReadAnswerFile reads the answers file of repo, plain or gzipped. Beside what ReadQuestionFile
// refuses, it refuses a file of another repository, and one whose Method, or a conflict or listing
// answer's method, is not MethodVersion: an answer of another method is not this worker's answer.
func ReadAnswerFile(path, repo string) (AnswerFile, error) {
	var f AnswerFile
	if err := readJSON(path, &f); err != nil {
		return AnswerFile{}, err
	}
	if err := f.check(repo); err != nil {
		return AnswerFile{}, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// check refuses what ReadQuestionFile refuses.
func (f QuestionFile) check() error {
	if err := conflicts.CheckRepo(f.Repo); err != nil {
		return fmt.Errorf("the questions file's Repo %w", err)
	}
	entries := len(f.Carries)
	for _, family := range [][]BaseQuestions{f.Bases, f.Listing} {
		for _, base := range family {
			entries += len(base.Questions)
		}
	}
	if entries > fileEntryBound {
		return fmt.Errorf("the questions file holds %d questions, more than the %d one file holds", entries, fileEntryBound)
	}
	if err := checkBases("Bases", f.Bases); err != nil {
		return err
	}
	if err := checkBases("Listing", f.Listing); err != nil {
		return err
	}
	carried := make(map[[16]byte]struct{}, len(f.Carries))
	for i, carry := range f.Carries {
		switch {
		case !fullSHA(carry.Base):
			return fmt.Errorf("the questions file's Carries[%d].Base is no full commit SHA", i)
		case !fullSHA(carry.From):
			return fmt.Errorf("the questions file's Carries[%d].From is no full commit SHA", i)
		case !fullSHA(carry.To):
			return fmt.Errorf("the questions file's Carries[%d].To is no full commit SHA", i)
		case !fresh(carried, carry.Base, carry.From, carry.To):
			return fmt.Errorf("the questions file's Carries[%d] repeats a carry question", i)
		}
	}
	return nil
}

// checkBases refuses a family of conflict questions, named field in the questions file, whose
// base or question commits are no full commit SHAs, or that repeats a question at its base.
func checkBases(field string, family []BaseQuestions) error {
	count := 0
	for _, base := range family {
		count += len(base.Questions)
	}
	asked := make(map[[16]byte]struct{}, count)
	for i, base := range family {
		if !fullSHA(base.Base) {
			return fmt.Errorf("the questions file's %s[%d].Base is no full commit SHA", field, i)
		}
		for k, q := range base.Questions {
			if bad := badCommit(q); bad != "" {
				return fmt.Errorf("the questions file's %s[%d].Questions[%d].%s is no full commit SHA", field, i, k, bad)
			}
			if !fresh(asked, base.Base, q.Below, q.Head, q.Protected) {
				return fmt.Errorf("the questions file's %s[%d].Questions[%d] repeats a question at its base", field, i, k)
			}
		}
	}
	return nil
}

// check refuses what ReadAnswerFile refuses of the answers file of repo.
func (f AnswerFile) check(repo string) error {
	if err := conflicts.CheckRepo(f.Repo); err != nil {
		return fmt.Errorf("the answers file's Repo %w", err)
	}
	if f.Repo != repo {
		return fmt.Errorf("the answers file holds the answers of another repository than %s", repo)
	}
	if f.Method != MethodVersion {
		return fmt.Errorf("the answers file's Method is %d, and this reader reads method %d", f.Method, MethodVersion)
	}
	if entries := len(f.Conflicts) + len(f.Carries) + len(f.Listing); entries > fileEntryBound {
		return fmt.Errorf("the answers file holds %d answers, more than the %d one file holds", entries, fileEntryBound)
	}
	if err := checkAnswers("Conflicts", f.Conflicts); err != nil {
		return err
	}
	if err := checkAnswers("Listing", f.Listing); err != nil {
		return err
	}
	carried := make(map[[16]byte]struct{}, len(f.Carries))
	for i, carry := range f.Carries {
		pair := carry.Answer.Pair
		switch {
		case !fullSHA(carry.Base):
			return fmt.Errorf("the answers file's Carries[%d].Base is no full commit SHA", i)
		case !fullSHA(pair.From):
			return fmt.Errorf("the answers file's Carries[%d].Answer.pair.from is no full commit SHA", i)
		case !fullSHA(pair.To):
			return fmt.Errorf("the answers file's Carries[%d].Answer.pair.to is no full commit SHA", i)
		case !fresh(carried, carry.Base, pair.From, pair.To):
			return fmt.Errorf("the answers file's Carries[%d] repeats a carry question", i)
		}
		for k, merge := range carry.Answer.ConflictMerges {
			if !fullSHA(merge) {
				return fmt.Errorf("the answers file's Carries[%d].Answer.conflict_merges[%d] is no full commit SHA", i, k)
			}
		}
	}
	return nil
}

// checkAnswers refuses a family of conflict answers, named field in the answers file, whose base
// or question commits are no full commit SHAs, whose answer is of another method than
// MethodVersion, or that repeats a question at its base.
func checkAnswers(field string, family []BaseAnswer) error {
	asked := make(map[[16]byte]struct{}, len(family))
	for i, conflict := range family {
		q := conflict.Answer.Question
		switch bad := badCommit(q); {
		case !fullSHA(conflict.Base):
			return fmt.Errorf("the answers file's %s[%d].Base is no full commit SHA", field, i)
		case bad != "":
			return fmt.Errorf("the answers file's %s[%d].Answer.question.%s is no full commit SHA", field, i, bad)
		case conflict.Answer.Method != MethodVersion:
			return fmt.Errorf("the answers file's %s[%d].Answer is of method %d, and this reader reads method %d",
				field, i, conflict.Answer.Method, MethodVersion)
		case !fresh(asked, conflict.Base, q.Below, q.Head, q.Protected):
			return fmt.Errorf("the answers file's %s[%d] repeats a question at its base", field, i)
		}
	}
	return nil
}

// badCommit names the first commit of q that is no full commit SHA, "" where each is one. Below
// may be empty: nothing stands below Head.
func badCommit(q Question) string {
	switch {
	case q.Below != "" && !fullSHA(q.Below):
		return "below"
	case !fullSHA(q.Head):
		return "head"
	case !fullSHA(q.Protected):
		return "protected"
	}
	return ""
}

// fullSHA reports whether s is a full commit SHA: 40 lowercase hex digits.
func fullSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// fresh adds the key of parts to seen and reports whether seen lacked it. The key is the first
// 16 bytes of the SHA-256 of the parts joined by NUL bytes.
func fresh(seen map[[16]byte]struct{}, parts ...string) bool {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	key := [16]byte(sum[:16])
	if _, held := seen[key]; held {
		return false
	}
	seen[key] = struct{}{}
	return true
}

// gzipped reports whether path names a gzipped file by its name.
func gzipped(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".gz")
}

// readJSON decodes the one JSON value path holds into v, through gzip where path ends in .gz or
// starts with the gzip magic, and refuses a file that holds more after that value.
func readJSON(path string, v any) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer file.Close()
	buffered := bufio.NewReader(file)
	var r io.Reader = buffered
	if magic, err := buffered.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b || gzipped(path) {
		zipped, err := gzip.NewReader(buffered)
		if err != nil {
			return fmt.Errorf("open the gzip stream of %s: %w", path, err)
		}
		defer zipped.Close()
		r = zipped
	}
	decoder := json.NewDecoder(r)
	if err := decoder.Decode(v); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	switch _, err := decoder.Token(); {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return fmt.Errorf("read %s past its JSON value: %w", path, err)
	default:
		return fmt.Errorf("%s holds more than one JSON value", path)
	}
}

// jsonWriter writes JSON text in parts, keeping the first error and writing nothing after it.
type jsonWriter struct {
	w   io.Writer
	err error
}

func (j *jsonWriter) raw(text string) {
	if j.err == nil {
		_, j.err = io.WriteString(j.w, text)
	}
}

func (j *jsonWriter) value(v any) {
	if j.err != nil {
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		j.err = err
		return
	}
	_, j.err = j.w.Write(data)
}

// writeList writes list as a JSON array one element at a time, so a file of millions of entries
// is never held as one encoded value.
func writeList[T any](w *jsonWriter, list []T) {
	w.raw("[")
	for i := range list {
		if i > 0 {
			w.raw(",")
		}
		w.value(list[i])
	}
	w.raw("]")
}

// writeNew writes what write writes to a new file at path, as WriteQuestionFile describes. The
// temporary file beside path never outlives the call.
func writeNew(path string, write func(*jsonWriter)) (err error) {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s exists already, and a replay file is never overwritten", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check %s: %w", path, err)
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create a temporary file beside %s: %w", path, err)
	}
	name := temp.Name()
	defer func() {
		if removed := os.Remove(name); removed != nil && !errors.Is(removed, fs.ErrNotExist) {
			err = errors.Join(err, removed)
		}
	}()
	buffered := bufio.NewWriter(temp)
	j := &jsonWriter{w: buffered}
	var zipped *gzip.Writer
	if gzipped(path) {
		zipped = gzip.NewWriter(buffered)
		j.w = zipped
	}
	write(j)
	written := j.err
	if zipped != nil {
		written = errors.Join(written, zipped.Close())
	}
	written = errors.Join(written, buffered.Flush())
	if written == nil {
		written = temp.Sync()
	}
	written = errors.Join(written, temp.Close())
	if written != nil {
		return fmt.Errorf("write %s: %w", path, written)
	}
	// A link, unlike a rename, refuses a path that came to exist since the check above.
	if err := os.Link(name, path); err != nil {
		return fmt.Errorf("place %s: %w", path, err)
	}
	return nil
}
