package api

import (
	"context"
	"net/http"
)

// readCommentArtifact reads a comment's artifact key, which may be empty.
// corpus+: mapping/admitted-judge-reads-row-keyed-from-its-read
func readCommentArtifact(ctx context.Context, comment string) (string, error) {
	var artifact string
	err := rowPool.QueryRow(ctx, "select coalesce(artifact, '') from comments where id = $1", comment).Scan(&artifact)
	return artifact, err
}

// readArtifactName reads the artifact a comment names, keyed from the comment's own row.
// corpus: mapping/admitted-judge-reads-row-keyed-from-its-read
func readArtifactName(ctx context.Context, artifact string) (string, error) {
	var name string
	err := rowPool.QueryRow(ctx, "select name from artifacts where id = $1", artifact).Scan(&name)
	return name, err
}

func (s *server) handleCommentArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := readCommentArtifact(r.Context(), r.Header.Get("Comment"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	name := ""
	if artifact != "" {
		if name, err = readArtifactName(r.Context(), artifact); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, name)
}

// The judge reads the comment, then the artifact keyed from it, under the handler's condition.
// corpus+: mapping/admitted-judge-reads-row-keyed-from-its-read
func (s *server) judgeCommentArtifact(input string) (*ruleAtCall, error) {
	artifact, err := readCommentArtifact(context.Background(), input)
	if err != nil {
		return nil, err
	}
	if artifact != "" {
		if _, err := readArtifactName(context.Background(), artifact); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// The same keyed read where the judge reads only the comment: the artifact's 404 is not reached.
// corpus: mapping/judge-skips-row-keyed-from-its-read
func readArtifactTitle(ctx context.Context, artifact string) (string, error) {
	var title string
	err := rowPool.QueryRow(ctx, "select title from artifacts where id = $1", artifact).Scan(&title)
	return title, err
}

func (s *server) handleCommentArtifactTitle(w http.ResponseWriter, r *http.Request) {
	artifact, err := readCommentArtifact(r.Context(), r.Header.Get("Comment"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	title := ""
	if artifact != "" {
		if title, err = readArtifactTitle(r.Context(), artifact); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, title)
}

func (s *server) judgeCommentArtifactTitle(input string) (*ruleAtCall, error) {
	if _, err := readCommentArtifact(context.Background(), input); err != nil {
		return nil, err
	}
	return nil, nil
}
