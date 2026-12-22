package shellword

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWordReadsBackAsItself(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"plain-word_1.0:a@b/c", "", "two words", "it's", "$HOME; printf unexpected"} {
		word := Word(in)
		out, err := exec.Command("sh", "-c", `set -- `+word+`; [ "$#" -eq 1 ] && printf '%s' "$1"`).Output()
		if err != nil {
			t.Fatalf("sh reading %q: %v", word, err)
		}
		if string(out) != in {
			t.Errorf("sh read %q as %q, want %q", word, out, in)
		}
	}
}

func TestCommandQuotesEachWordAfterThePrefix(t *testing.T) {
	t.Parallel()
	const account = "operator@example.test"
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\000' \"$CLOUDSDK_CORE_ACCOUNT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "agent-secrets"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	words := []string{"secret", "show", "MY KEY", "$HOME", ""}
	cmd := exec.Command("sh", "-c", Command("CLOUDSDK_CORE_ACCOUNT="+account+" ", words...))
	cmd.Env = append(os.Environ(), "PATH="+dir, "HOME=/test-home")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run composed command: %v", err)
	}
	want := append([]string{account}, words...)
	if got := strings.Split(string(out), "\x00"); !slices.Equal(got, append(want, "")) {
		t.Errorf("command passed environment and arguments %q, want %q", got, want)
	}
}
