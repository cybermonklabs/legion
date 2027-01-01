diff --git a/packages/envoy/cmd/cipherd/connection_cut_live_test.go b/packages/envoy/cmd/cipherd/connection_cut_live_test.go
index 9a2c21c0039..e84f53c0bca 100644
--- a/packages/envoy/cmd/cipherd/connection_cut_live_test.go
+++ b/packages/envoy/cmd/cipherd/connection_cut_live_test.go
@@ -7,6 +7,7 @@ import (
 	"fmt"
 	"maps"
 	"net/http"
+	"os"
 	"slices"
 	"testing"
 	"time"
@@ -415,6 +416,9 @@ func TestFrozenListChangeUsesExpiryWithoutAFalseProof(t *testing.T) {
 	for _, session := range sessions {
 		session.token = session.tokenWithAnotherList(t, s.brokers[1], "projects")
 	}
+	if os.Getenv("SCRATCH_AWAY") != "" {
+		besideHub.ScratchKill()
+	}
 	looks := map[string]*listLook{}
 	testwait.UntilPolling(t, 500*time.Millisecond, "the other list of each session to be let in", func() (int, bool) {
 		in := 0
diff --git a/packages/envoy/cmd/cipherd/connection_cut_stand_test.go b/packages/envoy/cmd/cipherd/connection_cut_stand_test.go
index 1699b487c63..014bd7716d1 100644
--- a/packages/envoy/cmd/cipherd/connection_cut_stand_test.go
+++ b/packages/envoy/cmd/cipherd/connection_cut_stand_test.go
@@ -571,7 +571,7 @@ func (s *cutStand) machineToken(t *testing.T, name string, issued time.Time) str
 }
 
 func serviceAt(url, token string) (*nats.Conn, error) {
-	return nats.Connect(url, nats.UserInfo(natscred.ServiceUser, token), nats.NoReconnect(), nats.Timeout(10*time.Second))
+	return nats.Connect(url, scratchOption(url), nats.UserInfo(natscred.ServiceUser, token), nats.NoReconnect(), nats.Timeout(10*time.Second))
 }
 
 func requireServiceIn(t *testing.T, url, token, whose string) *nats.Conn {
diff --git a/packages/envoy/cmd/cipherd/session_paths_live_test.go b/packages/envoy/cmd/cipherd/session_paths_live_test.go
index 6e4d1e9c63e..4e8072bff6f 100644
--- a/packages/envoy/cmd/cipherd/session_paths_live_test.go
+++ b/packages/envoy/cmd/cipherd/session_paths_live_test.go
@@ -295,7 +295,7 @@ func (p pathSession) signInAt(hub, token string) (*nats.Conn, error) {
 		proof, err := cipherclient.ConnectionProof(p.proof, token, string(nonce))
 		return []byte(proof), err
 	}
-	return nats.Connect(hub, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
+	return nats.Connect(hub, scratchOption(hub), nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
 		nats.Timeout(10*time.Second), nats.NoReconnect())
 }
 
diff --git a/packages/envoy/cmd/cipherd/zz_frozen_scratch_test.go b/packages/envoy/cmd/cipherd/zz_frozen_scratch_test.go
new file mode 100644
index 00000000000..ac756ac666b
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/zz_frozen_scratch_test.go
@@ -0,0 +1,80 @@
+//go:build unix
+
+package main
+
+import (
+	"fmt"
+	"net"
+	"os"
+	"strings"
+	"sync/atomic"
+	"testing"
+	"time"
+
+	"github.com/nats-io/nats.go"
+
+	"github.com/sjawhar/envoy/internal/testwait"
+)
+
+const scratchPause = 200 * time.Millisecond
+
+var (
+	scratchSlow     = map[int]time.Duration{4: scratchPause, 5: scratchPause}
+	scratchTimesOut = map[int]time.Duration{3: 3 * time.Second, 4: scratchPause, 5: scratchPause}
+	scratchPauses   atomic.Pointer[map[int]time.Duration]
+)
+
+func init() {
+	if os.Getenv("SCRATCH_SLOW") != "" {
+		scratchPauses.Store(&scratchSlow)
+	}
+}
+
+type scratchDialer struct{ pauses map[int]time.Duration }
+
+type scratchConn struct {
+	net.Conn
+	pauses map[int]time.Duration
+	writes int
+}
+
+func scratchOption(url string) nats.Option {
+	return func(o *nats.Options) error {
+		if pauses := scratchPauses.Load(); pauses != nil && strings.HasPrefix(url, "ws://") {
+			o.CustomDialer = scratchDialer{*pauses}
+		}
+		return nil
+	}
+}
+
+func (d scratchDialer) Dial(network, address string) (net.Conn, error) {
+	conn, err := net.Dial(network, address)
+	if err != nil {
+		return nil, err
+	}
+	return &scratchConn{Conn: conn, pauses: d.pauses}, nil
+}
+
+func (c *scratchConn) Write(p []byte) (int, error) {
+	c.writes++
+	testwait.Pause(c.pauses[c.writes])
+	n, err := c.Conn.Write(p)
+	if err != nil && c.writes < 6 {
+		fmt.Printf("\nSCRATCH_FAILED_WRITE %d: %v\n", c.writes, err)
+	}
+	return n, err
+}
+
+func TestScratchATimedOutServiceIsRed(t *testing.T) {
+	s := newCutStand(t)
+	scratchPauses.Store(&scratchTimesOut)
+	s.requireServiceOut(t, "no-token", "a service whose login times out")
+}
+
+func TestScratchATimedOutListIsRed(t *testing.T) {
+	scratchPauses.Store(nil)
+	s := newListsStand(t)
+	l := s.twoListed(t, "ses_scratch", s.hubs[1].WebSocketURL())
+	scratchPauses.Store(&scratchTimesOut)
+	l.requireOtherRefused(t, "although its login times out")
+}
diff --git a/packages/envoy/internal/testnats/zz_kill_scratch.go b/packages/envoy/internal/testnats/zz_kill_scratch.go
new file mode 100644
index 00000000000..3d5d025ac6b
--- /dev/null
+++ b/packages/envoy/internal/testnats/zz_kill_scratch.go
@@ -0,0 +1,9 @@
+//go:build unix
+
+package testnats
+
+func (h *HubProcess) ScratchKill() {
+	h.mu.Lock()
+	defer h.mu.Unlock()
+	_ = h.process.cmd.Process.Kill()
+}
