import sys
b="/legion/scratch/tmp/infra8609/wt/scripts/e2e/"
def edit(p,*pairs):
    s=open(b+p).read()
    for x,y in pairs:
        if s.count(x)!=1: sys.exit(f"{p}: {s.count(x)} times: {x[:90]}")
        s=s.replace(x,y)
    open(b+p,"w").write(s)
edit("agent-recovery.sh",
('''        task: ([$work.attempts[] | select(.definition.role == "implementer" and .report == null) | .id] | first)};
''','''        task: ([$work.attempts[] | select(.definition.role == "implementer" and .report == null) | .id] | first)};
    def line: [.at, .kind, .id, .text];
'''),
('''    ([$talk | to_entries[] | select(.value | .at > $from and acts) | .key] | first) as $next |
''','''    ([$talk | to_entries[] | select(.value | .at > $from and said) | .key] | first) as $told |
    ([$talk | to_entries[] | select($told != null and .key > $told and (.value | acts)) | .key] | first) as $next |
    agent($work_before[0]; $agents_before[0]; $pod_before[0]) as $before |
'''),
('''      before: agent($work_before[0]; $agents_before[0]; $pod_before[0]),
''','''      before: $before,
      lost: ($talk_before[0] | map(line) - ($talk | map(line)) | length),
'''),
('''{reported: any($work_after[0].attempts[]; .definition.role == "implementer" and .report != null)}''','''{reported: any($work_after[0].attempts[]; .id == $before.task and .report != null)}'''),
('''      goes_on: ($next != null)}''','''      goes_on: ($next != null and any($talk[$next:][]; .kind == "call"))}'''),
('''      (if .after.task != .before.task and''','''      (if .lost > 0 then "the conversation has lost \\(.lost) of the lines that it had before the fault" else empty end),
      (if .after.task != .before.task and'''),
('''else "the agent did nothing after the fault" end)''','''else "the agent ran no command after the fault" end)'''),
('''    expect "$each" "the agent did nothing after the fault" talk-after "[$before,$cut,$told]"
''','''    expect "$each" "the agent ran no command after the fault" talk-after "[$before,$cut,$told]"
    expect "$each" "the agent ran no command after the fault" talk-after "[$before,$cut,$told,{\\"at\\":1110,\\"kind\\":\\"answer\\",\\"text\\":\\"I wait.\\"}]"
    expect "$each" "the conversation has lost 3 of the lines" talk-after "[$cut,$told,$goes]"
    expect "$each" "the task of the agent was T and is U" work-after '{"attempts":[{"id":"U","definition":{"role":"implementer"},"report":{"id":"r"}}]}'
    good "$each"
    expect "$each" "" talk-after "$(jq -c '[.[:3][], {at: 1001, id: "9", kind: "call", text: "{}"}, .[3:][]]' "$work/talk-after.json")"
'''),
('''    expect "$each" "the task of the agent was T and is U" work-after '{"attempts":[{"id":"U","definition":{"role":"implementer"},"report":null}]}'
''','''    expect "$each" "the task of the agent was T and is U" work-after '{"attempts":[{"id":"U","definition":{"role":"implementer"},"report":null}]}'
'''),
('''" any(.[]; .at > $fault[0] and acts)' "$dir/talk-after.json"''' if False else '''"$talk"' any(.[]; .at > $fault[0] and acts)' "$dir/talk-after.json"''','''"$talk"'
    ([to_entries[] | select(.value | .at > $fault[0] and said) | .key] | first) as $told | $told != null and any(.[$told:][]; .kind == "call")' "$dir/talk-after.json"'''),
)
edit("agent-staging.ts",
('''      if git -c safe.directory='*' --git-dir "\\${o%/objects}" cat-file -e '${sha}^{commit}' 2>/dev/null; then echo held; exit; fi
''','''      look() { GIT_NO_LAZY_FETCH=1 git -c safe.directory='*' --git-dir "\\${o%/objects}" cat-file "$1" '${sha}' 2>/dev/null; }
      if [ "$(look -t)" = commit ]; then echo held; exit; fi
      code=0; look -e || code=$?
      [ "$code" = 1 ] || exit 1
'''))
edit("docs/agent-recovery.md",
("In both, the agent must go on with the same task in the same conversation.\nThe first request is each message that came into the conversation after the fault and before the agent did something.\n",
"In both, the agent must go on with the same task in the same conversation, and the conversation must still have each line that it had before the fault.\nThe agent goes on when it runs a command: an answer in words is not enough.\nThe first request is each message that came into the conversation after the fault and before the agent did something.\n"))
