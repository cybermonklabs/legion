# Whitelist values as well as keys. Arbitrary strings never become diagnostic metadata.
def hex($n): if type == "string" and test("^[a-f0-9]{" + ($n|tostring) + "}$") then . else null end;
def digits: if type == "string" and test("^[0-9]+$") then . else null end;
def filename: if type == "string" and test("^[A-Za-z0-9][A-Za-z0-9._-]*$") then . else null end;
def integer: if type == "number" then if . >= 0 and floor == . then . else null end else null end;
def boolean: if type == "boolean" then . else null end;
def uuid: if type == "string" and test("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$") then . else null end;
def timestamp:
  if type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$") then . else null end;
if $kind == "build" then
  {dispatch_commit:(.dispatch_commit|hex(40)),dispatch_tree:(.dispatch_tree|hex(40)),
   build_dirty:(.build_dirty|boolean),patch_sha256:(.patch_sha256|hex(64)),
   dispatch_binary_sha256:(.dispatch_binary_sha256|hex(64)),newest_migration:(.newest_migration|integer)}
  | if .dispatch_commit == null or .dispatch_binary_sha256 == null then error("invalid build identity") else . end
elif $kind == "seed" then
  {seed_dump_sha256:(.seed_dump_sha256|hex(64)),migration:(.migration|integer),
   check_passed:(.check_passed|boolean),dispatch_commit:(.dispatch_commit|hex(40)),restored_at:(.restored_at|timestamp)}
  | if .seed_dump_sha256 == null or .migration == null then error("invalid seed identity") else . end
elif $kind == "inputs" then
  if type != "array" or length == 0 then error("invalid staged inputs")
  else
    map({file:(.file|filename),sha256:(.sha256|hex(64)),generation:(.generation|digits)}
        | if .file == null or .sha256 == null or .generation == null then error("invalid staged input entry") else . end)
  end
elif $kind == "prepared" then
  {key:(.key|hex(16)),dispatch_commit:(.dispatch_commit|hex(40)),
   dispatch_binary_sha256:(.dispatch_binary_sha256|hex(64)),seed_dump_sha256:(.seed_dump_sha256|hex(64)),
   migration_before:(.migration_before|integer),migration_after:(.migration_after|integer),
   prepare_seconds:(.prepare_seconds|integer),backfill_wait_seconds:(.backfill_wait_seconds|integer),
   quiet_wait_seconds:(.quiet_wait_seconds|integer),comparison:(.comparison|boolean),
   block_index_excluded:(.block_index_excluded
     | if type == "object" and (.artifact_ids | type) == "array"
       then {seed_dump_sha256:(.seed_dump_sha256|hex(64)),artifact_ids:(.artifact_ids|map(uuid))}
       else null end),
   created_at:(.created_at|timestamp),last_used_at:(.last_used_at|timestamp)}
elif $kind == "gate" then
  {message_class,reported_total:(.fields.owed|integer),elapsed_seconds:(.fields.elapsed_seconds|integer)}
  | if .reported_total == null then null
    elif .message_class == "stack.sh: block-index backfill timeout" and .elapsed_seconds != null then
      . + {branch:"timeout",message:("stack.sh: Dispatch still owes \(.reported_total) block-index entries after \(.elapsed_seconds) s; see [withheld-by-export-policy]"),message_redacted:true}
    elif .message_class == "stack.sh: dispatch exited during block-index backfill" then
      . + {branch:"dispatch-exited",message:("stack.sh: Dispatch exited while the block index still owed \(.reported_total) entries; see [withheld-by-export-policy]"),message_redacted:true}
    else null end
else error("unknown metadata projection") end
