package testrepo

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func unsetenv(t *testing.T, key string) {
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}

func plantedHome(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	unsetenv(t, "XDG_CONFIG_HOME")
	unsetenv(t, "GOENV")
	unsetenv(t, "JJ_CONFIG")
	repos := filepath.Join(home, ".config", "jj", "repos")
	if err := os.MkdirAll(filepath.Join(repos, "planted"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home, repos
}

func TestRunKeepsJJsCloneConfigurationOutOfThePersonsDirectory(t *testing.T) {
	RequireJJ(t)
	_, plantedRepos := plantedHome(t)
	var config string
	var made []string
	code := run(func() int {
		config = os.Getenv("XDG_CONFIG_HOME")
		src := Init(t, map[string]string{"a.txt": "a\n"})
		ws := filepath.Join(t.TempDir(), "ws")
		JJ(t, filepath.Dir(ws), "git", "clone", src, ws)
		log := exec.Command("jj", "log", "--no-graph", "-r", "@", "-T", "commit_id")
		log.Dir = ws
		if _, err := TryCommand(log); err != nil {
			t.Error(err)
		}
		if config != "" {
			made = names(t, filepath.Join(config, "jj", "repos"))
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("run returned %d", code)
	}
	if got := names(t, plantedRepos); !slices.Equal(got, []string{"planted"}) {
		t.Fatalf("after the run the person's jj/repos holds %v, want only the planted entry", got)
	}
	if len(made) == 0 {
		t.Fatalf("UNKNOWN: jj made no entry in the person's jj/repos and none in the run's (XDG_CONFIG_HOME=%q), so this test cannot see where jj keeps a clone's configuration", config)
	}
	if _, err := os.Lstat(config); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the run's configuration directory %s is still there (lstat: %v)", config, err)
	}
}

func TestRunKeepsThePersonsGoEnvAndBunfig(t *testing.T) {
	home, _ := plantedHome(t)
	bunfig := filepath.Join(home, ".bunfig.toml")
	if err := os.WriteFile(bunfig, []byte("[install]\nregistry = \"https://registry.example.invalid/\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	code := run(func() int {
		if got, want := os.Getenv("GOENV"), filepath.Join(config, "go", "env"); got != want {
			t.Errorf("with GOENV unset, the run has GOENV=%q, want the person's go/env %q", got, want)
		}
		link := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), ".bunfig.toml")
		if got, err := os.Readlink(link); err != nil || got != bunfig {
			t.Errorf("%s links to %q (%v), want the person's %s", link, got, err, bunfig)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("run returned %d", code)
	}
	if _, err := os.Stat(bunfig); err != nil {
		t.Errorf("the person's .bunfig.toml is gone after the run: %v", err)
	}

	t.Setenv("GOENV", "off")
	code = run(func() int {
		if got := os.Getenv("GOENV"); got != "off" {
			t.Errorf("with GOENV=off, the run has GOENV=%q", got)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("run returned %d", code)
	}
}
