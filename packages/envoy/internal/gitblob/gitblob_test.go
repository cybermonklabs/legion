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

func TestReadWithMissingKeepsTheOtherBlob(t *testing.T) {
	t.Parallel()
	ids := []string{first, second}
	texts, err := Read(answering(t, ids, first+" missing\n"+second+" blob 0\n\n"), []string{"missing", "empty"}, ids, AllowMissing)
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 2 || texts[0] != nil || texts[1] == nil || len(texts[1]) != 0 {
		t.Fatalf("Read answered %#v, want a missing blob followed by an empty blob", texts)
	}
}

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
		{"output after the blob asked for", first + " blob 3\none\n" + second + " blob 3\ntwo\n"},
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
