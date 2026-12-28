set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 9d3ea86770b742b1b3668387187841616107e638
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/task62.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/task62.patch
git apply --numstat /work/in/task62.patch | cut -f3 | LC_ALL=C sort | xargs sha256sum >"$report/changed.sha256"
printf '%s  %s\n' db0b2792381c76a9dbb9d04330f257a33be42623da2b53954c50b6f12048a211 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cat >"$report/verification.patch" <<'CHECKPATCH'
diff --git a/packages/daemon/internal/answer/tools_test.go b/packages/daemon/internal/answer/tools_test.go
--- a/packages/daemon/internal/answer/tools_test.go
+++ b/packages/daemon/internal/answer/tools_test.go
@@ -127,11 +127,14 @@
 	r := newRig(t, anthropicMessages)
 	for _, tc := range []struct {
 		name      string
+		dispatch  Dispatch
 		webSearch WebSearch
 		want      []string
 	}{
-		{name: "every tool", webSearch: fakeSearch{}, want: []string{"dispatch", "gh", "reply", "web_search"}},
-		{name: "no web_search", want: []string{"dispatch", "gh", "reply"}},
+		{name: "every tool", dispatch: fakeDispatch{}, webSearch: fakeSearch{}, want: []string{"dispatch", "gh", "reply", "web_search"}},
+		{name: "no web_search", dispatch: fakeDispatch{}, want: []string{"dispatch", "gh", "reply"}},
+		{name: "no dispatch", webSearch: fakeSearch{}, want: []string{"gh", "reply", "web_search"}},
+		{name: "neither optional tool", want: []string{"gh", "reply"}},
 	} {
 		t.Run(tc.name, func(t *testing.T) {
 			before := len(r.stand.requests())
@@ -141,7 +144,7 @@
 			)
 			req := r.request()
 			req.Question.ID = "q-" + strings.ReplaceAll(tc.name, " ", "-")
-			req.Dispatch, req.WebSearch = fakeDispatch{}, tc.webSearch
+			req.Dispatch, req.WebSearch = tc.dispatch, tc.webSearch
 			if reply := r.answer(req); reply.Fault != "" || reply.Kind != Answered {
 				t.Fatalf("reply = %+v", reply)
 			}
@@ -150,12 +153,87 @@
 				t.Fatalf("the stand-in got %d model requests for the answer; want 2", len(requests))
 			}
 			for i, request := range requests {
-				if got := toolNames(t, request.body); !slices.Equal(got, tc.want) {
-					t.Errorf("request %d offers %v; want %v", i+1, got, tc.want)
+				offered := toolNames(t, request.body)
+				announced := answerAnnouncement(t, request.body, req.Question.ID)
+				check := func(names []string, prompt string) string {
+					if !slices.Equal(names, tc.want) {
+						return "offered tools"
+					}
+					list := strings.Split(strings.ReplaceAll(prompt, "`", ""), ", ")
+					slices.Sort(list)
+					if !slices.Equal(list, names) {
+						return "prompt names"
+					}
+					return ""
+				}
+				if reason := check(offered, announced); reason != "" {
+					t.Fatalf("request %d failed %s: offers %q, announces %q, want %q", i+1, reason, offered, announced, tc.want)
+				}
+				reject := func(control, want string, names []string, prompt string) {
+					t.Helper()
+					if got := check(names, prompt); got != want {
+						t.Fatalf("request %d control %s failed %q, want %q", i+1, control, got, want)
+					}
+					t.Logf("request %d rejected %s at %s", i+1, control, want)
+				}
+				for _, name := range []string{"dispatch", "web_search", "gh", "reply"} {
+					changed := slices.Clone(offered)
+					if at := slices.Index(changed, name); at >= 0 {
+						reject("missing "+name, "offered tools", slices.Delete(changed, at, at+1), announced)
+					} else {
+						changed = append(changed, name)
+						slices.Sort(changed)
+						reject("disabled "+name, "offered tools", changed, announced)
+					}
+				}
+				reject("missing prompt name", "prompt names", offered, strings.Replace(announced, "`gh`", "", 1))
+				if i == 1 {
+					reject("extra final tool", "offered tools", append(slices.Clone(offered), addedTool), announced)
 				}
 			}
 		})
 	}
+}
+
+// Read only the current question's user message. Earlier answers in this same
+// conversation and tool schemas can also name tools.
+func answerAnnouncement(t *testing.T, body []byte, question string) string {
+	t.Helper()
+	var request struct {
+		Messages []struct {
+			Role    string          `json:"role"`
+			Content json.RawMessage `json:"content"`
+		} `json:"messages"`
+	}
+	if err := json.Unmarshal(body, &request); err != nil {
+		t.Fatal(err)
+	}
+	for _, message := range request.Messages {
+		if message.Role != "user" {
+			continue
+		}
+		var text string
+		if err := json.Unmarshal(message.Content, &text); err != nil {
+			var blocks []struct {
+				Text string `json:"text"`
+			}
+			if err := json.Unmarshal(message.Content, &blocks); err != nil {
+				t.Fatal(err)
+			}
+			for _, block := range blocks {
+				text += block.Text
+			}
+		}
+		if _, current, ok := strings.Cut(text, questionMark(question)); ok {
+			_, rest, hasList := strings.Cut(current, "Your tools now: ")
+			names, _, complete := strings.Cut(rest, ". ")
+			if hasList && complete {
+				return names
+			}
+		}
+	}
+	t.Fatalf("no tool announcement in the model's message for %s", question)
+	return ""
 }
 
 func TestAnswerRefusesAToolAddedInTheConfigurationDirectory(t *testing.T) {
diff --git a/scripts/e2e/answer-tools-text-audit.sh b/scripts/e2e/answer-tools-text-audit.sh
new file mode 100755
--- /dev/null
+++ b/scripts/e2e/answer-tools-text-audit.sh
@@ -0,0 +1,50 @@
+#!/usr/bin/env bash
+set -euo pipefail
+
+# Run from the repository root. All sentinels live in a disposable index.
+paths=(packages/daemon/internal/answer packages/daemon/internal/answerloop
+  packages/daemon/internal/prompts skills docs ':(top,glob)**/AGENTS.md'
+  ':(exclude,top)docs/plans' ':(exclude,top)docs/solutions')
+scan() {
+  git grep -n -i -E 'no tools|tool-less|toolless|without tools|never give' -- "${paths[@]}"
+}
+fixture=$(mktemp -d "${TMPDIR:-/tmp}/answer-tools.XXXXXXXX")
+(
+  cd "$fixture"
+  unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
+  git init -q
+  phrases=('No ToOlS' 'TooL-LesS' 'TooLLeSS' 'WithOut TOOLS' 'NeVER GIve')
+  for file in packages/daemon/internal/{answer,answerloop,prompts}/sample skills/sample docs/sample \
+    AGENTS.md nested/path/AGENTS.md docs/plans/sample docs/solutions/sample elsewhere/sample; do
+    mkdir -p "$(dirname "$file")"
+    printf '%s\n' "${phrases[@]}" >"$file"
+    git add -f -- "$file"
+    case "$file" in
+      docs/plans/*|docs/solutions/*|elsewhere/*) continue ;;
+    esac
+    for i in "${!phrases[@]}"; do
+      printf '%s:%d:%s\n' "$file" "$((i+1))" "${phrases[i]}" >>expected
+    done
+  done
+  scan >observed
+  LC_ALL=C sort expected >expected.sorted
+  LC_ALL=C sort observed >observed.sorted
+  diff -u expected.sorted observed.sorted
+  test "$(wc -l <observed)" -eq 35
+  printf 'Fixture matched all 35 included lines and excluded all 15 other lines.\n'
+)
+
+git ls-files -- "${paths[@]}" >"$fixture/inputs"
+for path in packages/daemon/internal/{answer,answerloop,prompts}/ skills/ docs/ AGENTS.md; do
+  if ! grep -q "^$path" "$fixture/inputs"; then
+    printf 'No tracked scan input at %s\n' "$path" >&2
+    exit 2
+  fi
+done
+printf 'Tracked scan inputs %d\n' "$(wc -l <"$fixture/inputs")"
+status=0
+scan || status=$?
+if (( status > 1 )); then
+  printf 'Git search failed with status %d\n' "$status" >&2
+  exit "$status"
+fi
CHECKPATCH
printf '%s  %s\n' 00c0aa8cec8b2aae7b292427f8882458a7caa1771edc4da393b0e921f2fc5967 "$report/verification.patch" | sha256sum --check
git apply "$report/verification.patch"
printf '%s  %s\n' ecd3bce1789dc6ba30aed554e7776fc1a11e50cc6d0dd2e83e18fd0287f8880b packages/daemon/internal/answer/tools_test.go 01afa6604dd72269e1f10c8707670210cfb398ed9376063b9ae4586b7204b29a scripts/e2e/answer-tools-text-audit.sh | sha256sum --check
cp .omp-pin "$report/omp-pin"
cp packages/daemon/internal/answer/tools_test.go scripts/e2e/answer-tools-text-audit.sh "$report/"
cat "$report/omp-pin"
status=0
# Use a disposable index to include new paths which git apply leaves untracked.
idx="$TMPDIR/tools.index"
env GIT_INDEX_FILE="$idx" git read-tree HEAD
git apply --numstat /work/in/task62.patch | cut -f3 >"$report/evaluated-files"
cat >>"$report/evaluated-files" <<'FILES'
packages/daemon/internal/answer/tools_test.go
scripts/e2e/answer-tools-text-audit.sh
FILES
env GIT_INDEX_FILE="$idx" git add -f --pathspec-from-file="$report/evaluated-files"
env GIT_INDEX_FILE="$idx" bash scripts/e2e/answer-tools-text-audit.sh >"$report/scan.log" 2>&1 || status=1
cat "$report/scan.log"
(cd packages/daemon && env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -v ./internal/config -run '^(TestTmuxAnswersNeedBrokerPodRegistration|TestAnswersBesideTheDispatchTokenBrokerStayOn)$') >"$report/stock.log" 2>&1 || status=1
cat "$report/stock.log"
for check in TestTmuxAnswersNeedBrokerPodRegistration TestAnswersBesideTheDispatchTokenBrokerStayOn; do
  grep -q -- "^--- PASS: $check " "$report/stock.log" || status=1
done
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
test "$(cat .bazelversion)" = 8.9.0
asset="$TMPDIR/bazel-8.9.0"
curl --fail --silent --show-error --location --max-time 150 --output "$asset" 'https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64' || curl --fail --silent --show-error --location --max-time 150 --output "$asset" 'https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64'
printf '%s  %s\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa "$asset" | sha256sum --check
install -m 755 "$asset" "$TMPDIR/bazel"
env LEGION_BASE_SHA="$(git rev-parse HEAD)" CI=1 "$TMPDIR/bazel" --batch --output_base=$TMPDIR/proof-bazel test --config=ci --jobs=4 --local_resources=memory=5600 --remote_max_connections=4 --nocache_test_results --build_event_json_file="$report/bep.json" //packages/daemon/internal/answer:answer_test --test_output=all --test_filter='^(TestAnswerOffersTheLoopToolsAndNoOther|TestAnswerRefusesAToolAddedInTheConfigurationDirectory)$' >"$report/positive.log" 2>&1 || status=$?
logs="$TMPDIR/proof-bazel/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/daemon/internal/answer/answer_test"
if [[ -d "$logs" ]]; then cp -a "$logs" "$report/tests"; fi
grep -E '^(ERROR:|FAILED:|//packages/daemon/internal/answer:)|--- (PASS|FAIL|SKIP): TestAnswer|request [12] rejected' "$report/positive.log" || true
exit "$status"
