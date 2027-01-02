import re, sys
B = "packages/envoy/internal/dispatch/"
def sub(path, old, new):
    s = open(path).read(); n = s.count(old)
    if n != 1: sys.exit(f"ZZEDIT {path}: {n} places, want 1: {old[:60]!r}")
    open(path, "w").write(s.replace(old, new)); print("ZZEDIT", path, "changed")
def write_starts(extra):
    head = "func (s *Server) publishRankOrder(ctx context.Context, pending pendingRankOrder) error {\n"
    sub(B + "api/issues/rank_order.go", head, head + extra)
for v in sys.argv[1].split("+"):
    if v == "none": print("ZZEDIT none")
    elif v == "late": write_starts("\ttime.Sleep(3 * time.Second)\n")
    elif v == "pause": write_starts("\ttime.Sleep(1500 * time.Millisecond)\n")
    elif v == "nocancel": write_starts("\tctx = context.WithoutCancel(ctx)\n")
    elif v == "nocompare": sub(B + "api/issues/rank_order.go", "due := pending.order.Revision > newest ||", "due := pending.order.Revision > -1 ||")
    elif v == "ttl20": sub(B + "outbox/lease.go", "duty.HoldOptions{TTL: 6 * time.Second,", "duty.HoldOptions{TTL: 20 * time.Second,")
    elif v == "noread":
        head = "func (w *workflowRuntime) readOrderForPass(ctx context.Context, limit time.Duration) {\n"
        sub("packages/daemon/internal/daemon/workflow.go", head, head + "\tif limit > 0 {\n\t\treturn\n\t}\n")
    elif v == "noswitch": sub(B + "api/issues/rank_order.go", "where advanced or writer <= 0 group", "where advanced group")
    elif v == "nolook": sub(B + "api/issues/rank_order.go", "rankOrderLook    = 5 * time.Second", "rankOrderLook    = 24 * time.Hour")
    else: sys.exit("ZZEDIT no variant " + v)
