#!/usr/bin/env bash
# people-later-proof.sh: the test of the change, the scratch tests of its use, and then the same test on main's production code.
cat > /tmp/later.diff <<'DIFF'
diff --git a/packages/envoy/cmd/cipherd/main.go b/packages/envoy/cmd/cipherd/main.go
index 247b8563b1b..3d18be6685b 100644
--- a/packages/envoy/cmd/cipherd/main.go
+++ b/packages/envoy/cmd/cipherd/main.go
@@ -461,6 +461,7 @@ func main() {
 	introspectionNow, err := introspectionClock(cfg)
 	fatal(err)
 	paths := newSessionPaths(pathPool, login.Schema, cfg.NATS.SessionPaths, cfg.NATS.ServerNames != nil, natsMetrics)
+	paths.store.PoolReadsByKey = pathPool != login.Pool
 	paths.log()
 	provider, err := oauth.New(oauth.Config{
 		DeviceLifetime:  machineLoginPendingTTL,
diff --git a/packages/envoy/internal/cipher/oauthstore/store.go b/packages/envoy/internal/cipher/oauthstore/store.go
index e27d653f780..f0f839f5fb4 100644
--- a/packages/envoy/internal/cipher/oauthstore/store.go
+++ b/packages/envoy/internal/cipher/oauthstore/store.go
@@ -193,6 +193,29 @@ type Querier interface {
 	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
 }
 
+// findByKeys goes out in one batch with a read that finds its rows by their keys, and ends with their transaction.
+// Without it, a plan that was kept while the table was small reads the whole table for each key once it is full.
+const findByKeys = `select set_config('enable_seqscan', 'off', true)`
+
+// ReadByKey reads the row that sql finds by key, and its error wraps pgx.ErrNoRows where there is none.
+func ReadByKey(ctx context.Context, db Querier, sql, key string, into ...any) error {
+	var both pgx.Batch
+	var missing error
+	both.Queue(findByKeys)
+	both.Queue(sql, key).QueryRow(func(row pgx.Row) error {
+		err := row.Scan(into...)
+		if errors.Is(err, pgx.ErrNoRows) {
+			// pgx drops the prepared statements of a batch that fails.
+			missing, err = err, nil
+		}
+		return err
+	})
+	if err := db.SendBatch(ctx, &both).Close(); err != nil {
+		return err
+	}
+	return missing
+}
+
 type txKey struct{}
 
 type txState struct {
@@ -739,28 +762,28 @@ func (s *Store) GetAccessTokenSessions(ctx context.Context, signatures []string,
 	if len(signatures) == 0 {
 		return read, nil
 	}
-	rows, err := s.db(ctx).Query(ctx, `select t.position, state.request, state.active
+	var both pgx.Batch
+	both.Queue(findByKeys)
+	both.Queue(`select t.position, state.request, state.active
 		from unnest($1::text[]) with ordinality as t(signature, position)
-		cross join lateral (`+accessTokenRow("t.signature")+` limit 1) state`, signatures)
-	if err != nil {
+		cross join lateral (`+accessTokenRow("t.signature")+` limit 1) state`, signatures).Query(func(rows pgx.Rows) error {
+		decoders := min(runtime.GOMAXPROCS(0), maxTokenDecoders, len(signatures))
+		undecoded := make(chan tokenRow, decoders)
+		var decoding sync.WaitGroup
+		for range decoders {
+			decoding.Go(func() {
+				for row := range undecoded {
+					s.decodeTokenRow(ctx, row)
+				}
+			})
+		}
+		err := readTokenRows(rows, read, newSession, undecoded)
+		decoding.Wait()
+		return err
+	})
+	if err := s.db(ctx).SendBatch(ctx, &both).Close(); err != nil {
 		return nil, fmt.Errorf("read token sessions: %w", err)
 	}
-	defer rows.Close()
-	decoders := min(runtime.GOMAXPROCS(0), maxTokenDecoders, len(signatures))
-	undecoded := make(chan tokenRow, decoders)
-	var decoding sync.WaitGroup
-	for range decoders {
-		decoding.Go(func() {
-			for row := range undecoded {
-				s.decodeTokenRow(ctx, row)
-			}
-		})
-	}
-	err = readTokenRows(rows, read, newSession, undecoded)
-	decoding.Wait()
-	if err != nil {
-		return nil, err
-	}
 	return read, nil
 }
 
@@ -803,21 +826,18 @@ func readTokenRows(rows pgx.Rows, read []TokenSession, newSession func() oauth2.
 			active   bool
 		)
 		if err := rows.Scan(&position, &raw, &active); err != nil {
-			return fmt.Errorf("read token sessions: %w", err)
+			return err
 		}
 		if position < 1 || position > int64(len(read)) {
-			return fmt.Errorf("read token sessions: the statement answered position %d of %d signatures", position, len(read))
+			return fmt.Errorf("the statement answered position %d of %d signatures", position, len(read))
 		}
 		if given[position-1] {
-			return fmt.Errorf("read token sessions: the statement answered position %d twice", position)
+			return fmt.Errorf("the statement answered position %d twice", position)
 		}
 		given[position-1] = true
 		undecoded <- tokenRow{at: &read[position-1], raw: raw, active: active, session: newSession()}
 	}
-	if err := rows.Err(); err != nil {
-		return fmt.Errorf("read token sessions: %w", err)
-	}
-	return nil
+	return rows.Err()
 }
 
 func (s *Store) DeleteAccessTokenSession(ctx context.Context, signature string) error {
@@ -883,7 +903,7 @@ func (s *Store) getToken(ctx context.Context, query, signature string, session o
 		raw    []byte
 		active bool
 	)
-	err := s.db(ctx).QueryRow(ctx, query, signature).Scan(&raw, &active)
+	err := ReadByKey(ctx, s.db(ctx), query, signature, &raw, &active)
 	if errors.Is(err, pgx.ErrNoRows) {
 		return nil, oauth2.ErrNotFound
 	}
diff --git a/packages/envoy/internal/cipher/sessionpath/store.go b/packages/envoy/internal/cipher/sessionpath/store.go
index 208ad0a9505..59c26f9391b 100644
--- a/packages/envoy/internal/cipher/sessionpath/store.go
+++ b/packages/envoy/internal/cipher/sessionpath/store.go
@@ -7,6 +7,7 @@ import (
 	"slices"
 
 	"github.com/jackc/pgx/v5"
+	"github.com/jackc/pgx/v5/pgconn"
 	"github.com/jackc/pgx/v5/pgxpool"
 
 	"github.com/sjawhar/envoy/internal/cipher/ends"
@@ -17,9 +18,13 @@ import (
 // Store holds the paths and their changes in the tables of Schema, which logindb makes. A path on Legacy
 // counts for 33 days after its last use. They are counted in hours, since a day of the database's time zone
 // can have 25, and in that hour a path that has lapsed would count again.
+//
+// PoolReadsByKey says that no connection of Pool reads a table in full where it has an index, as in a pool
+// of logindb's OpenPool.
 type Store struct {
-	Pool   *pgxpool.Pool
-	Schema string
+	Pool           *pgxpool.Pool
+	Schema         string
+	PoolReadsByKey bool
 }
 
 // ErrUnknownPath is a stored word that this release does not know for a path.
@@ -45,6 +50,50 @@ type queryer interface {
 	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
 }
 
+type keyQueryer interface {
+	queryer
+	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
+}
+
+func (s Store) byKey() keyQueryer {
+	if s.PoolReadsByKey {
+		return s.Pool
+	}
+	return readsByKey{s.Pool}
+}
+
+// readsByKey turns full reads off for one statement at a time: a plan that was kept while the table was small would read all of it.
+type readsByKey struct{ pool *pgxpool.Pool }
+
+func (r readsByKey) send(ctx context.Context, sql string, args []any, answer func(*pgx.QueuedQuery)) error {
+	var both pgx.Batch
+	both.Queue(`select set_config('enable_seqscan', 'off', true)`)
+	answer(both.Queue(sql, args...))
+	return r.pool.SendBatch(ctx, &both).Close()
+}
+
+func (r readsByKey) Exec(ctx context.Context, sql string, args ...any) (tag pgconn.CommandTag, err error) {
+	err = r.send(ctx, sql, args, func(q *pgx.QueuedQuery) {
+		q.Exec(func(done pgconn.CommandTag) error {
+			tag = done
+			return nil
+		})
+	})
+	return tag, err
+}
+
+func (r readsByKey) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
+	return scanFunc(func(into ...any) error {
+		return r.send(ctx, sql, args, func(q *pgx.QueuedQuery) {
+			q.QueryRow(func(row pgx.Row) error { return row.Scan(into...) })
+		})
+	})
+}
+
+type scanFunc func(into ...any) error
+
+func (f scanFunc) Scan(into ...any) error { return f(into...) }
+
 func (s Store) table(name string) string { return pgx.Identifier{s.Schema, name}.Sanitize() }
 
 func (s Store) selectPath(lock string) string {
@@ -151,7 +200,7 @@ func (s Store) selectRowAndNewestChange() string {
 func (s Store) rowAndNewestChange(ctx context.Context, session, holder string, replaces []string) (rowAndNewestChange, error) {
 	var now rowAndNewestChange
 	var newest RecordedChange
-	if err := s.Pool.QueryRow(ctx, s.selectRowAndNewestChange(), session, holder, replaces[:min(len(replaces), ReplacesLimit)]).
+	if err := s.byKey().QueryRow(ctx, s.selectRowAndNewestChange(), session, holder, replaces[:min(len(replaces), ReplacesLimit)]).
 		Scan(&now.found, &now.row.path, &now.row.link, &now.row.holder, &now.row.programs, &now.row.actor, &now.row.usedLongAgo,
 			&newest.Place, &newest.Link, &newest.To, &now.replaced); err != nil {
 		return rowAndNewestChange{}, fmt.Errorf("sessionpath: read the stored path, the newest change and the path of a replaced session: %w", err)
@@ -317,7 +366,7 @@ func (s Store) note(ctx context.Context, session string, stored storedPath, hold
 	if !news {
 		return true, nil
 	}
-	tag, err := s.Pool.Exec(ctx, s.updateNote(), session, stored.link, holder, programs, actor, used)
+	tag, err := s.byKey().Exec(ctx, s.updateNote(), session, stored.link, holder, programs, actor, used)
 	if err != nil {
 		return false, fmt.Errorf("sessionpath: store what a program can run: %w", err)
 	}
diff --git a/packages/envoy/internal/cipher/store/person_standing.go b/packages/envoy/internal/cipher/store/person_standing.go
index 077d11a2c0e..2eaf81f1d2d 100644
--- a/packages/envoy/internal/cipher/store/person_standing.go
+++ b/packages/envoy/internal/cipher/store/person_standing.go
@@ -8,6 +8,7 @@ import (
 	"github.com/jackc/pgx/v5"
 
 	"github.com/sjawhar/envoy/internal/cipher/accesscount"
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 )
 
 // keepMemberKindSQL lets only a kind that says the person is no restricted member take a restricted away.
@@ -66,8 +67,8 @@ type MemberKind struct {
 }
 
 func (s *Store) KeptMemberKind(ctx context.Context, person string) (member MemberKind, found bool, err error) {
-	err = s.Pool.QueryRow(ctx, `select coalesce(member_kind, ''), as_of from person_member_kind where person = $1`, person).
-		Scan(&member.Kind, &member.AsOf)
+	err = oauthstore.ReadByKey(ctx, s.Pool, `select coalesce(member_kind, ''), as_of from person_member_kind where person = $1`, person,
+		&member.Kind, &member.AsOf)
 	if errors.Is(err, pgx.ErrNoRows) {
 		return MemberKind{}, false, nil
 	}
@@ -84,8 +85,8 @@ type Standing struct {
 }
 
 func (s *Store) PersonStanding(ctx context.Context, person string) (standing Standing, found bool, err error) {
-	err = s.Pool.QueryRow(ctx, `select held, answered_at, not_held_until from person_standing where person = $1`, person).
-		Scan(&standing.Held, &standing.AsOf, &standing.NotHeldUntil)
+	err = oauthstore.ReadByKey(ctx, s.Pool, `select held, answered_at, not_held_until from person_standing where person = $1`, person,
+		&standing.Held, &standing.AsOf, &standing.NotHeldUntil)
 	if errors.Is(err, pgx.ErrNoRows) {
 		return Standing{}, false, nil
 	}
DIFF
cd packages/envoy || exit 90
T='^TestASignInFindsItsRowsByTheirKeysAfterTheTablesFilled$'
show() { grep -E '^(ok|FAIL|panic|#)|^ *--- (PASS|FAIL|SKIP)|LATER|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' "$1" | cut -c1-260; }
echo "== the change"; go test -v -tags testhooks -count=3 -run "$T" ./internal/cipher/logindb/ >/tmp/green.log 2>&1; a=$?; show /tmp/green.log
echo "== its use"; go test -v -tags testhooks -count=1 -run '^TestLater' ./internal/cipher/oauthstore/ >/tmp/use.log 2>&1; b=$?; show /tmp/use.log
(cd ../.. && patch -R -p1 < /tmp/later.diff) || exit 91
sed -i 's/, PoolReadsByKey: true}/}/' internal/cipher/logindb/kept_plan_test.go
echo "== main's code"; go test -v -tags testhooks -count=1 -run "$T" ./internal/cipher/logindb/ >/tmp/red.log 2>&1; c=$?; show /tmp/red.log
echo "the change $a, its use $b, main's code $c (1 is wanted)"; [ $a = 0 ] && [ $b = 0 ] && [ $c = 1 ]
