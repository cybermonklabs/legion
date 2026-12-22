package docs

// INFRA-7437 throwaway, never committed: main's whole answer to the two planted near-bound uploads
// of the head's unreadable-block row (testdata/zz_planted_upload_<crafted>.md, which the head's
// plantedUpload wrote), each uploaded into a document seeded "Start.\n" as the head's uploadAnswer
// uploads it (Join, ReplaceText, Commit), and written with the sha256 of the file's bytes, by the
// row's name, as JSON to the file ZZ_MAIN_UPLOAD_ANSWERS names (zz_mainholds.sh), which the head's
// row reads through SPELLINGJOB_MAIN_UPLOAD_ANSWERS.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// zzUploadAnswer is main's whole answer to one upload: the markdown it stored, or the whole text of
// the error the upload's ReplaceText or its commit answered.
type zzUploadAnswer struct {
	SHA256 string `json:"sha256"`
	Stored string `json:"stored"`
	Error  string `json:"error"`
}

// zzUploadTry uploads markdown into artifactID as one try of an upload request.
func zzUploadTry(t *testing.T, service *Service, artifactID, markdown string) zzUploadAnswer {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	answer, err := service.ReplaceText(joined, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}, nil)
	if err == nil {
		err = ledger.Commit(ctx)
	}
	if err != nil {
		return zzUploadAnswer{Error: err.Error()}
	}
	return zzUploadAnswer{Stored: answer.Markdown}
}

func TestZZMainUploadAnswers(t *testing.T) {
	out := os.Getenv("ZZ_MAIN_UPLOAD_ANSWERS")
	if out == "" {
		t.Fatal("ZZ_MAIN_UPLOAD_ANSWERS names no file to write main's answers to")
	}
	answers := map[string]zzUploadAnswer{}
	for _, crafted := range []int{25, 40} {
		raw, err := os.ReadFile(fmt.Sprintf("testdata/zz_planted_upload_%d.md", crafted))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		service, artifactID := zzService(t)
		seedServiceText(t, service, artifactID, "Start.\n")
		settleBrowserWrite(t, service, artifactID)
		answer := zzUploadTry(t, service, artifactID, string(raw))
		answer.SHA256 = hex.EncodeToString(sum[:])
		answers[fmt.Sprintf("crafted=%d", crafted)] = answer
		fmt.Printf("ZZMAIN upload-answer crafted=%d sha256=%s stored_len=%d error=%q\n", crafted, answer.SHA256, len(answer.Stored), answer.Error)
	}
	encoded, err := json.MarshalIndent(answers, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
}
