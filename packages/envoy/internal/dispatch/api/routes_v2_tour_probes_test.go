package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func projectScopedMissingProblem(t *testing.T, missing, existing *httptest.ResponseRecorder) string {
	t.Helper()
	if code, _ := refusalOf(t, missing); missing.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() {
		return fmt.Sprintf("a key of no project answered %d %s, want 403 %s", missing.Code, missing.Body.String(), apicode.ProjectScope.Name())
	}
	if existing.Code != missing.Code || existing.Body.String() != missing.Body.String() {
		return fmt.Sprintf("an existing key of another project answered %d %s, and a key of no project %d %s: the answers tell which keys exist",
			existing.Code, existing.Body.String(), missing.Code, missing.Body.String())
	}
	return ""
}

type dpopProof struct {
	JTI string
	HTU string
}

func dpopProofOf(t *testing.T, sending *http.Request) (dpopProof, bool) {
	t.Helper()
	header := sending.Header.Get("DPoP")
	if header == "" {
		return dpopProof{}, false
	}
	parts := strings.Split(header, ".")
	if len(parts) != 3 {
		t.Fatalf("the DPoP header is no compact JWT: %q", header)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode the DPoP proof's claims: %v", err)
	}
	var claims struct {
		JTI string `json:"jti"`
		HTU string `json:"htu"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.JTI == "" {
		t.Fatalf("read the DPoP proof's claims %s: %v", payload, err)
	}
	return dpopProof{JTI: claims.JTI, HTU: claims.HTU}, true
}

func dpopProofRows(t *testing.T, database *store.Store) map[dpopProof]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select jti, htu from dpop_proofs`)
	if err != nil {
		t.Fatalf("read dpop_proofs: %v", err)
	}
	proofs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dpopProof, error) {
		var proof dpopProof
		return proof, row.Scan(&proof.JTI, &proof.HTU)
	})
	if err != nil {
		t.Fatalf("read dpop_proofs: %v", err)
	}
	held := make(map[dpopProof]bool, len(proofs))
	for _, proof := range proofs {
		held[proof] = true
	}
	return held
}

func sessionOwnerRows(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select session_id || ' ' || login from session_owners`)
	if err != nil {
		t.Fatalf("read session_owners: %v", err)
	}
	ties, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read session_owners: %v", err)
	}
	held := make(map[string]bool, len(ties))
	for _, tie := range ties {
		held[tie] = true
	}
	return held
}

// ageTokenUses puts every personal token's last use more than a minute back and drops the tokens'
// entries from the identity cache, so the next request that presents a token looks it up and stamps
// its use (lookUpPersonalToken), as each one does on a tour slow enough to pass that minute.
func ageTokenUses(t *testing.T, tour *routeTour) {
	t.Helper()
	rows, err := tour.database.Pool.Query(context.Background(), `
		with writing as (
			update agent_tokens set last_used_at = now() - interval '2 minutes' returning id::text
		), reading as (
			update agent_read_tokens set last_used_at = now() - interval '2 minutes' returning id::text
		)
		select id from writing union all select id from reading`)
	if err != nil {
		t.Fatalf("age the tokens' last use: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the aged tokens: %v", err)
	}
	for _, id := range ids {
		tour.served.deps.IdentityCache.ForgetToken(id)
	}
}

func refusedWriteProblems(before, after map[string]string, proofsBefore, proofsAfter map[dpopProof]bool, ownersBefore, ownersAfter map[string]bool, proof dpopProof, carried bool, wantTie string) []string {
	var problems []string
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if table != "dpop_proofs" && table != "session_owners" && before[table] != after[table] {
			problems = append(problems, "changed table "+table)
		}
	}
	var added []dpopProof
	for held := range proofsAfter {
		if !proofsBefore[held] {
			added = append(added, held)
		}
	}
	for held := range proofsBefore {
		if !proofsAfter[held] {
			problems = append(problems, fmt.Sprintf("removed the proof %+v from dpop_proofs", held))
		}
	}
	var tied []string
	for tie := range ownersAfter {
		if !ownersBefore[tie] {
			tied = append(tied, tie)
		}
	}
	for tie := range ownersBefore {
		if !ownersAfter[tie] {
			problems = append(problems, fmt.Sprintf("removed the tie %q from session_owners", tie))
		}
	}
	switch {
	case wantTie == "" && len(tied) != 0:
		problems = append(problems, fmt.Sprintf("added %v to session_owners for a request whose token ties no session", tied))
	case len(tied) > 1 || (len(tied) == 1 && tied[0] != wantTie):
		problems = append(problems, fmt.Sprintf("added %v to session_owners, want at most this request's session's tie %q", tied, wantTie))
	}
	rowsBefore, beforeRead := fingerprintRows(before["session_owners"])
	rowsAfter, afterRead := fingerprintRows(after["session_owners"])
	switch {
	case !beforeRead || !afterRead:
		problems = append(problems, fmt.Sprintf("could not read session_owners' row count from the fingerprints %q and %q", before["session_owners"], after["session_owners"]))
	case rowsAfter-rowsBefore != len(tied):
		problems = append(problems, fmt.Sprintf("session_owners went from %d to %d rows for %d new ties %v: a row repeats a tie it held already", rowsBefore, rowsAfter, len(tied), tied))
	}
	switch {
	case carried && (len(added) != 1 || added[0] != proof):
		problems = append(problems, fmt.Sprintf("added %v to dpop_proofs, want exactly this request's proof %+v", added, proof))
	case !carried && len(added) != 0:
		problems = append(problems, fmt.Sprintf("added %v to dpop_proofs for a request that carried no proof", added))
	}
	return problems
}

func fingerprintRows(fingerprint string) (int, bool) {
	count, _, found := strings.Cut(fingerprint, ":")
	if !found {
		return 0, false
	}
	rows, err := strconv.Atoi(count)
	return rows, err == nil
}
