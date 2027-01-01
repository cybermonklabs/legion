#!/usr/bin/env bash
# people-ends-watch.sh: the test of the watch's key on the watch from before (red) and as it is (green), then both vets and the whole proxy package, then the stored faults that moved
set -uo pipefail
named() { bash wipcheck/people-ends-named.sh 'TestACallIsHeldToTheGrantAsItsOwnEnrollmentHoldsIt' ./internal/cipher/proxy; printf 'ENDS_WATCH_%s_EXIT %d\n' "$1" "$?"; }
git apply <<'BEFORE' || exit 1
diff --git a/packages/envoy/internal/cipher/proxy/carried.go b/packages/envoy/internal/cipher/proxy/carried.go
index d3cb5b51967..70b2ecaa180 100644
--- a/packages/envoy/internal/cipher/proxy/carried.go
+++ b/packages/envoy/internal/cipher/proxy/carried.go
@@ -1,8 +1,7 @@
 // packages/envoy/internal/cipher/proxy/carried.go
-// The watch of what this pod carries: one entry per grant that an open call depends on, as the
-// call's enrollment holds it. An entry reads its grant once each watch interval on the proxy's own
-// clock (Options.Clock), and holds every one of its calls to that one reading in memory
-// (carryRefusal). A call is a call to a bound
+// The watch of what this pod carries: one entry per grant that an open call depends on, which
+// reads that grant once each watch interval on the proxy's own clock (Options.Clock) and holds
+// every call of the grant to that one reading in memory (carryRefusal). A call is a call to a bound
 // host, a tunnel or a plain forward. It depends on the grant its password proves, and on the grant
 // it is handled for when that is another grant of the connection's enrollment, so such a call is a
 // member of two entries. Where the values this pod holds for a grant are spent by their time alone,
@@ -71,9 +70,9 @@ func NewCarriedGrants(r *metrics.Registry) *metrics.Gauge {
 }
 
 // carriedCalls is the watch of every call this pod carries, by the grants the calls depend on.
-// A grant has one entry (grantWatch) for each enrollment whose open calls depend on it (watchKey):
-// the first such call makes the entry, later calls join it, and the last call's end takes it out,
-// with its timer and its gauge count.
+// Each grant has one entry (grantWatch) while at least one open call depends on it: the first such
+// call makes the entry, later calls join it, and the last call's end takes it out, with its timer
+// and its gauge count.
 //
 // seq orders the joins and the readings: each join and each reading's start takes the next number,
 // so a reading applies to a call only when it began after the call joined. The call's own request
@@ -90,31 +89,23 @@ type carriedCalls struct {
 	mu      sync.Mutex
 	seq     uint64
 	open    int
-	watches map[watchKey]*grantWatch
+	watches map[string]*grantWatch
 }
 
 func newCarriedCalls(calls, grants *metrics.Gauge) *carriedCalls {
-	return &carriedCalls{calls: calls, grants: grants, watches: map[watchKey]*grantWatch{}}
+	return &carriedCalls{calls: calls, grants: grants, watches: map[string]*grantWatch{}}
 }
 
-// watchKey is a grant as one enrollment holds it. The placeholders that an enrollment was given for
-// a grant end together, but not with those of the next one: the end of a Google account deletes its
-// sessions' placeholders, and the grant moves to the same session once that enrolls anew. An entry
-// for both would let a call from before the end go on behind the new placeholder, or end a new call
-// with the old one.
-type watchKey struct{ grant, enrollment string }
-
 // grantWatch is one grant's entry: the calls that depend on it, the timer of its next reading, and
 // the newest answer of each part of its readings. Its fields are read and written under
-// carriedCalls.mu, but for grant, enrollment and placeholder, which are set when the entry is made
-// and never after.
+// carriedCalls.mu, but for grant and placeholder, which are set when the entry is made and never
+// after.
 type grantWatch struct {
-	// grant is the grant's id, and enrollment the one that held it for the calls. placeholder is the
-	// placeholder its reads present: the one the call that made the entry presented for this grant,
-	// its password or the placeholder it is handled by. It opens the grant for as long as every
-	// other one of that enrollment does (watchKey), so the call that made the entry may end while the
-	// entry reads on with it.
-	grant, enrollment, placeholder string
+	// grant is the grant's id. placeholder is the placeholder its reads present: the one the call
+	// that made the entry presented for this grant, its password or the placeholder it is handled
+	// by. Every placeholder of a grant is read as the same grant (AirlockConnection), so the call
+	// that made the entry may end while the entry reads on with it.
+	grant, placeholder string
 	// operator is the person the grant's session acts for, as the newest connection read names
 	// them: the one a reading asks the hold about while its own connection read has not answered.
 	operator string
@@ -226,10 +217,10 @@ func (s *Server) watchCarried(presented requests.AirlockConnection, admitted adm
 	defer w.mu.Unlock()
 	w.seq++
 	call.joined = w.seq
-	call.presented = s.joinLocked(now, admitted.presented, presented, info.password, call)
+	call.presented = s.joinLocked(now, admitted.presented, presented.GrantID, info.password, presented.Operator, call)
 	call.handled = call.presented
 	if info.handledBy != "" {
-		call.handled = s.joinLocked(now, admitted.handled, info.grant, info.handledBy, call)
+		call.handled = s.joinLocked(now, admitted.handled, info.grant.GrantID, info.handledBy, info.grant.Operator, call)
 	}
 	if info.takesValue() {
 		call.handled.carrying++
@@ -240,32 +231,30 @@ func (s *Server) watchCarried(presented requests.AirlockConnection, admitted adm
 	return call
 }
 
-// joinLocked makes call a member of the entry of grant as its enrollment holds it, and makes the
-// entry, its timer and the goroutine of its readings when there is none. checked is when the call's
-// own check of the grant began.
+// joinLocked makes call a member of grantID's entry, and makes the entry, its timer and the
+// goroutine of its readings when the grant has none. checked is when the call's own check of the
+// grant began.
 //
 // An end of the grant that committed since then is found by no reading before the join, which judges
 // no call that joined after it (carriedCalls.seq). So the next reading starts one watch interval
 // after checked at the latest, and is brought forward where it is due later. A check older than that
 // moves nothing: the request does not leave by it (lastLook). One join brings one reading forward at
 // most: a new entry's first, or one that follows a reading which started between checked and the join.
-func (s *Server) joinLocked(now, checked time.Time, grant requests.AirlockConnection, placeholder string, call *carriedCall) *grantWatch {
+func (s *Server) joinLocked(now, checked time.Time, grantID, placeholder, operator string, call *carriedCall) *grantWatch {
 	w := s.carried
-	key := watchKey{grant: grant.GrantID, enrollment: grant.EnrollmentID}
-	g, ok := w.watches[key]
+	g, ok := w.watches[grantID]
 	if !ok {
 		ctx, stop := context.WithCancel(context.Background())
 		g = &grantWatch{
-			grant:       key.grant,
-			enrollment:  key.enrollment,
+			grant:       grantID,
 			placeholder: placeholder,
-			operator:    grant.Operator,
+			operator:    operator,
 			members:     map[*carriedCall]struct{}{},
 			timer:       s.clock.NewTimer(s.watch),
 			due:         now.Add(s.watch),
 			stop:        stop,
 		}
-		w.watches[key] = g
+		w.watches[grantID] = g
 		go s.watchGrant(ctx, g)
 	}
 	if first := checked.Add(s.watch); first.Before(g.due) && !first.Before(now) {
@@ -323,7 +312,7 @@ func (w *carriedCalls) leaveLocked(g *grantWatch, call *carriedCall) {
 	g.closed = true
 	g.timer.Stop()
 	g.stop()
-	delete(w.watches, watchKey{grant: g.grant, enrollment: g.enrollment})
+	delete(w.watches, g.grant)
 }
 
 // settleLocked sets both gauges to what the watch holds: the grants first, so a reader that saw
BEFORE
named BEFORE
git checkout -q -- packages/envoy/internal/cipher/proxy/carried.go; git diff --quiet || exit 1
bash wipcheck/people-ends-check.sh ./internal/cipher/proxy ./internal/cipher/proxy; rc=$?
printf 'ENDS_PROXY_EXIT %d\n' "$rc"
bash wipcheck/people-ends-why.sh proxy-carried-read-per-call proxy-carry-reads-connection-grant-only proxy-no-placeholder-watch-reads-values service-end-next-reading-by-the-join || rc=1
exit "$rc"
