package artifactcmd

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

type spellingGolden struct {
	Spelling []struct {
		Name   string `json:"name"`
		Given  string `json:"given"`
		Stored string `json:"stored"`
		Upload string `json:"upload"`
		Result struct {
			Sent      *string  `json:"sent"`
			Reordered []string `json:"reordered"`
			Refusal   *string  `json:"refusal"`
		} `json:"result"`
	} `json:"spelling"`
	Names []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"names"`
}

func readSpellingGolden(t *testing.T) spellingGolden {
	t.Helper()
	body, err := os.ReadFile("testdata/stored_spelling.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden spellingGolden
	if err := json.Unmarshal(body, &golden); err != nil {
		t.Fatal(err)
	}
	return golden
}

func TestStoredUploadMatchesTypeScript(t *testing.T) {
	golden := readSpellingGolden(t)
	if len(golden.Spelling) < 30 {
		t.Fatalf("golden file holds %d cases", len(golden.Spelling))
	}
	for _, c := range golden.Spelling {
		t.Run(c.Name, func(t *testing.T) {
			got := storedUpload(c.Given, c.Stored, c.Upload)
			if c.Result.Refusal != nil {
				if got.refusal != *c.Result.Refusal {
					t.Fatalf("refusal:\n got %q\nwant %q", got.refusal, *c.Result.Refusal)
				}
				return
			}
			if got.refusal != "" {
				t.Fatalf("refused %q, want sent %q", got.refusal, *c.Result.Sent)
			}
			if got.sent != *c.Result.Sent || !slices.Equal(got.reordered, c.Result.Reordered) {
				t.Fatalf("got sent %q reordered %q, want sent %q reordered %q", got.sent, got.reordered, *c.Result.Sent, c.Result.Reordered)
			}
		})
	}
}

func TestUploadTypeFromMatchesTypeScript(t *testing.T) {
	for _, c := range readSpellingGolden(t).Names {
		if got := uploadTypeFrom(c.Name); got != c.Type {
			t.Errorf("uploadTypeFrom(%q) = %q, want %q", c.Name, got, c.Type)
		}
	}
}
