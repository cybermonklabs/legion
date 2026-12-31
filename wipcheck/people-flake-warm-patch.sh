diff --git a/packages/envoy/cmd/cipherd/main.go b/packages/envoy/cmd/cipherd/main.go
index d1344dbbc0e..45e6e89407d 100644
--- a/packages/envoy/cmd/cipherd/main.go
+++ b/packages/envoy/cmd/cipherd/main.go
@@ -262,6 +262,17 @@ func main() {
 	login, err := openLoginDatabase(ctx, cfg, st, natsMetrics)
 	fatal(err)
 	defer login.Close()
+	pathPool, holdPool := login.Pool, login.Pool
+	if cfg.NATS.Enabled() {
+		pathPool, err = login.OpenPool("the sessions' mail paths", cfg.NATS.PathPoolSize, preparesASignIn(login.Schema))
+		fatal(err)
+		defer pathPool.Close()
+	}
+	if cfg.NATS.Enabled() && cfg.NATS.HoldRead {
+		holdPool, err = login.OpenPool("the hold read", cfg.NATS.HoldPoolSize, natshold.Store{Schema: login.Schema}.PrepareRead)
+		fatal(err)
+		defer holdPool.Close()
+	}
 	fatal(login.start(ctx))
 	holdFloor := &signedrecord.Floor{}
 	// BROKER_SECRETS_PREFIX: the namespace of the agent secrets. Required. With
@@ -440,12 +451,6 @@ func main() {
 	}
 	introspectionNow, err := introspectionClock(cfg)
 	fatal(err)
-	pathPool := login.Pool
-	if cfg.NATS.Enabled() {
-		pathPool, err = login.OpenPool("the sessions' mail paths", cfg.NATS.PathPoolSize, preparesASignIn(login.Schema))
-		fatal(err)
-		defer pathPool.Close()
-	}
 	paths := newSessionPaths(pathPool, login.Schema, cfg.NATS.SessionPaths, natsMetrics)
 	paths.log()
 	provider, err := oauth.New(oauth.Config{
@@ -615,9 +620,6 @@ func main() {
 			ClickHouseIssuer:    cfg.NATS.ClickHouseIssuer,
 		}
 		if cfg.NATS.HoldRead {
-			holdPool, err := login.OpenPool("the hold read", cfg.NATS.HoldPoolSize, natshold.Store{Schema: login.Schema}.PrepareRead)
-			fatal(err)
-			defer holdPool.Close()
 			deps.Hold = natscallout.NewHoldView(holdReader(holdPool, login.Schema), cfg.NATS.HoldSigningKeys, holdFloor, deps.Metrics)
 		}
 		service, err := natscallout.Start(ctx, natscallout.Settings{
