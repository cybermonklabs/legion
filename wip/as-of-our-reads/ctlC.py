"""Control: each statement of an event read at a past time is bound to it, also one that reads the present."""
A = "packages/envoy/internal/dispatch/api/"


def each(t):
    old = "asof.InSnapshot(r.Context(), s.Deps.Store.Pool, func(tx pgx.Tx) error {"
    assert t.count(old) == 1
    return t.replace(old, "s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {")


EDIT = {A + p: each for p in ("access/v2_logs.go", "issues/v2_logs.go", "documents/v2_logs.go")}
