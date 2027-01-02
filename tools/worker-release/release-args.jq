# Planning decodes one family's command arguments. The final shared check
# validates every direct family. The worker comparison uses a smaller projection.
def invalid($message):
  if $ARGS.named.report_incompatible == true then $message | halt_error(42)
  else error($message)
  end;

def profile($family):
  (if type == "object" then .[$family] else null end) as $row
  | if ($row | type == "object")
       and ([$row.npm, $row.patch_paths, $row.paths] | all(type == "array"))
       and ($row.paths | length > 0)
       and (($row | has("content_decision") | not) or ($row.content_decision | type == "boolean"))
       and (($row | has("pre_build") | not) or
            ($row.pre_build | type == "string" and test("^\\.github/scripts/release-pack-prebuild-[a-z-]+\\.sh$")))
       and ($row.npm + $row.patch_paths + $row.paths
            | all(type == "string" and length > 0 and (explode | all(. != 0 and . != 10))))
       and all($row.patch_paths[]; . as $path | $path != "--" and ($row.paths | index($path) != null))
    then $row | {npm, patch_paths, paths, content_decision, pre_build}
    else invalid("invalid release arguments for \($family)")
    end;

if length != 1 then invalid("expected one release manifest") else .[0] end
| if $ARGS.named.family then
    profile($ARGS.named.family)
    | (.npm[] | "--npm", .),
      (if .content_decision then (if .pre_build then "--pre-build", .pre_build else empty end)
       else (.patch_paths[] | "--patch-path", .), "--", .paths[] end)
  else
    . as $manifest |
    ["legion", "pi_envoy", "pi_legion", "pi_dispatch", "claude_envoy"] +
    (if $ARGS.named.worker_projection == true then [] else ["legion_envoy", "codex_envoy", "pi_cipher", "claude_code_cipher",
      "codex_cipher", "claude_code_dispatch", "codex_dispatch"] end) |
    map(. as $family | {key: $family, value: ($manifest | profile($family))}) | from_entries
  end
