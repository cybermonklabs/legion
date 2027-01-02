"""Writes the second commit's files: the points of the review of #23205."""
import pathlib
import shutil

root = pathlib.Path("/legion/scratch/tmp/impl/alone/s4")
envoy = root / "b/packages/envoy"
for path in ("loginroutes/loginroutes.go", "api/handlers_nats_hold.go", "api/handlers_nats_ends.go", "api/nats_ends_test.go"):
    (envoy / "internal/cipher" / path).parent.mkdir(parents=True, exist_ok=True)
    shutil.copy(root / "r205/packages/envoy/internal/cipher" / path, envoy / "internal/cipher" / path)
shutil.copy(root / "a/packages/envoy/ARCHITECTURE.md", envoy / "ARCHITECTURE.md")


def change(path, *pairs):
    path = envoy / path
    text = path.read_text()
    for old, new in pairs:
        assert text.count(old) == 1, (path.name, text.count(old), old[:90])
        text = text.replace(old, new)
    path.write_text(text)


change(
    "internal/cipher/loginroutes/loginroutes.go",
    (
        "// take, in one form for each program that answers them.\npackage loginroutes\n",
        "// take, in one form for each program that answers them. TokenFault and EntryNames also judge the callers of the\n"
        "// writer hold's routes, and TokenFault the readers of its row.\npackage loginroutes\n",
    ),
    (
        "// of every service's token at the hub. The operator's commands mint ten minutes.\n",
        "// of every service's token at the hub (longestServiceToken in internal/cipher/natscallout). The operator's\n"
        "// commands mint ten minutes.\n",
    ),
    (
        "	// which the NATS hub refuses it and its connections are cut.\n	Confirms []string `json:\"confirms\"`\n",
        "	// which the NATS hub refuses it and its connections are cut. The broker's own 200 has both, and so cut and the\n"
        "	// two counts too.\n	Confirms []string `json:\"confirms\"`\n",
    ),
    (
        "	// The halves of the end that stand: broker, or an empty list where none does.\n",
        "	// The halves of the end that stand: broker, or an empty list where none does. The broker's own 409 always has\n"
        "	// broker.\n",
    ),
)
change(
    "internal/cipher/api/handlers_nats_hold.go",
    ("	// kubernetes_account, cut_off or issuer_unavailable.\n", "	// kubernetes_account or issuer_unavailable.\n"),
)
change(
    "internal/cipher/api/handlers_nats_ends.go",
    ("	if len(confirms) < 2 {\n", "	if atBroker != nil || atLogin != nil {\n"),
)
change(
    "ARCHITECTURE.md",
    (
        "which comes for one half alone too, so that after a restore the log has every end that stood anywhere.\n",
        "which comes for one half alone too, so that after a restore the log has every end of which a half was confirmed.\n",
    ),
)
change(
    "internal/cipher/api/nats_ends_test.go",
    (
        "func TestAnEndWhereNothingIsCutStandsAtTheRoutesAlone(t *testing.T) {\n	t.Parallel()\n	rig := newEndsRig(t)\n",
        "//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).\n"
        "func TestAnEndWhereNothingIsCutStandsAtTheRoutesAlone(t *testing.T) {\n"
        "	var logged logtest.Buffer\n	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))\n	rig := newEndsRig(t)\n",
    ),
    (
        "	rig.requireNothingEnded(t, \"where nothing is cut\")\n	ownCall()",
        "	rig.requireNothingEnded(t, \"where nothing is cut\")\n"
        "	var told []map[string]any\n"
        "	for _, line := range logtest.JSONLines(t, logged.String()) {\n"
        "		if line[\"msg\"] == \"login: an operator's act was stored\" {\n"
        "			told = append(told, line)\n"
        "		}\n"
        "	}\n"
        "	if len(told) != 1 || told[0][\"pod_uid\"] != endedPodUID || told[0][\"by\"] != holdOperatorAccount || fmt.Sprint(told[0][\"confirms\"]) != \"[broker]\" ||\n"
        "		rig.count(`select count(*) from service_ends where record = $1 and ended_at = $2::text::timestamptz`, endedPodUID, told[0][\"at\"]) != 1 {\n"
        "		t.Errorf(\"the log tells of the end where nothing is cut as %v, want one line with the pod, the operator, the broker's half and the time that it stored\", told)\n"
        "	}\n"
        "	ownCall()",
    ),
    ("	\"errors\"\n	\"net/http\"\n", "	\"errors\"\n	\"fmt\"\n	\"log/slog\"\n	\"net/http\"\n"),
    (
        "	\"github.com/sjawhar/envoy/internal/cipher/store/storetest\"\n	\"github.com/sjawhar/envoy/internal/testwait\"\n",
        "	\"github.com/sjawhar/envoy/internal/cipher/store/storetest\"\n	\"github.com/sjawhar/envoy/internal/logtest\"\n	\"github.com/sjawhar/envoy/internal/testwait\"\n",
    ),
)
