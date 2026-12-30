package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"mime"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

var scrubWords = []string{
	"alpha", "bravo", "cedar", "delta", "ember", "flint",
	"grove", "haven", "ivory", "juniper", "kelp", "lumen",
	"maple", "nectar", "olive", "pebble", "quartz", "river",
	"slate", "timber", "umber", "velvet", "willow", "zenith",
}

var (
	scrubDispatchLinkRE = regexp.MustCompile(`dispatch://[^\s"'<>)\],;]*`)
	scrubUUIDRE         = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

const (
	copyScrubBatchRows      = 500
	copyScrubEmbeddingBatch = 100
)

func replacePrivateString(src string, seed uint64) string {
	if src == "" {
		return ""
	}
	rng := rand.New(rand.NewPCG(seed^0x9e3779b97f4a7c15, seed+0x517cc1b727220a95))
	lines := strings.Split(src, "\n")
	outLines := make([]string, len(lines))
	for i, line := range lines {
		outLines[i] = replacePrivateLine(line, rng)
	}
	return strings.Join(outLines, "\n")
}

func replacePrivateLine(line string, rng *rand.Rand) string {
	return replaceLine(line, rng, syntheticProseBytes)
}

func replaceLine(line string, rng *rand.Rand, fill func(int, *rand.Rand) string) string {
	if len(line) == 0 {
		return ""
	}
	matches := scrubDispatchLinkRE.FindAllStringIndex(line, -1)
	if len(matches) == 0 {
		return fill(len(line), rng)
	}
	var b strings.Builder
	b.Grow(len(line))
	pos := 0
	for _, m := range matches {
		if m[0] > pos {
			b.WriteString(fill(m[0]-pos, rng))
		}
		b.WriteString(syntheticDispatchLink(m[1]-m[0], rng))
		pos = m[1]
	}
	if pos < len(line) {
		b.WriteString(fill(len(line)-pos, rng))
	}
	return b.String()
}

func syntheticDispatchLink(n int, rng *rand.Rand) string {
	const scheme = "dispatch://"
	if n <= len(scheme) {
		return scheme[:n]
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	rem := n - len(scheme)
	var b strings.Builder
	b.Grow(n)
	b.WriteString(scheme)
	b.WriteByte('p')
	for i := 1; i < rem; i++ {
		b.WriteByte(alphabet[rng.IntN(len(alphabet))])
	}
	return b.String()
}

func syntheticProseBytes(n int, rng *rand.Rand) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(n)
	for b.Len() < n {
		rem := n - b.Len()
		word := scrubWords[rng.IntN(len(scrubWords))]
		if b.Len() > 0 {
			if rem == 1 {
				b.WriteByte('a')
				break
			}
			b.WriteByte(' ')
			rem--
		}
		if len(word) <= rem {
			b.WriteString(word)
		} else {
			b.WriteString(word[:rem])
		}
	}
	return b.String()
}

func syntheticLetters(n int, rng *rand.Rand) string {
	letters := make([]byte, max(n, 0))
	for i := range letters {
		letters[i] = byte('a' + rng.IntN(26))
	}
	return string(letters)
}

func replacePrivateJSON(raw []byte, seed uint64, keep map[string]bool, kept copyKept) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	var val any
	if err := json.Unmarshal(raw, &val); err != nil {
		return json.Marshal(replacePrivateString(string(raw), seed))
	}
	seq := seed
	scrubbed := scrubJSONIn(val, "", "", keep, kept, &seq)
	return json.Marshal(scrubbed)
}

func scrubJSONValue(v any, field string, seed *uint64) any {
	return scrubJSONIn(v, field, field, nil, copyKept{}, seed)
}

func scrubJSONIn(v any, path, field string, keep map[string]bool, kept copyKept, seed *uint64) any {
	if field == "tasks" && kept.fields["role"].Values != nil {
		if tasks, ok := copyPlanTaskRoles(v, kept.seed); ok {
			return tasks
		}
	}
	switch x := v.(type) {
	case string:
		for _, name := range []string{path, field} {
			if out, ok := kept.value(name, x); ok {
				return out
			}
		}
		top, _, _ := strings.Cut(path, ".")
		if kept.paths[top] || kept.paths[path] {
			return x
		}
		if structuralJSONString(field, x) || (keep[path] && scrubIssueKeyRE.MatchString(x)) {
			return x
		}
		*seed++
		return replacePrivateString(x, *seed)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = scrubJSONIn(elem, path, field, keep, kept, seed)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			child := k
			if path != "" {
				child = path + "." + k
			}
			out[k] = scrubJSONIn(x[k], child, k, keep, kept, seed)
		}
		return out
	default:
		return v
	}
}

var copyIssueReferences = map[string]bool{
	"parent": true, "blocked_by": true, "needs": true, "priority_from": true, "ancestors": true,
	"components.inherited_from": true, "forced.past": true,
}

var copyIssueStateTypes = asof.IssueStateTypes()

func issueReferencesKept(table, col, eventType string) map[string]bool {
	if table == "events" && col == "payload" && slices.Contains(copyIssueStateTypes, eventType) {
		return copyIssueReferences
	}
	if (table == "legion_current" || table == "legion_observations") && eventType == legion.FieldTree {
		return map[string]bool{"": true}
	}
	return nil
}

var copyEventPaths = func() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for eventType, names := range map[string][]string{
		"check.state_changed":        {"repo", "head", "checks", "check", "results", "reason", "ci_case"},
		"step.recorded":              {"changed"},
		"plan.recorded":              {"changed"},
		"issue.role_holders_changed": {"holders", "previous_holders"},
		"message.created":            {"target", "author.id"},
		"message.answered":           {"target", "author.id"},
		"message.edited":             {"target", "author.id"},
		"message.deleted":            {"target", "author.id", "deleted_by.id"},
		"message.delivery":           {"target", "session_id"},
		"message.accepted":           {"target", "session_id"},
		"message.withdrawn":          {"target", "session_id"},
		"user_agent_state.updated":   {"login", "session_id"},
	} {
		paths := make(map[string]bool, len(names))
		for _, name := range names {
			paths[name] = true
		}
		out[eventType] = paths
	}
	for _, eventType := range copyIssueStateTypes {
		out[eventType] = map[string]bool{"external_links.kind": true}
	}
	for _, eventType := range []string{"step.recorded", "plan.recorded"} {
		for name, attribute := range copyStoreAttributes["workflow_nodes"] {
			if !attribute.Prose {
				out[eventType][name] = true
			}
		}
	}
	return out
}()

var (
	scrubIssueKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)
	scrubDigestRE   = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	scrubNumberRE   = regexp.MustCompile(`^-?[0-9]+$`)
)

func structuralJSONString(field, s string) bool {
	if s == "" {
		return true
	}
	switch f := strings.ToLower(field); {
	case f == "at" || strings.HasSuffix(f, "_at"):
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil
	case f == "id" || f == "ids" || strings.HasSuffix(f, "_id") || strings.HasSuffix(f, "_ids"):
		return scrubUUIDRE.MatchString(s) || scrubIssueKeyRE.MatchString(s) || scrubNumberRE.MatchString(s)
	case f == "key" || f == "issue" || strings.HasSuffix(f, "_key") || strings.HasSuffix(f, "_keys"):
		return scrubIssueKeyRE.MatchString(s)
	case strings.HasSuffix(f, "sha") || strings.HasSuffix(f, "sha256") || strings.HasSuffix(f, "commit"):
		return scrubDigestRE.MatchString(s)
	}
	return false
}

var (
	copyHandoffPhases      = []string{"plan", "implement", "test", "review"}
	copyDocumentRoles      = []string{"verification", "plan"}
	copyRoles              = slices.Concat(legionclaim.Roles, []string{contracts.AssigneeAcceptanceRole, "joiner"}, copyDocumentRoles)
	copyInteractionSources = []string{graphstore.SourceGoingRequests, graphstore.InteractionSourceAgentRun}
)

type copyKept struct {
	fields map[string]copyKeptField
	seed   uint64
	paths  map[string]bool
}

func (k copyKept) value(field, s string) (string, bool) {
	f, ok := k.fields[field]
	switch {
	case !ok:
		return "", false
	case f.MediaType:
		return copyMediaType(s)
	case len(f.Values) == 0 || slices.Contains(f.Values, s):
		return s, true
	}
	return copyWordImage(s, k.seed, f.Values), true
}

func copyMediaType(s string) (string, bool) {
	mediaType, _, err := mime.ParseMediaType(s)
	return mediaType, err == nil && strings.Contains(mediaType, "/")
}

func copyWordImage(word string, seed uint64, values []string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d", seed))
	rng := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
	order := rng.Perm(26)
	var letters [26]byte
	for i, from := range order {
		letters[from] = byte(order[(i+1)%len(order)])
	}
	image := []byte(word)
	for range 26 {
		for i, c := range image {
			switch {
			case c >= '0' && c <= '9':
				image[i] = '0' + (c-'0'+1+byte(seed%9))%10
			case c >= 'a' && c <= 'z':
				image[i] = 'a' + letters[c-'a']
			case c >= 'A' && c <= 'Z':
				image[i] = 'A' + letters[c-'A']
			case c >= 0x80:
				image[i] = 'a' + letters[c%26]
			}
		}
		if out := string(image); !slices.Contains(values, out) && (out != "controller" || !slices.Equal(values, copyRoles)) {
			return out
		}
	}
	return word
}

func resolvePrivateProjects(ctx context.Context, pool *store.Pool, explicit []string) ([]string, error) {
	seen := map[string]bool{}
	for _, k := range explicit {
		k = strings.TrimSpace(k)
		if k != "" {
			seen[k] = true
		}
	}
	rows, err := pool.Query(ctx, `select p.key from public.projects p where `+store.HiddenProjectSQL+` order by p.key`)
	if err != nil {
		return nil, fmt.Errorf("list private projects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("scan private project key: %w", err)
		}
		seen[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

func scrubPrivateData(ctx context.Context, database *store.Store, explicitPrivate []string, seedBase uint64, checkpoint *copyScrubCheckpoint) ([]string, *copyPrivateIDs, error) {
	if err := setKeyTriggers(ctx, database.Pool, false); err != nil {
		return nil, nil, err
	}
	if renamed, resumed, err := checkpoint.resume(ctx, database); err != nil {
		return nil, nil, err
	} else if resumed {
		if err := finishPrivateData(ctx, database, renamed, seedBase, checkpoint); err != nil {
			return nil, nil, err
		}
		return renamed, &copyPrivateIDs{}, nil
	}
	privateProjects, err := resolvePrivateProjects(ctx, database.Pool, explicitPrivate)
	if err != nil {
		return nil, nil, err
	}

	colTypes, err := loadColumnTypes(ctx, database.Pool)
	if err != nil {
		return nil, nil, err
	}
	if err := emptyStoredKeys(ctx, database.Pool, colTypes, checkpoint); err != nil {
		return nil, nil, err
	}

	if checkpoint != nil {
		if err := keepRosterOfSnapshot(ctx, database.Pool, checkpoint.record.Source.SnapshotTime); err != nil {
			return nil, nil, err
		}
	}

	if err := scrubPrivatePaths(ctx, database.Pool, colTypes, privateProjects, seedBase, checkpoint); err != nil {
		return nil, nil, err
	}

	tables := orderedScrubTables()
	for _, table := range tables {
		rule := copyRules[table]
		rule.TextCols = slices.DeleteFunc(slices.Clone(rule.TextCols), func(col string) bool {
			_, held := colTypes[table][col]
			return !held
		})
		if len(scrubbedTextCols(table, rule)) == 0 {
			continue
		}
		if err := scrubTableTextCols(ctx, database.Pool, table, rule, colTypes[table], privateProjects, seedBase, checkpoint); err != nil {
			return nil, nil, fmt.Errorf("scrub table %s: %w", table, err)
		}
	}
	if err := scrubPrivateJSON(ctx, database.Pool, privateProjects, seedBase, checkpoint); err != nil {
		return nil, nil, err
	}
	if err := keepPrivateKeptCols(ctx, database.Pool, privateProjects, seedBase, checkpoint); err != nil {
		return nil, nil, err
	}
	if err := keepPrivateRoleNames(ctx, database.Pool, privateProjects, seedBase, checkpoint); err != nil {
		return nil, nil, err
	}
	if err := scrubPrivateValueTuples(ctx, database.Pool, colTypes, privateProjects, seedBase, checkpoint); err != nil {
		return nil, nil, err
	}
	repos, err := scrubPrivateRepositories(ctx, database, privateProjects, seedBase, checkpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("replace private repositories: %w", err)
	}
	if err := truncateNonKeptTables(ctx, database.Pool, "route_roster", "route_roster_session_projects"); err != nil {
		return nil, nil, fmt.Errorf("truncate omit/derived/cache tables: %w", err)
	}
	ids, err := scrubPrivateIDs(ctx, database, privateProjects, repos, seedBase, checkpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("replace the private words of id, key and meta-text columns: %w", err)
	}
	if err := finishPrivateData(ctx, database, ids.renamedKeys(privateProjects), seedBase, checkpoint); err != nil {
		return nil, nil, err
	}
	return privateProjects, ids, nil
}

func keepRosterOfSnapshot(ctx context.Context, pool *store.Pool, snapshot time.Time) error {
	if _, err := pool.Exec(ctx, `update route_roster set expires_at = 'infinity' where expires_at > $1`, snapshot); err != nil {
		return fmt.Errorf("keep the listener's answer that was live at the source's snapshot: %w", err)
	}
	return nil
}

func finishPrivateData(ctx context.Context, database *store.Store, renamed []string, seedBase uint64, checkpoint *copyScrubCheckpoint) error {
	if done, err := checkpoint.stage(ctx, copyScrubFinished, nil); err != nil || done {
		return err
	}
	if err := graphstore.RewriteCopiedRunFrames(ctx, database.Pool, renamed); err != nil {
		return fmt.Errorf("keep the copied frame projections identical: %w", err)
	}
	if err := recomputePrivateSearchTextVersions(ctx, database.Pool, renamed); err != nil {
		return fmt.Errorf("recompute private search_text_versions.search: %w", err)
	}
	if err := rebuildPrivateDeltaSearch(ctx, database.Pool, renamed); err != nil {
		return err
	}

	if err := scrubPrivateEmbeddings(ctx, database.Pool, renamed, seedBase); err != nil {
		return fmt.Errorf("scrub private embeddings: %w", err)
	}

	if err := reseedPrivateDocuments(ctx, database, renamed); err != nil {
		return fmt.Errorf("reseed private document rooms: %w", err)
	}

	if err := fixOwedSettles(ctx, database.Pool); err != nil {
		return err
	}
	if err := forgetProductionSignIns(ctx, database.Pool); err != nil {
		return err
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := truncateNonKeptTablesTx(ctx, tx); err != nil {
		return fmt.Errorf("truncate omit/derived/cache tables: %w", err)
	}
	return checkpoint.commitStage(ctx, tx, copyScrubFinished, nil)
}

// copyOwedToken stands in the copy for each transaction that owes an issue a settle of its check
// states (basis_owed and parent_verification_owed of check_state_serials). The settler clears such a
// number where it is still the one it read, and a later transaction of the copy could be given
// production's. PostgreSQL gives none the number 1.
const copyOwedToken = "'1'::xid8"

func fixOwedSettles(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, `update check_state_serials set
			basis_owed = case when basis_owed is not null then `+copyOwedToken+` end,
			parent_verification_owed = case when parent_verification_owed is not null then `+copyOwedToken+` end
		where basis_owed <> `+copyOwedToken+` or parent_verification_owed <> `+copyOwedToken); err != nil {
		return fmt.Errorf("name the settles production owes by the copy's own token: %w", err)
	}
	return nil
}

func forgetProductionSignIns(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where refresh_token is not null or confirmed_at is not null`); err != nil {
		return fmt.Errorf("forget production's sign-ins: %w", err)
	}
	return nil
}

func keepPrivateKeptCols(ctx context.Context, pool *store.Pool, privateProjects []string, seedBase uint64, checkpoint *copyScrubCheckpoint) error {
	const stage = "kept"
	if done, err := checkpoint.stage(ctx, stage, nil); err != nil || done {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
		return err
	}
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		rule := copyRules[table]
		if len(rule.KeptCols) == 0 {
			continue
		}
		where, err := scrubWhereClause(rule)
		if err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		kept := copyKept{fields: rule.KeptCols, seed: seedBase}
		for _, col := range slices.Sorted(maps.Keys(rule.KeptCols)) {
			rows, err := tx.Query(ctx, fmt.Sprintf(`select t.ctid::text, t.%[1]s from %[2]s t where t.%[1]s is not null and %[3]s`,
				quoteIdent(col), quoteIdent(table), where), privateArgs(where, privateProjects)...)
			if err != nil {
				return fmt.Errorf("read the private values of %s.%s: %w", table, col, err)
			}
			type change struct{ tid, cut string }
			var changes []change
			var tid, held string
			var index uint64
			if _, err := pgx.ForEachRow(rows, []any{&tid, &held}, func() error {
				index++
				cut, ok := kept.value(col, held)
				if !ok {
					cut = replacePrivateString(held, hashScrubSeed(seedBase, table, col, index))
				}
				if cut != held {
					changes = append(changes, change{tid: tid, cut: cut})
				}
				return nil
			}); err != nil {
				return fmt.Errorf("read the private values of %s.%s: %w", table, col, err)
			}
			if len(changes) == 0 {
				continue
			}
			rows, err = tx.Query(ctx, fmt.Sprintf(`select distinct %s from %s where %s is not null`,
				quoteIdent(col), quoteIdent(table), quoteIdent(col)))
			if err != nil {
				return err
			}
			names, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			taken := make(map[string]bool, len(names)+len(changes))
			for _, name := range names {
				taken[name] = true
			}
			for _, c := range changes {
				taken[c.cut] = true
			}
			next := 0
			for index := range changes {
				c := &changes[index]
				parked := ""
				for {
					parked = fmt.Sprintf("copy-%x", next)
					next++
					if !taken[parked] {
						taken[parked] = true
						break
					}
				}
				if err := tx.QueryRow(ctx, fmt.Sprintf(`update %s set %s = $2 where ctid = $1::tid returning ctid::text`,
					quoteIdent(table), quoteIdent(col)), c.tid, parked).Scan(&c.tid); err != nil {
					return fmt.Errorf("park the private values of %s.%s: %w", table, col, err)
				}
			}
			for _, c := range changes {
				if _, err := tx.Exec(ctx, fmt.Sprintf(`update %s set %s = $2 where ctid = $1::tid`,
					quoteIdent(table), quoteIdent(col)), c.tid, c.cut); err != nil {
					return fmt.Errorf("replace the private values of %s.%s: %w", table, col, err)
				}
			}
		}
	}
	return checkpoint.commitStage(ctx, tx, stage, nil)
}

func keepPrivateRoleNames(ctx context.Context, pool *store.Pool, privateProjects []string, seedBase uint64, checkpoint *copyScrubCheckpoint) error {
	const stage = "roles"
	if done, err := checkpoint.stage(ctx, stage, nil); err != nil || done {
		return err
	}
	kept := copyKept{fields: map[string]copyKeptField{"role": copyRoleKept}, seed: seedBase}
	role := func(name string) string {
		out, _ := kept.value("role", name)
		return out
	}
	metricRole := func(name string) string {
		if name == "no_role" {
			return name
		}
		return role(name)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rename := func(table, col, extra string, renamed func(held string) (string, error)) error {
		where, err := scrubWhereClause(copyRules[table])
		if err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`select t.ctid::text, t.%[1]s::text from %[2]s t where %[3]s and %[4]s`,
			quoteIdent(col), quoteIdent(table), extra, where), privateArgs(where, privateProjects)...)
		if err != nil {
			return fmt.Errorf("read the private role names of %s.%s: %w", table, col, err)
		}
		type change struct{ tid, out string }
		var changes []change
		var tid, held string
		if _, err := pgx.ForEachRow(rows, []any{&tid, &held}, func() error {
			out, err := renamed(held)
			if err == nil && out != held {
				changes = append(changes, change{tid, out})
			}
			return err
		}); err != nil {
			return fmt.Errorf("read the private role names of %s.%s: %w", table, col, err)
		}
		if col == "field" {
			for index := range changes {
				c := &changes[index]
				if err := tx.QueryRow(ctx, fmt.Sprintf(`update %s set %s = $2 where ctid = $1::tid returning ctid::text`,
					quoteIdent(table), quoteIdent(col)), c.tid, fmt.Sprintf("copy-role.%d", index)).Scan(&c.tid); err != nil {
					return err
				}
			}
		}
		for _, c := range changes {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`update %s set %s = $2 where ctid = $1::tid`, quoteIdent(table), quoteIdent(col)), c.tid, c.out); err != nil {
				return fmt.Errorf("replace the private role names of %s.%s: %w", table, col, err)
			}
		}
		return nil
	}
	for _, prefix := range []string{legion.ClaimFieldPrefix, legion.InTurnFieldPrefix} {
		field := func(held string) (string, error) {
			return prefix + role(strings.TrimPrefix(held, prefix)), nil
		}
		for _, table := range []string{"legion_current", "legion_observations"} {
			if err := rename(table, "field", "starts_with(t.field, "+sqlLiteral(prefix)+")", field); err != nil {
				return err
			}
		}
	}
	for _, col := range []string{"idle_by_role", "bars", "growth"} {
		if err := rename("issue_facts", col, "jsonb_typeof(t."+quoteIdent(col)+") = 'object'", func(held string) (string, error) {
			var byRole map[string]json.RawMessage
			if err := json.Unmarshal([]byte(held), &byRole); err != nil {
				return "", err
			}
			out := make(map[string]json.RawMessage, len(byRole))
			for name, value := range byRole {
				key := metricRole(name)
				if col == "growth" {
					key = name
					if rest, ok := strings.CutPrefix(name, "bars."); ok {
						part, suffix, _ := strings.Cut(rest, ".")
						key = "bars." + metricRole(part) + "." + suffix
					} else if rest, ok := strings.CutPrefix(name, "idle_by_role."); ok {
						key = "idle_by_role." + metricRole(rest)
					}
				}
				out[key] = value
			}
			encoded, err := json.Marshal(out)
			return string(encoded), err
		}); err != nil {
			return err
		}
	}
	if err := rename("issue_role_session_holders", "claim", "t.claim <> ''", func(held string) (string, error) {
		project, issue, agent, ok := legionclaim.CutClaimToken(held)
		if !ok {
			return held, nil
		}
		return legionclaim.RoleToken(project, issue, role(agent)), nil
	}); err != nil {
		return err
	}
	where, err := scrubWhereClause(copyRules["check_states"])
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select t.ctid::text, t.roles from check_states t where `+where, privateArgs(where, privateProjects)...)
	if err != nil {
		return err
	}
	type roleSet struct {
		tid   string
		roles []string
	}
	var changes []roleSet
	var tid string
	var roles []string
	if _, err := pgx.ForEachRow(rows, []any{&tid, &roles}, func() error {
		out := make([]string, len(roles))
		for i, name := range roles {
			out[i] = role(name)
		}
		changes = append(changes, roleSet{tid, out})
		return nil
	}); err != nil {
		return err
	}
	for _, c := range changes {
		if _, err := tx.Exec(ctx, `update check_states set roles = $2 where ctid = $1::tid`, c.tid, c.roles); err != nil {
			return err
		}
	}
	return checkpoint.commitStage(ctx, tx, stage, nil)
}

func privateArgs(where string, privateProjects []string) []any {
	if strings.Contains(where, "$1") {
		return []any{privateProjects}
	}
	return nil
}

type colTypeInfo struct {
	dataType string
	udtName  string
}

func loadColumnTypes(ctx context.Context, pool *store.Pool) (map[string]map[string]colTypeInfo, error) {
	rows, err := pool.Query(ctx, `
		select table_name, column_name, data_type, udt_name
		from information_schema.columns
		where table_schema = 'public'
	`)
	if err != nil {
		return nil, fmt.Errorf("read information_schema.columns: %w", err)
	}
	defer rows.Close()
	out := map[string]map[string]colTypeInfo{}
	for rows.Next() {
		var tbl, col, dt, udt string
		if err := rows.Scan(&tbl, &col, &dt, &udt); err != nil {
			return nil, err
		}
		if out[tbl] == nil {
			out[tbl] = map[string]colTypeInfo{}
		}
		out[tbl][col] = colTypeInfo{dataType: dt, udtName: udt}
	}
	return out, rows.Err()
}

func orderedScrubTables() []string {
	var first, middle, last []string
	for table, rule := range copyRules {
		if (rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal) || len(rule.TextCols) == 0 {
			continue
		}
		switch table {
		case "artifact_versions":
			first = append(first, table)
		case "issues", "graph_nodes":
			last = append(last, table)
		default:
			middle = append(middle, table)
		}
	}
	slices.Sort(first)
	slices.Sort(middle)
	slices.Sort(last)
	out := make([]string, 0, len(first)+len(middle)+len(last))
	out = append(out, first...)
	out = append(out, middle...)
	for _, t := range last {
		if t == "issues" {
			out = append(out, t)
		}
	}
	for _, t := range last {
		if t != "issues" {
			out = append(out, t)
		}
	}
	return out
}
func scrubWhereClause(rule copyTableRule) (string, error) {
	if strings.TrimSpace(rule.PrivateScrubWhere) != "" {
		return rule.PrivateScrubWhere, nil
	}
	var clauses []string
	if rule.ProjectKeyCol != "" {
		clauses = append(clauses, fmt.Sprintf("t.%s = any($1::text[])", quoteIdent(rule.ProjectKeyCol)))
	}
	if rule.IssueKeyCol != "" {
		col := quoteIdent(rule.IssueKeyCol)
		if rule.ProjectKeyCol == "" {
			clauses = append(clauses, fmt.Sprintf("exists (select 1 from issues i where i.key = t.%s and i.project_key = any($1::text[]))", col))
		}
		clauses = append(clauses, fmt.Sprintf("exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.%s and gn.visibility = 'author')", col))
	}
	if len(clauses) == 0 {
		return "", fmt.Errorf("table has TextCols but no PrivateScrubWhere, ProjectKeyCol, or IssueKeyCol")
	}
	return "(" + strings.Join(clauses, " or ") + ")", nil
}
func quoteIdent(name string) string {
	return pgx.Identifier{name}.Sanitize()
}

func scrubTableTextCols(ctx context.Context, pool *store.Pool, table string, rule copyTableRule, types map[string]colTypeInfo, privateProjects []string, seedBase uint64, checkpoint *copyScrubCheckpoint) error {
	stage := "text:" + table
	if done, err := checkpoint.stage(ctx, stage, nil); err != nil || done {
		return err
	}
	where, err := scrubWhereClause(rule)
	if err != nil {
		return err
	}
	if len(rule.PKCols) == 0 {
		return fmt.Errorf("table %s has TextCols but no PKCols", table)
	}
	textCols := scrubbedTextCols(table, rule)

	selectCols := make([]string, 0, len(rule.PKCols)+len(textCols))
	for _, pk := range rule.PKCols {
		selectCols = append(selectCols, "t."+quoteIdent(pk))
	}
	for _, col := range textCols {
		value := "t." + quoteIdent(col)
		if types[col].udtName == "json" || types[col].udtName == "jsonb" {
			value += "::text"
		}
		selectCols = append(selectCols, value)
	}
	discriminator := map[string]string{"events": "type", "legion_current": "field", "legion_observations": "field"}[table]
	if discriminator != "" {
		selectCols = append(selectCols, "t."+quoteIdent(discriminator))
	}
	selectSQL := fmt.Sprintf("select %s from %s t where %s order by %s",
		strings.Join(selectCols, ", "),
		quoteIdent(table),
		where,
		strings.Join(selectCols[:len(rule.PKCols)], ", "),
	)

	setParts := make([]string, len(textCols))
	for i, col := range textCols {
		setParts[i] = fmt.Sprintf("%s = $%d", quoteIdent(col), i+1)
	}
	if table == "pull_request_heads" {
		var changed []string
		for i, col := range textCols {
			if col == "title" {
				changed = append(changed, fmt.Sprintf("%s is distinct from $%d::text", quoteIdent(col), i+1))
			}
		}
		if len(changed) > 0 {
			setParts = append(setParts, "read_inputs_digest = case when read_inputs_digest is not null and ("+strings.Join(changed, " or ")+") then '' else read_inputs_digest end")
		}
	}
	whereParts := make([]string, len(rule.PKCols))
	for i, pk := range rule.PKCols {
		whereParts[i] = fmt.Sprintf("%s = $%d", quoteIdent(pk), len(textCols)+i+1)
	}
	updateSQL := fmt.Sprintf("update %s set %s where %s",
		quoteIdent(table),
		strings.Join(setParts, ", "),
		strings.Join(whereParts, " and "),
	)
	if table == "pull_request_texts" {
		var changed []string
		for i, col := range textCols {
			if col == "title" || col == "body" {
				changed = append(changed, fmt.Sprintf("%s is distinct from $%d::text", quoteIdent(col), i+1))
			}
		}
		if len(changed) > 0 {
			updateSQL = fmt.Sprintf(`with cleared as (
				update pull_request_heads h set read_inputs_digest = ''
				where h.read_inputs_digest is not null and exists (
					select 1 from pull_request_texts where repo = h.repo and number = h.number and %s and (%s)))
				%s`, strings.Join(whereParts, " and "), strings.Join(changed, " or "), updateSQL)
		}
	}

	rows, err := pool.Query(ctx, selectSQL, privateArgs(where, privateProjects)...)
	if err != nil {
		return fmt.Errorf("select private rows (%s): %w", selectSQL, err)
	}
	defer rows.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	batch := &pgx.Batch{}
	flush := func() error {
		n := batch.Len()
		if n == 0 {
			return nil
		}
		br := tx.SendBatch(ctx, batch)
		for range n {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return fmt.Errorf("update %s: %w", table, err)
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		batch = &pgx.Batch{}
		return nil
	}

	kept := copyKept{fields: rule.KeptJSONFields, seed: seedBase}
	stepRole := copyKept{fields: map[string]copyKeptField{"": copyRoleKept}, seed: seedBase}
	rowIdx := uint64(0)
	for rows.Next() {
		rawVals, err := rows.Values()
		if err != nil {
			return fmt.Errorf("read row values: %w", err)
		}
		pkVals := make([]any, len(rule.PKCols))
		copy(pkVals, rawVals[:len(rule.PKCols)])
		kind := ""
		if discriminator != "" {
			kind, _ = rawVals[len(rule.PKCols)+len(textCols)].(string)
		}
		rowKept := kept
		if discriminator == "type" {
			rowKept.paths = copyEventPaths[kind]
		}
		if discriminator == "field" {
			switch {
			case kind == legion.FieldStepRole:
				rowKept = stepRole
			case kind == legion.FieldPhase || strings.HasPrefix(kind, legion.ClaimFieldPrefix):
				fields := maps.Clone(kept.fields)
				fields[""] = copyKeptField{Why: "a scalar observation of the daemon's phase or claim state"}
				rowKept = copyKept{fields: fields, seed: seedBase}
			}
		}
		newVals := make([]any, len(textCols))
		for i, col := range textCols {
			orig := rawVals[len(rule.PKCols)+i]
			if value, ok := orig.(string); ok && (types[col].udtName == "json" || types[col].udtName == "jsonb") {
				orig = []byte(value)
			}
			if shape := copyJSONShapes[table][col]; shape != nil && orig != nil {
				if newVals[i], err = shape.scrub(orig, types[col], seedBase); err != nil {
					return fmt.Errorf("scrub %s.%s: %w", table, col, err)
				}
				continue
			}
			scrubbed, err := scrubColumnValue(orig, types[col], hashScrubSeed(seedBase, table, col, rowIdx), issueReferencesKept(table, col, kind), rowKept)
			if err != nil {
				return fmt.Errorf("scrub %s.%s: %w", table, col, err)
			}
			if reason, ok := scrubbed.(string); ok && table == "workflow_run_reports" && col == "rating_reason" {
				scrubbed = scrubbedRatingReason(reason)
			}
			newVals[i] = scrubbed
		}
		batch.Queue(updateSQL, append(newVals, pkVals...)...)
		rowIdx++
		if batch.Len() >= copyScrubBatchRows {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if err := flush(); err != nil {
		return err
	}
	return checkpoint.commitStage(ctx, tx, stage, nil)
}

func hashScrubSeed(base uint64, table, col string, rowIdx uint64) uint64 {
	h := sha256.New()
	var buf [16]byte
	binary.LittleEndian.PutUint64(buf[0:8], base)
	binary.LittleEndian.PutUint64(buf[8:16], rowIdx)
	h.Write(buf[:])
	h.Write([]byte(table))
	h.Write([]byte{0})
	h.Write([]byte(col))
	sum := h.Sum(nil)
	return binary.LittleEndian.Uint64(sum[:8])
}

func scrubbedRatingReason(reason string) string {
	return reason[:min(len(reason), contracts.PlanReasonMax)]
}

func scrubColumnValue(orig any, ct colTypeInfo, seed uint64, keep map[string]bool, kept copyKept) (any, error) {
	if orig == nil {
		return nil, nil
	}
	dt := strings.ToLower(ct.dataType)
	udt := strings.ToLower(ct.udtName)

	switch {
	case dt == "array" || strings.HasPrefix(udt, "_"):
		switch arr := orig.(type) {
		case []string:
			out := make([]string, len(arr))
			for i, s := range arr {
				out[i] = replacePrivateString(s, seed+uint64(i)+1)
			}
			return out, nil
		case []any:
			out := make([]string, len(arr))
			for i, elem := range arr {
				if elem == nil {
					continue
				}
				out[i] = replacePrivateString(fmt.Sprint(elem), seed+uint64(i)+1)
			}
			return out, nil
		default:
			return nil, fmt.Errorf("unexpected array Go type %T", orig)
		}
	case dt == "bytea" || udt == "bytea":
		b, ok := orig.([]byte)
		if !ok {
			return nil, fmt.Errorf("unexpected bytea Go type %T", orig)
		}
		return []byte(replacePrivateString(string(b), seed)), nil
	case dt == "json" || dt == "jsonb" || udt == "json" || udt == "jsonb":
		switch v := orig.(type) {
		case []byte:
			scrubbed, err := replacePrivateJSON(v, seed, keep, kept)
			if err != nil {
				return nil, err
			}
			return string(scrubbed), nil
		default:
			seq := seed
			out, err := json.Marshal(scrubJSONIn(v, "", "", keep, kept, &seq))
			if err != nil {
				return nil, err
			}
			return string(out), nil
		}
	default:
		s, ok := orig.(string)
		if !ok {
			s = fmt.Sprint(orig)
		}
		return replacePrivateString(s, seed), nil
	}
}

func scrubPrivateEmbeddings(ctx context.Context, pool *store.Pool, privateProjects []string, seedBase uint64) error {
	rule := copyRules["embeddings"]
	where, err := scrubWhereClause(rule)
	if err != nil {
		return err
	}
	type embRow struct {
		kind         string
		id           string
		hashHex      string
		hasEmbedding bool
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `update embeddings t
		set text_snapshot = issue_embedding_text(i.title, issue_embedding_spec(i.key))
		from issues i
		where t.kind = 'issue' and t.id = i.key and (`+where+`)`, privateProjects); err != nil {
		return fmt.Errorf("refresh private issue embeddings text: %w", err)
	}

	rows, err := tx.Query(ctx, `select t.kind, t.id, t.text_snapshot, (t.embedding is not null) from embeddings t where `+where+` order by t.kind, t.id`, privateProjects)
	if err != nil {
		return fmt.Errorf("select private embeddings: %w", err)
	}
	var list []embRow
	for rows.Next() {
		var kind, id, snapshot string
		var has bool
		if err := rows.Scan(&kind, &id, &snapshot, &has); err != nil {
			rows.Close()
			return err
		}
		sum := sha256.Sum256([]byte(snapshot))
		list = append(list, embRow{kind: kind, id: id, hashHex: hex.EncodeToString(sum[:]), hasEmbedding: has})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(list) == 0 {
		return tx.Commit(ctx)
	}
	batch := &pgx.Batch{}
	flush := func() error {
		n := batch.Len()
		if n == 0 {
			return nil
		}
		br := tx.SendBatch(ctx, batch)
		for range n {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return fmt.Errorf("update private embedding: %w", err)
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		batch = &pgx.Batch{}
		return nil
	}

	for i, r := range list {
		vecText := formatPgVector(stubEmbedVectorOf(fmt.Sprintf("copy-private:%d:%s:%s:%d", seedBase, r.kind, r.id, i)))
		if r.hasEmbedding {
			batch.Queue(`update embeddings set content_hash = $3, embedded_hash = $3, embedding = $4::vector where kind = $1 and id = $2`,
				r.kind, r.id, r.hashHex, vecText)
		} else {
			batch.Queue(`update embeddings set content_hash = $3 where kind = $1 and id = $2`,
				r.kind, r.id, r.hashHex)
		}
		if batch.Len() >= copyScrubEmbeddingBatch {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func formatPgVector(vec []float32) string {
	var b strings.Builder
	b.Grow(len(vec)*10 + 2)
	b.WriteByte('[')
	for i, v := range vec {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(v), 'g', 7, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func recomputePrivateSearchTextVersions(ctx context.Context, pool *store.Pool, privateProjects []string) error {
	rule, ok := copyRules["search_text_versions"]
	if !ok {
		return nil
	}
	where, err := scrubWhereClause(rule)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, fmt.Sprintf(`
		update search_text_versions t
		set search = case t.kind
			when 'issue' then issue_search_vector(t.id, t.body,
				(select %s from public.artifact_versions a
				 where a.artifact_id = t.spec_artifact_id and a.number = t.spec_version))
			else search_vector('', search_text(t.body))
		end
		where %s`, versions.TextOf("a"), where), privateProjects)
	return err
}

func reseedPrivateDocuments(ctx context.Context, database *store.Store, privateProjects []string) error {
	rows, err := database.Pool.Query(ctx, `
		select a.id::text
		from artifacts a
		left join issues i on i.key = a.issue_key
		where a.kind = 'doc'
		  and (
			coalesce(a.project_key, i.project_key) = any($1::text[])
			or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
		  )
		order by a.id
	`, privateProjects)
	if err != nil {
		return fmt.Errorf("list private documents to reseed: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list private documents to reseed: %w", err)
	}
	return reseedDocuments(ctx, database, ids)
}

func reseedOneDocumentRoom(ctx context.Context, pool *store.Pool, persist *docs.PgVersioned, artifactID string, seedUpdate []byte) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := reseedOneDocumentRoomTx(ctx, tx, persist, artifactID, seedUpdate); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func sendCopyBatch(ctx context.Context, tx pgx.Tx, b *pgx.Batch) error {
	br := tx.SendBatch(ctx, b)
	var err error
	for range b.Len() {
		if _, e := br.Exec(); e != nil && err == nil {
			err = e
		}
	}
	if cerr := br.Close(); cerr != nil && err == nil {
		err = cerr
	}
	return err
}

var copyDocumentRoomTables = []string{"doc_updates", "doc_snapshots", "doc_checkpoints"}

func reseedOneDocumentRoomTx(ctx context.Context, tx pgx.Tx, persist *docs.PgVersioned, artifactID string, seedUpdate []byte) error {
	deletes := &pgx.Batch{}
	for _, table := range append(slices.Clone(copyDocumentRoomTables), "doc_settlements_pending") {
		deletes.Queue(`delete from `+quoteIdent(table)+` where artifact_id = $1`, artifactID)
	}
	if err := sendCopyBatch(ctx, tx, deletes); err != nil {
		return err
	}
	ver, err := persist.AppendUpdateTx(ctx, tx, artifactID, seedUpdate, true)
	if err != nil {
		return err
	}
	after := &pgx.Batch{}
	after.Queue(`
		update artifact_versions
		set doc_update_version = $2
		where artifact_id = $1
		  and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, int64(ver))
	after.Queue(`delete from doc_settlements_pending where artifact_id = $1`, artifactID)
	return sendCopyBatch(ctx, tx, after)
}

// truncateNonKeptTables empties the tables whose rule keeps none of their rows. A dump holds the
// tables of the release that wrote it, so a rule may name one that this database lacks.
func truncateNonKeptTables(ctx context.Context, pool *store.Pool, keep ...string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := truncateNonKeptTablesTx(ctx, tx, keep...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func truncateNonKeptTablesTx(ctx context.Context, tx pgx.Tx, keep ...string) error {
	var tables []string
	for table, rule := range copyRules {
		switch {
		case table == "backlink_pending", slices.Contains(keep, table):
		case rule.Table == copyRuleOmit, rule.Table == copyRuleCache:
			tables = append(tables, quoteIdent(table))
		}
	}
	rows, err := tx.Query(ctx, `select t.name from unnest($1::text[]) t (name) where to_regclass('public.' || t.name) is not null order by t.name`, tables)
	if err != nil {
		return err
	}
	if tables, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `set local dispatch.backlink_counts_worker = 'on'`); err != nil {
		return err
	}
	// The server refuses a truncate of its embedding queue. The delete fires triggers that write tables
	// emptied below, so it comes first.
	if i := slices.Index(tables, quoteIdent("embedding_queue")); i >= 0 {
		if _, err := tx.Exec(ctx, "delete from "+tables[i]); err != nil {
			return err
		}
		tables = slices.Delete(tables, i, i+1)
	}
	if len(tables) > 0 {
		if _, err := tx.Exec(ctx, "truncate table "+strings.Join(tables, ", ")); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `delete from backlink_pending where kind <> 'everything'`)
	return err
}
