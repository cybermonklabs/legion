package envoylogin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/loginwire"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

// PathRoutes are the routes of loginwire, answered from paths and by its rules. They take whoever asks: who may ask is
// for the server around them to judge.
func PathRoutes(paths natslogin.Paths, log *slog.Logger) http.Handler {
	stored, serves := paths.Standing(paths.Store.Stored), paths.Standing(paths.Store.Serves)
	mux := http.NewServeMux()
	mux.Handle("POST "+loginwire.TellPath, question(log, "store and read a session's mail path for a token",
		func(ctx context.Context, asked loginwire.TokenRequest) (loginwire.Told, error) {
			told, err := paths.Tell(ctx, sessionpath.TokenRequest(asked))
			return loginwire.Told(told), err
		}))
	mux.Handle("POST "+loginwire.StoredPath, question(log, "read a session's stored mail path",
		func(ctx context.Context, asked loginwire.Login) (loginwire.Standing, error) {
			read := stored
			if asked.Serves {
				read = serves
			}
			standing, err := read(ctx, asked.Login())
			return loginwire.Standing(standing), err
		}))
	mux.Handle("POST "+loginwire.DiffersPath, question(log, "read the list of projects that a session holds",
		func(ctx context.Context, asked loginwire.List) (loginwire.Parts, error) {
			differs, err := paths.ListDiffers(ctx, asked.Session, asked.List())
			return loginwire.Parts{Differs: differs}, err
		}))
	return mux
}

func question[Q, A any](log *slog.Logger, does string, read func(context.Context, Q) (A, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var asked Q
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, loginwire.MaxBytes)).Decode(&asked); err != nil {
			writeAnswer(w, http.StatusBadRequest, loginwire.Refusal{
				Code: "INVALID_REQUEST", Error: fmt.Sprintf("the question is no JSON object of at most %d bytes", loginwire.MaxBytes),
			})
			return
		}
		answer, err := read(r.Context(), asked)
		if err != nil {
			if r.Context().Err() == nil {
				log.Error("envoy-login: "+does+" failed", "error", err)
			}
			writeAnswer(w, http.StatusServiceUnavailable, loginwire.Refusal{
				Code: "DATABASE_UNAVAILABLE", Error: does + " failed: a dependency the program needs is unavailable",
			})
			return
		}
		writeAnswer(w, http.StatusOK, loginwire.Answered[A]{Answer: &answer})
	}
}

func writeAnswer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
