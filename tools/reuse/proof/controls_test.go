package proof

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func plantAndBuild(t *testing.T, edit func(core string) string) error {
	t.Helper()
	dir := t.TempDir()
	if err := MaterializeSources(dir); err != nil {
		t.Fatalf("MaterializeSources: %v", err)
	}
	corePath := filepath.Join(dir, "Core.lean")
	data, err := os.ReadFile(corePath)
	if err != nil {
		t.Fatalf("read Core.lean: %v", err)
	}
	planted := edit(string(data))
	if planted == string(data) {
		t.Fatal("control edit changed nothing: the planted text was not found")
	}
	if err := os.WriteFile(corePath, []byte(planted), 0o644); err != nil {
		t.Fatalf("write Core.lean: %v", err)
	}
	_, err = Build(t.Context(), dir, dir)
	return err
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func TestControlSorry(t *testing.T) {
	err := plantAndBuild(t, func(core string) string {
		return strings.Replace(core, "    rw [ih (w q) ht]", "    sorry", 1)
	})
	if err == nil {
		t.Fatal("checker passed with a sorry planted in the proof of reuse_sound")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "sorry") {
		t.Fatalf("checker failed but not for sorry: %v", err)
	}
	t.Logf("sorry control failed the checker: %s", firstLine(err.Error()))
}

func TestControlHonestRestated(t *testing.T) {
	err := plantAndBuild(t, func(core string) string {
		c := strings.Replace(core,
			"rec.complete = true → ∃ w, u.run w = (rec.result, rec.reads)",
			"rec.complete = true → ∃ w, (rec.result, rec.reads) = u.run w", 1)
		c = strings.Replace(c, "simpa [hrun] using hq", "simpa [← hrun] using hq", 1)
		c = strings.Replace(c, "rw [this, hrun]", "rw [this, ← hrun]", 1)
		return c
	})
	if err == nil {
		t.Fatal("checker passed with the definition of a truthful record restated")
	}
	if !strings.Contains(err.Error(), "Pin.lean") {
		t.Fatalf("checker failed but did not name Pin.lean: %v", err)
	}
	t.Logf("Honest-restatement control failed the checker: %s", firstLine(err.Error()))
}
