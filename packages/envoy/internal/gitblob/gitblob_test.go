package gitblob

import (
	"io"
	"slices"
	"strings"
	"testing"
)

const (
	first  = "1111111111111111111111111111111111111111"
	second = "2222222222222222222222222222222222222222"
)

// answering stands in for the git Read runs: it fails the test unless Read runs one
// git cat-file --batch with each of ids on its own line of standard input, and answers out.
func answering(t *testing.T, ids []string, out string) func(io.Reader, ...string) ([]byte, error) {
	return func(stdin io.Reader, args ...string) ([]byte, error) {
		t.Helper()
		if want := []string{"cat-file", "--batch"}; !slices.Equal(args, want) {
			t.Fatalf("Read ran git %q, want git %q", args, want)
		}
		in, err := io.ReadAll(stdin)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Join(ids, "\n") + "\n"; string(in) != want {
			t.Fatalf("Read gave git cat-file --batch %q, want %q", in, want)
		}
		return []byte(out), nil
	}
}

func TestReadAnswersEachBlobInTheOrderAsked(t *testing.T) {
	t.Parallel()
	ids := []string{second, first}
	texts, err := Read(answering(t, ids, second+" blob 3\ntwo\n"+first+" blob 0\n\n"), []string{"b", "a"}, ids)
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{string(texts[0]), string(texts[1])}; !slices.Equal(got, []string{"two", ""}) {
		t.Fatalf("Read answered %q, want [two, an empty text]", got)
	}
}

// Each text is part of git's one answer: an append to it writes past its end, over the next text,
// unless the text is capped at its own length.
func TestAnAppendToOneTextLeavesTheNextAsGitWroteIt(t *testing.T) {
	t.Parallel()
	ids := []string{first, second}
	texts, err := Read(answering(t, ids, first+" blob 3\none\n"+second+" blob 3\ntwo\n"), []string{"a", "b"}, ids)
	if err != nil {
		t.Fatal(err)
	}
	texts[0] = append(texts[0], strings.Repeat("x", len("\n"+second+" blob 3\ntwo"))...)
	if string(texts[1]) != "two" {
		t.Fatalf("after an append to the first text, the second is %q, want two", texts[1])
	}
}

func TestReadOfNoBlobsRunsNoGit(t *testing.T) {
	t.Parallel()
	texts, err := Read(func(io.Reader, ...string) ([]byte, error) {
		t.Fatal("Read of no blobs ran git")
		return nil, nil
	}, nil, nil)
	if err != nil || texts != nil {
		t.Fatalf("Read of no blobs answered %q, %v; want nothing", texts, err)
	}
}

// Read refuses, whole, an answer of git's that is not the blob asked for followed by the newline
// git writes after it, and its error names the file whose blob it is.
func TestReadRefusesAnAnswerThatIsNotTheBlobAskedFor(t *testing.T) {
	t.Parallel()
	const name = "migrations/03.up.sql"
	for _, row := range []struct{ name, out string }{
		{"a header that names another object", second + " blob 3\none\n"},
		{"a missing object", first + " missing\n"},
		{"a type that is not blob", first + " tree 3\none\n"},
		{"a size that is no number", first + " blob none\n\n"},
		{"a negative size", first + " blob -1\none\n"},
		{"no newline after the content", first + " blob 3\none!"},
		{"an answer that ends inside the content", first + " blob 9\none\n"},
		{"an answer that ends inside the header", first + " blob 3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ids := []string{first}
			texts, err := Read(answering(t, ids, row.out), []string{name}, ids)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("Read of git's answer %q answered %q, %v; want an error naming %s", row.out, texts, err, name)
			}
			if texts != nil {
				t.Fatalf("Read refused git's answer %q and answered texts %q, want none", row.out, texts)
			}
		})
	}
}
