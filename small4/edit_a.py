"""Writes the first commit's files: what the reviews of #23032 and #22548 ask for."""
import pathlib
import subprocess

root = pathlib.Path("/legion/scratch/tmp/impl/alone/s4")
envoy = root / "a/packages/envoy"


def change(path, *pairs):
    text = path.read_text()
    for old, new in pairs:
        assert text.count(old) == 1, (path.name, text.count(old), old[:90])
        text = text.replace(old, new)
    path.write_text(text)


change(
    envoy / "internal/cipher/ends/ends.go",
    (
        "// new ones, of a large backlog only the newest, and the next looks find the rest. So a fresh end does not wait\n"
        "// for a backlog. Each look reads every found row that is still open.\n",
        "// new ones, of a large backlog only the newest, and the next looks find the rest: unfound is how many those\n"
        "// are. So a fresh end does not wait for a backlog. Each look reads every found row that is still open.\n",
    ),
    (
        "func (s Store) Open(ctx context.Context) ([]Row, error) {\n",
        "func (s Store) Open(ctx context.Context) (open []Row, unfound int64, err error) {\n",
    ),
    (
        '\t\tif err := s.setNewest(ctx, "finished_at", "answered_at is not null and found_at <= clock_timestamp() - $2::interval", lastsElsewhere); err != nil {\n'
        '\t\t\treturn nil, fmt.Errorf("ends: finish the answered rows: %w", err)\n',
        '\t\tif _, err := s.setNewest(ctx, "finished_at", "answered_at is not null and found_at <= clock_timestamp() - $2::interval", lastsElsewhere); err != nil {\n'
        '\t\t\treturn nil, 0, fmt.Errorf("ends: finish the answered rows: %w", err)\n',
    ),
    (
        '\tif err := s.setNewest(ctx, "found_at", "found_at is null"); err != nil {\n'
        '\t\treturn nil, fmt.Errorf("ends: find the new rows: %w", err)\n'
        "\t}\n",
        '\tfound, err := s.setNewest(ctx, "found_at", "found_at is null")\n'
        "\tif err != nil {\n"
        '\t\treturn nil, 0, fmt.Errorf("ends: find the new rows: %w", err)\n'
        "\t}\n"
        "\tif found == portion {\n"
        '\t\tif err := s.Pool.QueryRow(ctx, `select count(*) from `+s.table("nats_cuts")+` where finished_at is null and found_at is null`).Scan(&unfound); err != nil {\n'
        '\t\t\treturn nil, 0, fmt.Errorf("ends: count the rows that no look has found: %w", err)\n'
        "\t\t}\n"
        "\t}\n",
    ),
    (
        "\t\twhere finished_at is null and found_at is not null`+asked+` order by number`)\n"
        "\tif err != nil {\n"
        '\t\treturn nil, fmt.Errorf("ends: read the open rows: %w", err)\n'
        "\t}\n"
        "\topen, err := pgx.CollectRows(",
        "\t\twhere finished_at is null and found_at is not null`+asked+` order by number`)\n"
        "\tif err != nil {\n"
        '\t\treturn nil, 0, fmt.Errorf("ends: read the open rows: %w", err)\n'
        "\t}\n"
        "\topen, err = pgx.CollectRows(",
    ),
    (
        '\t\treturn nil, fmt.Errorf("ends: read the open rows: %w", err)\n\t}\n\treturn open, nil\n',
        '\t\treturn nil, 0, fmt.Errorf("ends: read the open rows: %w", err)\n\t}\n\treturn open, unfound, nil\n',
    ),
    (
        "func (s Store) setNewest(ctx context.Context, column, condition string, args ...any) error {\n\t_, err := s.Pool.Exec(",
        "func (s Store) setNewest(ctx context.Context, column, condition string, args ...any) (rows int64, err error) {\n\tset, err := s.Pool.Exec(",
    ),
    (
        "append([]any{portion}, args...)...)\n\treturn err\n}\n",
        "append([]any{portion}, args...)...)\n\treturn set.RowsAffected(), err\n}\n",
    ),
    (
        '\t\tif err := s.setNewest(ctx, done, "number = any($2)", some); err != nil {\n',
        '\t\tif _, err := s.setNewest(ctx, done, "number = any($2)", some); err != nil {\n',
    ),
)

tests = envoy / "internal/cipher/ends/ends_test.go"
text = tests.read_text()
assert text.count("rows, err := s.Open(testwait.Context(t))") == 2
tests.write_text(text.replace("rows, err := s.Open(testwait.Context(t))", "rows, _, err := s.Open(testwait.Context(t))"))

change(
    envoy / "cmd/cipherd/connection_cut.go",
    (
        "\topen, err := l.ends.Open(ctx)\n\tif err != nil {\n\t\treturn err\n\t}\n",
        "\topen, unfound, err := l.ends.Open(ctx)\n\tif err != nil {\n\t\treturn err\n\t}\n"
        "\tif unfound > 0 {\n"
        '\t\tslog.Warn("broker: more ends wait than one look can find, so the newest have their NATS connections cut first and the others wait for the next looks", "ends", unfound)\n'
        "\t}\n",
    ),
)

cut_test = envoy / "cmd/cipherd/connection_cut_test.go"
text = cut_test.read_text()
assert text.count("open, err := r.ends.Open(t.Context())") == 2
text = text.replace("open, err := r.ends.Open(t.Context())", "open, _, err := r.ends.Open(t.Context())")
assert text.count("rows, err := r.ends.Open(t.Context())") == 1
text = text.replace("rows, err := r.ends.Open(t.Context())", "rows, _, err := r.ends.Open(t.Context())")
before = "func TestARowThatIsStillOpenEightSecondsAfterItsFindCountsOnceByItsReason("
assert text.count(before) == 1
text = text.replace(
    before,
    "//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).\n"
    "func TestALookSaysHowManyEndsNoneHasFound(t *testing.T) {\n"
    "\tr := newLooksRig(t)\n"
    "\tvar logged logtest.Buffer\n"
    "\tlogtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))\n"
    "\tr.exec(t, `insert into nats_cuts (kind, record, cause) select 'path', place::text, 'a test' from generate_series(1, 45000) as place`)\n"
    "\tr.looks(t, 3)\n"
    "\tvar left []any\n"
    "\tfor _, line := range logtest.JSONLines(t, logged.String()) {\n"
    '\t\tif message, _ := line["msg"].(string); strings.HasPrefix(message, "broker: more ends wait than one look can find") {\n'
    '\t\t\tleft = append(left, line["ends"])\n'
    "\t\t}\n"
    "\t}\n"
    "\tif want := []any{25_000.0, 5_000.0}; !slices.Equal(left, want) {\n"
    '\t\tt.Errorf("three looks at 45000 ends say that %v are not found yet, want %v", left, want)\n'
    "\t}\n"
    "}\n\n" + before,
)
cut_test.write_text(text)

change(
    envoy / "internal/cipher/oauthstore/store.go",
    (
        "// RevokeAccessToken ends the access tokens of a request and their connections at the hub (EndedRights).\n",
        "// RevokeAccessToken ends the access tokens of a request and their connections at the hub (HandOnEndedRights).\n",
    ),
)
change(
    envoy / "internal/cipher/oauthstore/session_bindings.go",
    (
        "// right, so the copies of the broker cut that token's connections at the hub (EndedRights). It locks\n"
        "// the rows of each table in the order of their signatures, plain ones first, as LockTokensSQL and\n"
        "// EndTokensSQL do.\n",
        "// right, so the copies of the broker cut that token's connections at the hub (HandOnEndedRights). It\n"
        "// locks the rows of each table in the order of their signatures, plain ones first, as LockTokensSQL\n"
        "// and EndTokensSQL do.\n",
    ),
)

change(
    envoy / "ARCHITECTURE.md",
    (
        "  A hub without a level that has `loginJudge` refuses it, and there too the service answers at level 0, in the queue `envoy-auth`.\n"
        "  Such a hub gives a sign-in request to each queue that stands, so the service leaves every other queue before it says that it is ready.\n",
        "  Such a hub gives a sign-in request to each queue that stands, so the service leaves every other queue before it says that it is ready.\n"
        "  A hub without a level that has `loginJudge` refuses that queue, and there too the service answers at level 0, in the queue `envoy-auth`.\n",
    ),
    (
        "  No two processes share the work out: both look and both cut, so one that stops delays nothing.\n",
        "  Two processes share out nothing but the rows of the revoked rights: both look and both cut, so one that stops delays no cut.\n",
    ),
)
change(
    root / "a/docs/site/src/content/docs/broker/operate.md",
    (
        "rights are not known to be gone 8 seconds after the find` names the servers. This alert is a page.\n",
        "rights are not known to be gone 8 seconds after the find` names the servers. This alert is a page.\n"
        "  The counter starts only once a look has found the end. A look finds 20,000 at most, the newest first, and\n"
        "  where more wait, the WARN line `broker: more ends wait than one look can find` says in `ends` how many are left.\n",
    ),
)
change(
    envoy / ".changes/unreleased/INFRA-9351-small-repairs-4-Fixed-20270102-090000.yaml",
    (
        "  grants on, also where the end comes only after the first of them has been taken over.\n",
        "  grants on, also where the end comes only after the first of them has been taken over.\n\n"
        "  Where more ends wait than one look for their NATS connections can find, the secrets broker's log says how\n"
        "  many are left.\n",
    ),
)


def fault(name, file, *pairs):
    """Writes the stored fault anew from the file as it is now, with the head that it has."""
    path = envoy / "internal/cipher/ends/testdata/mutants" / name
    head = path.read_text().split("--- a/", 1)[0]
    good = envoy / file
    text = good.read_text()
    for old, new in pairs:
        assert text.count(old) == 1, (name, text.count(old), old)
        text = text.replace(old, new)
    bad = root / "fault.go"
    bad.write_text(text)
    diff = subprocess.run(["diff", "-U3", str(good), str(bad)], capture_output=True, text=True).stdout
    path.write_text(head + f"--- a/packages/envoy/{file}\n+++ b/packages/envoy/{file}\n" + diff.split("\n", 2)[2])
    bad.unlink()


cut = "cmd/cipherd/connection_cut.go"
fault(
    "nats-loss-names-stop-the-look.patch",
    cut,
    ("\tl.logEnded(endsErr)\n\topen,", "\tl.logEnded(endsErr)\n\tif endsErr != nil {\n\t\treturn endsErr\n\t}\n\topen,"),
)
fault("nats-loss-names-take-the-whole-look.patch", cut, ("\tlostNamesLate = time.Second\n", "\tlostNamesLate = lookLate\n"))
fault(
    "nats-loss-row-names-the-loss.patch",
    cut,
    ('ends.End{Kind: "token", Record: token, Cause: "access_lost"}', 'ends.End{Kind: "token", Record: loss.Loss + token[:0], Cause: "access_lost"}'),
)

test = envoy / "internal/cipher/enroll/service_end_test.go"
text = test.read_text()
start = text.index('\tt.Run("to a new pod of its claim that waits for the requests of another old one as it ends"')
end = text.index('\tt.Run("to a pod of its claim that lives as its lease runs out"')
block = text[start:end]
for old, new in (
    (
        't.Run("to a new pod of its claim that waits for the requests of another old one as it ends", ',
        't.Run("to a new pod of its claim that waits for "+held.what+" as it ends", ',
    ),
    (
        "`select from requests where enrollment_id = $1 for update`, waited.ID)",
        "`select from `+held.table+` where enrollment_id = $1 for update`, old[held.place].ID)",
    ),
    ("\t\twaited, overtaken := old[0], old[1]\n", "\t\tovertaken := old[1]\n"),
):
    assert block.count(old) == 1, old
    block = block.replace(old, new)
block = "".join("\t" + line if line.strip() else line for line in block.splitlines(keepends=True))
text = (
    text[:start]
    + "\tfor _, held := range []struct {\n\t\twhat, table string\n\t\tplace       int\n\t}{\n"
    + '\t\t{"the requests of another old one", "requests", 0},\n\t\t{"its grant", "grants", 1},\n\t} {\n'
    + block
    + "\t}\n"
    + text[end:]
)
test.write_text(text)

ends_go = "internal/cipher/ends/ends.go"
fault(
    "nats-cut-answers-kept-in-memory.patch",
    ends_go,
    (
        '"answered_at is not null and found_at <= clock_timestamp() - $2::interval", lastsElsewhere)',
        '"number = any($3) and found_at <= clock_timestamp() - $2::interval", lastsElsewhere, answeredHere)',
    ),
    ('\t\tasked = " and answered_at is null"\n', '\t\tasked = " and not (number = any($1))"\n'),
    (
        "where finished_at is null and found_at is not null`+asked+` order by number`)\n",
        "where finished_at is null and found_at is not null`+asked+` order by number`, answeredArgs(s)...)\n",
    ),
    (
        "\treturn open, unfound, nil\n}\n",
        "\treturn open, unfound, nil\n}\n\nvar answeredHere = []int64{}\n\nfunc answeredArgs(s Store) []any {\n"
        "\tif !s.OtherServers {\n\t\treturn nil\n\t}\n\treturn []any{answeredHere}\n}\n",
    ),
    ('\t\tdone = "answered_at"\n', "\t\tansweredHere = append(answeredHere, numbers...)\n\t\treturn nil\n"),
)
fault(
    "nats-cut-row-closes-at-the-logins-end.patch",
    ends_go,
    (
        '\t\treturn nil, 0, fmt.Errorf("ends: find the new rows: %w", err)\n\t}\n',
        '\t\treturn nil, 0, fmt.Errorf("ends: find the new rows: %w", err)\n\t}\n'
        "\tif _, err := s.Pool.Exec(ctx, `update `+s.table(\"nats_cuts\")+` set finished_at = clock_timestamp()\n"
        "\t\twhere finished_at is null and found_at <= clock_timestamp() - interval '20 seconds'`); err != nil {\n"
        "\t\treturn nil, 0, err\n\t}\n",
    ),
)
