package mergewindowreplay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// fullCommit is a full commit SHA whose every digit is d.
func fullCommit(d byte) string { return strings.Repeat(string(d), 40) }

// questionFile holds two bases, a question asked at both, a stacked question with a commit
// below, and one carry question.
func questionFile() QuestionFile {
	return QuestionFile{
		Repo: "acme/repo",
		Bases: []BaseQuestions{
			{Base: fullCommit('a'), Questions: []Question{
				{Head: fullCommit('1'), Protected: fullCommit('2')},
				{Below: fullCommit('1'), Head: fullCommit('3'), Protected: fullCommit('2')},
			}},
			{Base: fullCommit('b'), Questions: []Question{{Head: fullCommit('1'), Protected: fullCommit('2')}}},
		},
		Carries: []BaseCarry{{Base: fullCommit('a'), From: fullCommit('a'), To: fullCommit('1')}},
	}
}

// answerFile answers two conflict questions, one with an error, and one carry question.
func answerFile() AnswerFile {
	return AnswerFile{
		Repo: "acme/repo", Method: MethodVersion,
		Conflicts: []BaseAnswer{
			{Base: fullCommit('a'), Answer: Answer{Question: Question{Head: fullCommit('1'), Protected: fullCommit('2')},
				Verdict: VerdictConflict, Files: []string{"shared.txt"}, FileCount: 1, Method: MethodVersion}},
			{Base: fullCommit('b'), Answer: Answer{Question: Question{Head: fullCommit('1'), Protected: fullCommit('2')},
				Verdict: VerdictError, Files: []string{}, Error: "git failed", Method: MethodVersion}},
		},
		Carries: []BaseCarryAnswer{{Base: fullCommit('a'), Answer: ForwardMergeAnswer{
			Pair: ForwardMergePair{From: fullCommit('a'), To: fullCommit('1')}, ConflictMerges: []string{fullCommit('c')},
		}}},
	}
}

// listedQuestions is questionFile with the merge lister's two questions of one pull request's head,
// at the base just before a merge and at the merge itself, the first asked at a base and with a
// head that the conflict questions name too.
func listedQuestions() QuestionFile {
	f := questionFile()
	q := Question{Head: fullCommit('1'), Protected: fullCommit('1')}
	f.Listing = []BaseQuestions{
		{Base: fullCommit('a'), Questions: []Question{q}},
		{Base: fullCommit('d'), Questions: []Question{q}},
	}
	return f
}

// listedAnswers is answerFile with the answers to listedQuestions' Listing: clean before the merge,
// and change_conflicts_base at it.
func listedAnswers() AnswerFile {
	f := answerFile()
	q := Question{Head: fullCommit('1'), Protected: fullCommit('1')}
	f.Listing = []BaseAnswer{
		{Base: fullCommit('a'), Answer: Answer{Question: q, Verdict: VerdictClean, Files: []string{}, Method: MethodVersion}},
		{Base: fullCommit('d'), Answer: Answer{Question: q, Verdict: VerdictChangeConflictsBase, Files: []string{"a.go"}, FileCount: 1, Method: MethodVersion}},
	}
	return f
}

// writeRaw writes v as JSON to a new file of dir, bypassing the writers' own checks.
func writeRaw(t *testing.T, dir string, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "raw.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// commitText finds a full commit SHA in a refusal.
var commitText = regexp.MustCompile(`[0-9a-fA-F]{40}`)

func TestQuestionAndAnswerFilesRoundTrip(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"files.json", "files.json.gz"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			questions, answers := filepath.Join(dir, "questions-"+name), filepath.Join(dir, "answers-"+name)
			if err := WriteQuestionFile(questions, questionFile()); err != nil {
				t.Fatal(err)
			}
			if err := WriteAnswerFile(answers, answerFile()); err != nil {
				t.Fatal(err)
			}
			if got, err := ReadQuestionFile(questions); err != nil || !reflect.DeepEqual(got, questionFile()) {
				t.Fatalf("questions read back %+v, %v", got, err)
			}
			if got, err := ReadAnswerFile(answers, "acme/repo"); err != nil || !reflect.DeepEqual(got, answerFile()) {
				t.Fatalf("answers read back %+v, %v", got, err)
			}
			for _, path := range []string{questions, answers} {
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("%s: mode %v, %v; want 0600", path, info.Mode(), err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if zipped := len(data) > 1 && data[0] == 0x1f && data[1] == 0x8b; zipped != strings.HasSuffix(name, ".gz") {
					t.Fatalf("%s: gzipped=%t", path, zipped)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 2 {
				t.Fatalf("the writers left %d entries in their directory, %v; want the two files alone", len(entries), err)
			}
		})
	}
}

// merge-window-replay's questions reader takes Repo, Bases, Base, Questions and each question's
// below, head and protected; a written questions file holds those keys and Carries' Base, From
// and To, and no value but the repository's name and commit SHAs.
func TestQuestionFileHoldsTheReaderKeysAndOnlyCommits(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "questions.json")
	if err := WriteQuestionFile(path, questionFile()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	want := []string{".Repo", ".Bases", ".Bases[].Base", ".Bases[].Questions", ".Bases[].Questions[].below",
		".Bases[].Questions[].head", ".Bases[].Questions[].protected", ".Carries", ".Carries[].Base", ".Carries[].From", ".Carries[].To"}
	seen := map[string]bool{}
	var walk func(at string, v any)
	walk = func(at string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, value := range v {
				path := at + "." + key
				if !slices.Contains(want, path) {
					t.Errorf("the questions file holds the key %s", path)
				}
				seen[path] = true
				walk(path, value)
			}
		case []any:
			for _, value := range v {
				walk(at+"[]", value)
			}
		case string:
			if !conflicts.IsFullSHA(v) && !(v == "" && at == ".Bases[].Questions[].below") && !(v == "acme/repo" && at == ".Repo") {
				t.Errorf("the questions file holds %q at %s", v, at)
			}
		default:
			t.Errorf("the questions file holds %v at %s", v, at)
		}
	}
	walk("", parsed)
	for _, path := range want {
		if !seen[path] {
			t.Errorf("the questions file lacks the key %s", path)
		}
	}
}

func TestWritersRefuseAnExistingPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, directory, link := filepath.Join(dir, "file"), filepath.Join(dir, "directory"), filepath.Join(dir, "link")
	if err := os.WriteFile(file, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	// A dangling link exists too: writing through it would create its target.
	if err := os.Symlink(filepath.Join(dir, "target"), link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, directory, link} {
		for _, err := range []error{WriteQuestionFile(path, questionFile()), WriteAnswerFile(path, answerFile())} {
			if err == nil || !strings.Contains(err.Error(), "exists already") {
				t.Fatalf("a write to %s was not refused: %v", path, err)
			}
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "kept" {
		t.Fatalf("the existing file changed: %q, %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 3 {
		t.Fatalf("the refused writes left %d entries, %v; want the three that stood", len(entries), err)
	}
}

func TestReadersAndWritersRefuseFilesOutsideTheFormat(t *testing.T) {
	t.Parallel()
	questions := []struct {
		name, says, bad string
		change          func(*QuestionFile)
	}{
		{"repository", "Repo must be", "", func(f *QuestionFile) { f.Repo = "no repository" }},
		{"short base", "Bases[1].Base is no full commit SHA", "abc", func(f *QuestionFile) { f.Bases[1].Base = "abc" }},
		{"upper-case head", "Bases[0].Questions[0].head is no full commit SHA", strings.ToUpper(fullCommit('e')),
			func(f *QuestionFile) { f.Bases[0].Questions[0].Head = strings.ToUpper(fullCommit('e')) }},
		{"protected", "Bases[0].Questions[1].protected is no full commit SHA", "", func(f *QuestionFile) { f.Bases[0].Questions[1].Protected = "" }},
		{"below", "Bases[0].Questions[1].below is no full commit SHA", "123", func(f *QuestionFile) { f.Bases[0].Questions[1].Below = "123" }},
		{"repeated question", "Bases[0].Questions[1] repeats a question at its base", "",
			func(f *QuestionFile) { f.Bases[0].Questions[1] = f.Bases[0].Questions[0] }},
		{"question repeated under a second entry of its base", "Bases[1].Questions[0] repeats a question at its base", "",
			func(f *QuestionFile) { f.Bases[1].Base = f.Bases[0].Base }},
		{"carry", "Carries[0].To is no full commit SHA", "xyz", func(f *QuestionFile) { f.Carries[0].To = "xyz" }},
		{"repeated carry", "Carries[1] repeats a carry question", "", func(f *QuestionFile) { f.Carries = append(f.Carries, f.Carries[0]) }},
	}
	for _, row := range questions {
		t.Run("questions/"+row.name, func(t *testing.T) {
			t.Parallel()
			f := questionFile()
			row.change(&f)
			dir := t.TempDir()
			_, read := ReadQuestionFile(writeRaw(t, dir, f))
			written := WriteQuestionFile(filepath.Join(dir, "written.json"), f)
			for _, err := range []error{read, written} {
				if err == nil || !strings.Contains(err.Error(), row.says) || commitText.MatchString(err.Error()) ||
					row.bad != "" && strings.Contains(err.Error(), row.bad) {
					t.Fatalf("refusal %v; want one saying %q that names no commit", err, row.says)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "written.json")); !os.IsNotExist(err) {
				t.Fatalf("a refused questions file was written: %v", err)
			}
		})
	}
	answers := []struct {
		name, repo, says, bad string
		change                func(*AnswerFile)
	}{
		{"another repository", "acme/other", "the answers of another repository than acme/other", "", func(*AnswerFile) {}},
		{"method", "acme/repo", "Method is 2", "", func(f *AnswerFile) { f.Method = 2 }},
		{"answer method", "acme/repo", "Conflicts[1].Answer is of method 0", "", func(f *AnswerFile) { f.Conflicts[1].Answer.Method = 0 }},
		{"base", "acme/repo", "Conflicts[0].Base is no full commit SHA", "b", func(f *AnswerFile) { f.Conflicts[0].Base = "b" }},
		{"question", "acme/repo", "Conflicts[1].Answer.question.head is no full commit SHA", "",
			func(f *AnswerFile) { f.Conflicts[1].Answer.Question.Head = fullCommit('g') }},
		{"repeated question", "acme/repo", "Conflicts[1] repeats a question at its base", "",
			func(f *AnswerFile) { f.Conflicts[1].Base = f.Conflicts[0].Base }},
		{"pair", "acme/repo", "Carries[0].Answer.pair.from is no full commit SHA", "",
			func(f *AnswerFile) { f.Carries[0].Answer.Pair.From = "" }},
		{"conflict merge", "acme/repo", "Carries[0].Answer.conflict_merges[0] is no full commit SHA", "merge",
			func(f *AnswerFile) { f.Carries[0].Answer.ConflictMerges[0] = "merge" }},
		{"repeated carry", "acme/repo", "Carries[1] repeats a carry question", "",
			func(f *AnswerFile) { f.Carries = append(f.Carries, f.Carries[0]) }},
	}
	for _, row := range answers {
		t.Run("answers/"+row.name, func(t *testing.T) {
			t.Parallel()
			f := answerFile()
			row.change(&f)
			dir := t.TempDir()
			_, read := ReadAnswerFile(writeRaw(t, dir, f), row.repo)
			errs := []error{read}
			if row.repo == f.Repo {
				// A writer checks the file against its own repository.
				errs = append(errs, WriteAnswerFile(filepath.Join(dir, "written.json"), f))
			}
			for _, err := range errs {
				if err == nil || !strings.Contains(err.Error(), row.says) || commitText.MatchString(err.Error()) ||
					row.bad != "" && strings.Contains(err.Error(), ": "+row.bad) {
					t.Fatalf("refusal %v; want one saying %q that names no commit", err, row.says)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "written.json")); !os.IsNotExist(err) {
				t.Fatalf("a refused answers file was written: %v", err)
			}
		})
	}
	t.Run("more than one value", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "two.json")
		data, err := json.Marshal(questionFile())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, "{}"...), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadQuestionFile(path); err == nil || !strings.Contains(err.Error(), "more than one JSON value") {
			t.Fatalf("a file of two values was read: %v", err)
		}
	})
}

// Not parallel: it lowers the bound every other test of the package reads.
func TestFilesRefuseMoreEntriesThanTheBound(t *testing.T) {
	defer func(bound int) { fileEntryBound = bound }(fileEntryBound)
	fileEntryBound = 2
	dir := t.TempDir()
	_, read := ReadQuestionFile(writeRaw(t, dir, questionFile()))
	written := WriteQuestionFile(filepath.Join(dir, "questions.json"), questionFile())
	for _, err := range []error{read, written} {
		if err == nil || !strings.Contains(err.Error(), "holds 4 questions, more than the 2 one file holds") {
			t.Fatalf("a questions file past the bound was not refused: %v", err)
		}
	}
	_, read = ReadAnswerFile(writeRaw(t, t.TempDir(), answerFile()), "acme/repo")
	written = WriteAnswerFile(filepath.Join(dir, "answers.json"), answerFile())
	for _, err := range []error{read, written} {
		if err == nil || !strings.Contains(err.Error(), "holds 3 answers, more than the 2 one file holds") {
			t.Fatalf("an answers file past the bound was not refused: %v", err)
		}
	}
}

// A questions file and an answers file carry the lister's family under Listing, written and read
// back whole, plain or gzipped, and a file without it is written without the key: a file of a
// reader that predates the field, which reads as one with no Listing.
func TestListingRoundTripsAndAFileWithoutItReads(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"files.json", "files.json.gz"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			questions, answers := filepath.Join(dir, "questions-"+name), filepath.Join(dir, "answers-"+name)
			if err := WriteQuestionFile(questions, listedQuestions()); err != nil {
				t.Fatal(err)
			}
			if err := WriteAnswerFile(answers, listedAnswers()); err != nil {
				t.Fatal(err)
			}
			if got, err := ReadQuestionFile(questions); err != nil || !reflect.DeepEqual(got, listedQuestions()) {
				t.Fatalf("questions read back %+v, %v", got, err)
			}
			if got, err := ReadAnswerFile(answers, "acme/repo"); err != nil || !reflect.DeepEqual(got, listedAnswers()) {
				t.Fatalf("answers read back %+v, %v", got, err)
			}
		})
	}
	dir := t.TempDir()
	questions, answers := filepath.Join(dir, "questions.json"), filepath.Join(dir, "answers.json")
	if err := WriteQuestionFile(questions, questionFile()); err != nil {
		t.Fatal(err)
	}
	if err := WriteAnswerFile(answers, answerFile()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{questions, answers} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "Listing") {
			t.Errorf("%s holds a Listing key with no listing questions: %s", path, data)
		}
	}
	// The JSON a writer of no Listing wrote, read through the reader that knows the field.
	old := map[string]any{"Repo": "acme/repo", "Bases": questionFile().Bases, "Carries": questionFile().Carries}
	if got, err := ReadQuestionFile(writeRaw(t, t.TempDir(), old)); err != nil || got.Listing != nil || !reflect.DeepEqual(got, questionFile()) {
		t.Fatalf("a questions file without Listing read back %+v, %v", got, err)
	}
	oldAnswers := map[string]any{"Repo": "acme/repo", "Method": MethodVersion, "Conflicts": answerFile().Conflicts, "Carries": answerFile().Carries}
	if got, err := ReadAnswerFile(writeRaw(t, t.TempDir(), oldAnswers), "acme/repo"); err != nil || got.Listing != nil || !reflect.DeepEqual(got, answerFile()) {
		t.Fatalf("an answers file without Listing read back %+v, %v", got, err)
	}
}

// A questions file's Listing holds the keys and values Bases holds: commits only.
func TestListingHoldsOnlyCommits(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "questions.json")
	if err := WriteQuestionFile(path, listedQuestions()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Listing []map[string]any `json:"Listing"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Listing) != 2 {
		t.Fatalf("the written Listing holds %d bases; want 2: %s", len(parsed.Listing), data)
	}
	for _, base := range parsed.Listing {
		if len(base) != 2 || !conflicts.IsFullSHA(base["Base"].(string)) {
			t.Errorf("a Listing entry holds %v; want its Base and Questions alone", base)
		}
		for _, q := range base["Questions"].([]any) {
			question := q.(map[string]any)
			if len(question) != 3 || question["below"] != "" || !conflicts.IsFullSHA(question["head"].(string)) || question["head"] != question["protected"] {
				t.Errorf("a Listing question holds %v; want an empty below and one head, protected by itself", question)
			}
		}
	}
}

// The readers and writers refuse a Listing outside the format as they refuse Bases and Conflicts,
// naming no commit, and keep each family's repeats apart: a question in both families is no repeat.
func TestListingOutsideTheFormatIsRefused(t *testing.T) {
	t.Parallel()
	questions := []struct {
		name, says string
		change     func(*QuestionFile)
	}{
		{"short base", "Listing[1].Base is no full commit SHA", func(f *QuestionFile) { f.Listing[1].Base = "abc" }},
		{"head", "Listing[0].Questions[0].head is no full commit SHA", func(f *QuestionFile) { f.Listing[0].Questions[0].Head = "h1" }},
		{"repeated", "Listing[1].Questions[0] repeats a question at its base", func(f *QuestionFile) { f.Listing[1].Base = f.Listing[0].Base }},
	}
	for _, row := range questions {
		t.Run("questions/"+row.name, func(t *testing.T) {
			t.Parallel()
			f := listedQuestions()
			row.change(&f)
			dir := t.TempDir()
			_, read := ReadQuestionFile(writeRaw(t, dir, f))
			written := WriteQuestionFile(filepath.Join(dir, "written.json"), f)
			for _, err := range []error{read, written} {
				if err == nil || !strings.Contains(err.Error(), row.says) || commitText.MatchString(err.Error()) {
					t.Fatalf("refusal %v; want one saying %q that names no commit", err, row.says)
				}
			}
		})
	}
	answers := []struct {
		name, says string
		change     func(*AnswerFile)
	}{
		{"base", "Listing[0].Base is no full commit SHA", func(f *AnswerFile) { f.Listing[0].Base = "b" }},
		{"protected", "Listing[1].Answer.question.protected is no full commit SHA", func(f *AnswerFile) { f.Listing[1].Answer.Question.Protected = "p" }},
		{"method", "Listing[1].Answer is of method 0", func(f *AnswerFile) { f.Listing[1].Answer.Method = 0 }},
		{"repeated", "Listing[1] repeats a question at its base", func(f *AnswerFile) { f.Listing[1].Base = f.Listing[0].Base }},
	}
	for _, row := range answers {
		t.Run("answers/"+row.name, func(t *testing.T) {
			t.Parallel()
			f := listedAnswers()
			row.change(&f)
			dir := t.TempDir()
			_, read := ReadAnswerFile(writeRaw(t, dir, f), "acme/repo")
			written := WriteAnswerFile(filepath.Join(dir, "written.json"), f)
			for _, err := range []error{read, written} {
				if err == nil || !strings.Contains(err.Error(), row.says) || commitText.MatchString(err.Error()) {
					t.Fatalf("refusal %v; want one saying %q that names no commit", err, row.says)
				}
			}
		})
	}
	t.Run("one question in both families", func(t *testing.T) {
		t.Parallel()
		f := listedQuestions()
		f.Listing[0].Questions[0] = f.Bases[0].Questions[0]
		if _, err := ReadQuestionFile(writeRaw(t, t.TempDir(), f)); err != nil {
			t.Fatalf("a question listed in Bases and Listing at one base was refused: %v", err)
		}
	})
}

// Not parallel: it lowers the bound every other test of the package reads. The bound counts the
// Listing family beside the others.
func TestFilesCountTheListingAgainstTheBound(t *testing.T) {
	defer func(bound int) { fileEntryBound = bound }(fileEntryBound)
	fileEntryBound = 4
	dir := t.TempDir()
	if _, err := ReadQuestionFile(writeRaw(t, dir, questionFile())); err != nil {
		t.Fatalf("a questions file of 4 entries, at the bound, was refused: %v", err)
	}
	_, read := ReadQuestionFile(writeRaw(t, t.TempDir(), listedQuestions()))
	written := WriteQuestionFile(filepath.Join(dir, "questions.json"), listedQuestions())
	for _, err := range []error{read, written} {
		if err == nil || !strings.Contains(err.Error(), "holds 6 questions, more than the 4 one file holds") {
			t.Fatalf("a questions file past the bound by its Listing was not refused: %v", err)
		}
	}
	_, read = ReadAnswerFile(writeRaw(t, t.TempDir(), listedAnswers()), "acme/repo")
	written = WriteAnswerFile(filepath.Join(dir, "answers.json"), listedAnswers())
	for _, err := range []error{read, written} {
		if err == nil || !strings.Contains(err.Error(), "holds 5 answers, more than the 4 one file holds") {
			t.Fatalf("an answers file past the bound by its Listing was not refused: %v", err)
		}
	}
}
