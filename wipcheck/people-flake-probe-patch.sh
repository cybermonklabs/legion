diff --git a/packages/envoy/cmd/cipherd/main_test.go b/packages/envoy/cmd/cipherd/main_test.go
index 008bd090e34..243c084ce26 100644
--- a/packages/envoy/cmd/cipherd/main_test.go
+++ b/packages/envoy/cmd/cipherd/main_test.go
@@ -741,6 +741,11 @@ func startBroker(t *testing.T, options brokerOptions) *brokerProcess {
 		case <-p.Exited:
 		case <-time.After(stopWait(t)):
 		}
+		for line := range strings.Lines(p.Log()) {
+			if t.Failed() && (strings.Contains(line, "FLAKEPROBE") || strings.Contains(line, "could not be told its session") || strings.Contains(line, "auth service is answering")) {
+				t.Logf("BROKERLINE %s %s", p.Addr, line)
+			}
+		}
 	})
 	if !options.NoWaitForListening {
 		p.AwaitListening(t)
diff --git a/packages/envoy/internal/cipher/logindb/logindb.go b/packages/envoy/internal/cipher/logindb/logindb.go
index 0bff4afe4dd..cc587f9308c 100644
--- a/packages/envoy/internal/cipher/logindb/logindb.go
+++ b/packages/envoy/internal/cipher/logindb/logindb.go
@@ -135,6 +135,7 @@ func (d *Database) OpenPool(use string, size int, ready func(context.Context, *p
 		}
 		return nil
 	}
+	config.ConnConfig.Tracer = &probe{use: use, opened: time.Now()}
 	d.mu.Lock()
 	defer d.mu.Unlock()
 	pool, err := pgxpool.NewWithConfig(context.Background(), config)
@@ -152,6 +153,7 @@ func (d *Database) OpenPool(use string, size int, ready func(context.Context, *p
 // then keeps the statements that it has, which it logs: the first login on it takes the trips more, and can
 // run out of its time.
 func (d *Database) PreparePools(ctx context.Context) {
+	slog.Info("FLAKEPROBE PreparePools", "pools", len(d.pools))
 	ctx, cancel := context.WithTimeout(ctx, preparingLimit)
 	defer cancel()
 	d.mu.Lock()
@@ -290,3 +292,54 @@ func pinParam(setting string, params map[string]string, name, otherwise string)
 	pgdsn.SetRuntimeParam(params, name, value)
 	return value, nil
 }
+
+type probe struct {
+	use    string
+	opened time.Time
+}
+
+type probeKey string
+
+func (p *probe) begin(ctx context.Context, what string) context.Context {
+	return context.WithValue(ctx, probeKey(what), time.Now())
+}
+
+func (p *probe) end(ctx context.Context, what string, always bool, err error) {
+	began, _ := ctx.Value(probeKey(what)).(time.Time)
+	took := time.Since(began)
+	if always || err != nil || took > 100*time.Millisecond {
+		slog.Info("FLAKEPROBE "+what, "pool", p.use, "began", began.Sub(p.opened).String(), "took", took.String(), "err", fmt.Sprint(err))
+	}
+}
+
+func (p *probe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
+	return p.begin(ctx, "query")
+}
+
+func (p *probe) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
+	p.end(ctx, "query", false, data.Err)
+}
+
+func (p *probe) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
+	return p.begin(ctx, "connect")
+}
+
+func (p *probe) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
+	p.end(ctx, "connect", true, data.Err)
+}
+
+func (p *probe) TracePrepareStart(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
+	return p.begin(ctx, "prepare")
+}
+
+func (p *probe) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
+	p.end(ctx, "prepare", false, data.Err)
+}
+
+func (p *probe) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
+	return p.begin(ctx, "acquire")
+}
+
+func (p *probe) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
+	p.end(ctx, "acquire", false, data.Err)
+}
