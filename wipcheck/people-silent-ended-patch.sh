--- a/packages/envoy/cmd/cipherd/login_database_live_test.go
+++ b/packages/envoy/cmd/cipherd/login_database_live_test.go
@@ -247,7 +247,7 @@
 			testwait.Receive(t, "the first connection to the login's database to go silent", first.process)
 			if row.poolsOpenBeforeThem {
 				testwait.Until(t, "the paths' pool to be refused the statements on its 8 connections, since no table is made", func() (refused int, all bool) {
-					refused = countRows(t, watch, `select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and query ~ 'session_(paths|lists)|nats_cuts'`)
+					refused = countRows(t, watch, `select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and query ~ 'session_(paths|lists)|nats_cuts|nats_ended'`)
 					return refused, refused == 8
 				})
 				if _, err := watch.Exec(t.Context(), `select pg_advisory_unlock($1)`, migrationsLock); err != nil {
