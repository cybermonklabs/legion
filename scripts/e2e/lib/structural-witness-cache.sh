# shellcheck shell=bash
# The dependency cache of the Jobs of scripts/e2e/structural-witness-job.sh: a restore of a cache
# object, the content check of a checkout object, and a write of an object where it is absent.
# Sourced, never run: it defines structural_witness_bounded, the structural_witness_cache_*
# functions, structural_witness_verify_checkout, structural_witness_bun_cache_name and
# structural_witness_browsers_name. The driver writes its text into each Job's script, after
# scripts/e2e/lib/dispatch-driver.sh's and ahead of the script itself, since a Job restores the
# cache before it holds a checkout; structural-witness-cache.test.ts runs it over crafted objects.
# Callers supply CACHE, CACHE_MAX_OBJECT, CACHE_MAX_UNPACKED, CACHE_COMMAND_SECONDS,
# CACHE_MAX_MEMBERS_CHECKOUT, CACHE_MAX_MEMBERS_BUN, CACHE_MAX_MEMBERS_BROWSERS,
# CACHE_UNPINNED_USED, OUT, SRC, BUN_INSTALL_CACHE_DIR, PLAYWRIGHT_BROWSERS_PATH, SWJ_CACHE_BUCKET,
# SWJ_CACHE_PREFIX, SWJ_CACHE_PINS and SWJ_CACHE_READ_UNPINNED, and the functions
# structural_witness_storage_curl, structural_witness_storage_name and structural_witness_step.

# structural_witness_bounded <seconds> <command...>: the command, stopped once it has run
# <seconds>, with its status, which is 124 or 137 where it was stopped. timeout --foreground stays
# in the caller's process group, which the step's stop signals, and runs a shell there that starts
# the command in a group of its own. Any TERM that shell gets, from timeout at the bound or from
# the step's stop, it passes to the command's group, with a KILL 3 s later where the group still
# runs, so either ends the command and what it started in its group, as the zstd that tar runs or
# a git that go runs, even where they ignore TERM. The step's stop KILLs its group 5 s after its
# TERM, and a shell that KILL ends sends no KILL of its own, so the shell's must come first. A
# plain timeout leads a group of its own, which the step's stop never reaches.
structural_witness_bounded() {
  local seconds=$1
  shift
  # <&0 keeps the caller's stdin, which the command may read as a pipe, for the background job:
  # bash gives a background job /dev/null where job control is off.
  # shellcheck disable=SC2016 # the inner shell's own variables
  timeout --foreground -k 10 "$seconds" bash -c '
    end() {
      [ -n "$!" ] || exit 143
      kill -TERM -- "-$!" 2> /dev/null
      for _ in 1 2 3; do
        kill -0 -- "-$!" 2> /dev/null || exit 143
        sleep 1
      done
      kill -KILL -- "-$!" 2> /dev/null
      exit 143
    }
    trap end TERM
    set -m
    "$@" <&0 &
    wait "$!"' bounded "$@"
}
# structural_witness_cache_bounded <command...>: structural_witness_bounded at
# CACHE_COMMAND_SECONDS, which logs the stop.
structural_witness_cache_bounded() {
  local rc=0
  structural_witness_bounded "$CACHE_COMMAND_SECONDS" "$@" || rc=$?
  case "$rc" in
    124) echo "$1 did not end within $CACHE_COMMAND_SECONDS s, so it was stopped" >&2 ;;
    137) echo "$1 was killed" >&2 ;;
  esac
  return "$rc"
}
# structural_witness_cache_sha256 <file>: sha256sum's line for <file> in <file>.sha256, which
# structural_witness_cache_record reads, or status 1 and no such file.
structural_witness_cache_sha256() {
  structural_witness_cache_bounded sha256sum -- "$1" > "$1.sha256" || { rm -f -- "$1.sha256"; return 1; }
}
structural_witness_cache_curl() { # structural_witness_cache_curl <curl argument...>: structural_witness_storage_curl with the cache's limits, printing the HTTP status
  structural_witness_storage_curl -sS --max-time 1800 --speed-limit 1000000 --speed-time 60 -w '%{http_code}' "$@"
}
structural_witness_cache_exists() { # structural_witness_cache_exists <name>: 0 where the object exists, 1 where it does not, 2 where the read failed
  local code
  code=$(structural_witness_cache_curl -o /dev/null \
    "https://storage.googleapis.com/storage/v1/b/$SWJ_CACHE_BUCKET/o/$(structural_witness_storage_name "$SWJ_CACHE_PREFIX/$1")") || return 2
  case "$code" in
    200) return 0 ;;
    404) return 1 ;;
    *) return 2 ;;
  esac
}
structural_witness_cache_get() { # structural_witness_cache_get <name> <file> [<generation>]: 0 with the object, at that generation where one is given, in <file> and its generation in <file>.generation, 1 where it is absent, 2 where the read failed, 3 where it is over CACHE_MAX_OBJECT bytes
  local code rc=0
  code=$(structural_witness_cache_curl --max-filesize "$CACHE_MAX_OBJECT" -D "$2.headers" -o "$2" \
    "https://storage.googleapis.com/storage/v1/b/$SWJ_CACHE_BUCKET/o/$(structural_witness_storage_name "$SWJ_CACHE_PREFIX/$1")?alt=media${3:+&generation=$3}") || rc=$?
  if [ "$rc" -ne 0 ]; then
    rm -f -- "$2"
    # 63 is curl's exit for a body over --max-filesize.
    [ "$rc" -ne 63 ] || return 3
    return 2
  fi
  case "$code" in
    200) tr -d '\r' < "$2.headers" | awk -F ': ' 'tolower($1) == "x-goog-generation" { print $2 }' > "$2.generation" &&
      [ -s "$2.generation" ] || return 2 ;;
    404) rm -f -- "$2"; return 1 ;;
    *) echo "reading $1 answered $code" >&2; rm -f -- "$2"; return 2 ;;
  esac
}
structural_witness_cache_put() { # structural_witness_cache_put <name> <file>: 0 with its generation in <file>.generation where this Job wrote it, 1 where it was there already, 2 where the write failed
  local code
  code=$(structural_witness_cache_curl -o "$2.put" -X POST -H 'Content-Type: application/octet-stream' -T "$2" \
    "https://storage.googleapis.com/upload/storage/v1/b/$SWJ_CACHE_BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$(structural_witness_storage_name "$SWJ_CACHE_PREFIX/$1")") || return 2
  case "$code" in
    200) jq -er .generation "$2.put" > "$2.generation" || return 2 ;;
    412) return 1 ;;
    *) echo "writing $1 answered $code: $(head -c 300 "$2.put")" >&2; return 2 ;;
  esac
}
structural_witness_cache_record() { # structural_witness_cache_record <use> <name> <file> [<reason>]: its line in cache-objects, with - for a generation or sha256 the Job did not get; the sha256 is the one structural_witness_cache_sha256 wrote
  local generation=- sha256=-
  [ ! -s "$3.generation" ] || generation=$(cat "$3.generation")
  [ ! -s "$3.sha256" ] || read -r sha256 _ < "$3.sha256"
  printf '%s %s %s %s%s\n' "$1" "$SWJ_CACHE_PREFIX/$2" "$generation" "$sha256" "${4:+ $4}" >> "$OUT/cache-objects"
}
structural_witness_cache_pin_of() { # structural_witness_cache_pin_of <name>: the <generation>:<sha256> --cache-pin gives the object, or status 1 where it gives none
  local pin pins
  read -r -a pins <<< "$SWJ_CACHE_PINS"
  for pin in "${pins[@]}"; do
    [ "${pin%%=*}" != "$1" ] || { printf '%s\n' "${pin#*=}"; return 0; }
  done
  return 1
}
# structural_witness_cache_restore <name> <directory> <absent marker> <commit> <max members>
# [tar argument...]: the object unpacked into a directory of its own, then moved into <directory>,
# whose entries stay where both hold one. A checkout object, whose <commit> is given, is used once
# structural_witness_verify_checkout has made the commit's checkout from it, and is recorded as
# content-checked. A dependency, whose <commit> is empty, is read at its pin's generation alone and
# must have its sha256 where --cache-pin names it, and is recorded as pinned; an unpinned one is
# read only where SWJ_CACHE_READ_UNPINNED is 1, and is recorded as unpinned. An object over
# CACHE_MAX_OBJECT bytes is rejected, and so, before anything of it is unpacked, is one that holds
# no member or over <max members> members, as `tar -tv` lists those the tar arguments select, or
# whose members hold over CACHE_MAX_UNPACKED bytes, either by the sizes tar lists or by the bytes
# tar writes when it extracts them to `wc -c` (`tar -xO`), which counts them all: an object whose
# members write past the bound is rejected once the count ends, or once CACHE_COMMAND_SECONDS does.
# The listed sizes alone do not bound what tar writes: a sparse member of the old PAX forms lists
# the size its header claims and writes whatever its map holds, holes as zeros, which a filesystem
# such as gVisor's stores as written. Every size is compared so that one that is no number, or
# past bash's integers, rejects the object. So is any object read and not restored, and one that a
# command stopped at CACHE_COMMAND_SECONDS left unread. tar reads through each member's data to
# reach the next header, so a member whose header claims a large size makes the listing last as
# long as decompressing that size, whatever the object's own size: CACHE_COMMAND_SECONDS, not the
# byte or member bounds, is what ends it. Wherever no object is restored the marker is made, so the
# step after the fetch writes the object if it is absent; a checkout object restored whole leaves
# <directory>.restored, without which the checkout step uses nothing of <directory>.
structural_witness_cache_restore() {
  local name=$1 dir=$2 marker=$3 commit=$4 max_members=$5 archive=$CACHE/$1 unpack=$CACHE/unpack rc=0 start=$SECONDS
  local use=unpinned pin="" generation="" sha256="" reason="" listed members unpacked written step got
  shift 5
  if [ -n "$commit" ]; then
    use=content-checked
  elif pin=$(structural_witness_cache_pin_of "$name"); then
    use=pinned generation=${pin%%:*} sha256=${pin#*:}
    echo "$name is pinned at generation $generation, sha256 $sha256"
  elif [ "$SWJ_CACHE_READ_UNPINNED" != 1 ]; then
    echo "$name is not read: a run of both sides with no --grep reads it only where --cache-pin pins it, so the Job fetches from the network"
    : > "$marker"
    return 0
  fi
  structural_witness_cache_get "$name" "$archive" "$generation" || rc=$?
  case "$rc" in
    0)
      echo "read $name, generation $(cat "$archive.generation"), $(du -m "$archive" | cut -f 1) MiB, in $((SECONDS - start)) s"
      step=$SECONDS
      # shellcheck disable=SC2016 # awk's own fields, in the listing's count
      if ! structural_witness_cache_bounded rm -rf -- "$unpack" "$unpack".*; then
        reason="emptying $unpack failed or did not end within $CACHE_COMMAND_SECONDS s"
      elif ! structural_witness_cache_sha256 "$archive"; then
        reason="reading its sha256 failed or did not end within $CACHE_COMMAND_SECONDS s"
      elif [ -n "$generation" ] && [ "$(cat "$archive.generation")" != "$generation" ]; then
        reason="its generation $(cat "$archive.generation") is not the pinned $generation"
      elif [ -n "$sha256" ] && { ! read -r got _ < "$archive.sha256" || [ "$got" != "$sha256" ]; }; then
        reason="its sha256 is not the pinned $sha256"
      elif ! listed=$(
        set -o pipefail
        structural_witness_cache_bounded tar --zstd -tvf "$archive" --numeric-owner "$@" |
          structural_witness_cache_bounded awk '$3 ~ /^[0-9]+$/ { n++; size += $3; next } { bad = 1 }
            END { if (bad) exit 1; printf "%d %.0f\n", n, size }'
      ); then
        reason="listing its members failed, read an entry of no size, or did not end within $CACHE_COMMAND_SECONDS s"
      else
        echo "read the sha256 of $name and listed its members in $((SECONDS - step)) s"
        read -r members unpacked <<< "$listed"
        if ! [ "${members:-0}" -gt 0 ] 2> /dev/null; then
          reason="it holds no member to unpack"
        elif ! [ "$members" -le "$max_members" ] 2> /dev/null; then
          reason="it holds $members members, over $max_members"
        elif ! [ "${unpacked:-x}" -le "$CACHE_MAX_UNPACKED" ] 2> /dev/null; then
          reason="it unpacks to over $CACHE_MAX_UNPACKED bytes"
        # No `head -c` stops the count past the bound: the image's head (uutils) at times never
        # ends on this pipe, even with an object under the bound, which would then be rejected.
        elif ! written=$(
          set -o pipefail
          structural_witness_cache_bounded tar --zstd -xOf "$archive" "$@" | structural_witness_cache_bounded wc -c
        ) || ! [ "$written" -le "$CACHE_MAX_UNPACKED" ] 2> /dev/null; then
          reason="its members write over $CACHE_MAX_UNPACKED bytes, or counting what they write failed or did not end within $CACHE_COMMAND_SECONDS s"
        elif ! { echo "counted the $written bytes its members write, in $((SECONDS - step)) s" &&
          mkdir -p "$unpack" "$dir" && structural_witness_cache_bounded tar -C "$unpack" --zstd -xf "$archive" "$@"; }; then
          reason="it does not unpack, or did not unpack within $CACHE_COMMAND_SECONDS s"
        else
          echo "unpacked $name, whose $members members hold $unpacked bytes, in $((SECONDS - step)) s"
          [ -z "$commit" ] || structural_witness_verify_checkout "$unpack" "$commit" || reason="it fails its check"
        fi
      fi
      # shellcheck disable=SC2016 # the arguments bash -c expands itself
      if [ -z "$reason" ] && ! structural_witness_cache_bounded bash -c \
        'shopt -s dotglob nullglob; for entry in "$1"/*; do [ -e "$2/${entry##*/}" ] || mv -- "$entry" "$2/" || exit 1; done' \
        merge "$unpack" "$dir"; then
        reason="moving it into $dir failed or did not end within $CACHE_COMMAND_SECONDS s"
        # Some of its entries may be in place: an unpinned one's bytes may reach what the Job builds.
        # A checkout's part is removed; where the removal fails, the missing <directory>.restored
        # still keeps the checkout step from using it.
        [ "$use" != unpinned ] || : > "$CACHE_UNPINNED_USED"
        [ -z "$commit" ] || structural_witness_cache_bounded rm -rf -- "$dir"
      fi
      if [ -z "$reason" ]; then
        structural_witness_cache_record "$use" "$name" "$archive"
        [ "$use" != unpinned ] || : > "$CACHE_UNPINNED_USED"
        [ -z "$commit" ] || : > "$dir.restored"
        echo "restored $name into $dir in $((SECONDS - start)) s"
      else
        structural_witness_cache_record rejected "$name" "$archive" "$reason"
        echo "$name is rejected, since $reason: fetching from the network, and the object stays as it is"
        : > "$marker"
      fi
      structural_witness_cache_bounded rm -rf -- "$unpack" "$unpack".*
      ;;
    1)
      if [ -n "$generation" ]; then
        structural_witness_cache_record rejected "$name" "$archive" "the pinned generation $generation is absent"
        echo "$name has no generation $generation: fetching from the network"
      else
        echo "$name is absent: fetching from the network, and a step after the fetch writes it"
      fi
      : > "$marker"
      ;;
    3)
      structural_witness_cache_record rejected "$name" "$archive" "it is over $CACHE_MAX_OBJECT bytes"
      echo "$name is rejected, since it is over $CACHE_MAX_OBJECT bytes: fetching from the network, and the object stays as it is"
      : > "$marker"
      ;;
    *)
      [ -z "$generation" ] || structural_witness_cache_record rejected "$name" "$archive" "reading the pinned generation $generation failed"
      echo "reading $name failed after $((SECONDS - start)) s: fetching from the network"
      ;;
  esac
  structural_witness_cache_bounded rm -f -- "$archive" "$archive".*
  return 0
}
# structural_witness_cache_save <name> <directory> <top>: the directory packed under <top>/, its
# bare contents where <top> is ., and written as the object where it is still absent and this Job
# has used no unpinned object.
structural_witness_cache_save() {
  local name=$1 dir=$2 top=$3 archive=$CACHE/$1 rc=0 start=$SECONDS
  if [ -f "$CACHE_UNPINNED_USED" ]; then
    echo "$name is not written: this Job used an unpinned cache object, and what it built since may hold that object's bytes"
    return 0
  fi
  if structural_witness_cache_exists "$name"; then
    echo "$name is there already, so this Job does not write it"
    return 0
  fi
  # Only member names change: a symbolic link keeps the target it names.
  if ! structural_witness_cache_bounded tar -C "$dir" --transform "flags=rh;s,^\\.,$top," --zstd -cf "$archive" .; then
    echo "packing $name failed or did not end within $CACHE_COMMAND_SECONDS s, so it is not written"
    structural_witness_cache_bounded rm -f -- "$archive"
    return 0
  fi
  echo "packed $name, $(du -m "$archive" | cut -f 1) MiB, in $((SECONDS - start)) s"
  if ! structural_witness_cache_sha256 "$archive"; then
    echo "reading the sha256 of $name failed or did not end within $CACHE_COMMAND_SECONDS s, so it is not written"
    structural_witness_cache_bounded rm -f -- "$archive" "$archive".*
    return 0
  fi
  start=$SECONDS
  structural_witness_cache_put "$name" "$archive" || rc=$?
  case "$rc" in
    0)
      structural_witness_cache_record written "$name" "$archive"
      echo "wrote $name, generation $(cat "$archive.generation"), in $((SECONDS - start)) s"
      ;;
    1) echo "another Job wrote $name first" ;;
    *) echo "writing $name failed after $((SECONDS - start)) s" ;;
  esac
  structural_witness_cache_bounded rm -f -- "$archive" "$archive".*
  return 0
}
# structural_witness_verify_checkout <dir> <commit>: 0 where <dir>, which holds the .git/objects of
# a checkout object, then holds <commit>'s checkout made from them alone. A real object store holds
# files and directories alone, each file of one link, so anything else is a rejected object: a
# symbolic link could lead the check into the objects of another checkout of this Job, a FIFO named
# like a loose object holds git fsck at its open, and a file of many links is one file a copy writes
# out once for each. stat reads each entry's type and link count, so the check does not rest on the
# type a directory listing reports, which find's own type test may take. The files' apparent size,
# which counts a sparse file whole, and the size their objects inflate to are each held to
# CACHE_MAX_UNPACKED. A fresh repository takes hard links to the packs and loose objects and nothing
# else, so no byte of them is written again, names the commit as HEAD and as its one shallow
# commit, and checks out the commit's tree once git fsck has checked every object against its hash
# and found that tree whole; git fsck failing is a rejected object, as is any command here that does
# not end within CACHE_COMMAND_SECONDS. The object's index, files, config, hooks and refs are never
# unpacked: any of them could carry other bytes than the commit's past a check of HEAD, or run a
# command.
structural_witness_verify_checkout() {
  local dir=$1 commit=$2 fresh=$1.verified step=$SECONDS entry size rc=0
  # shellcheck disable=SC2016 # awk's own fields
  if ! structural_witness_cache_bounded find "$dir" -exec stat -c '%h|%F|%n' -- {} + > "$fresh.entries" ||
    ! entry=$(structural_witness_cache_bounded awk -F '|' '{ name = $0; sub(/^[^|]*\|[^|]*\|/, "", name) }
      $2 != "regular file" && $2 != "regular empty file" && $2 != "directory" { print "an entry that is neither a regular file nor a directory (" $2 "): " name; exit }
      $2 != "directory" && $1 > 1 { print "a file of more than one link: " name; exit }' "$fresh.entries"); then
    echo "reading the object's entries failed or did not end within $CACHE_COMMAND_SECONDS s"
    return 1
  fi
  [ -z "$entry" ] || { echo "the object holds $entry"; return 1; }
  size=$(structural_witness_cache_bounded du -s --apparent-size --block-size=1 -- "$dir") ||
    { echo "reading the size of the object's files failed or did not end within $CACHE_COMMAND_SECONDS s"; return 1; }
  size=${size%%[[:space:]]*}
  [[ $size =~ ^[0-9]+$ ]] || { echo "du read the size of the object's files as [$size]"; return 1; }
  [ "$size" -le "$CACHE_MAX_UNPACKED" ] || { echo "the object's files hold $size bytes, over $CACHE_MAX_UNPACKED"; return 1; }
  if ! structural_witness_cache_bounded git init -q "$fresh" ||
    { [ -d "$dir/.git/objects/pack" ] &&
      ! structural_witness_cache_bounded find "$dir/.git/objects/pack" -maxdepth 1 -type f \( -name '*.pack' -o -name '*.idx' \) -exec cp -l -t "$fresh/.git/objects/pack/" -- {} +; } ||
    ! structural_witness_cache_bounded find "$dir/.git/objects" -mindepth 1 -maxdepth 1 -type d -name '[0-9a-f][0-9a-f]' -exec cp -R -l -t "$fresh/.git/objects/" -- {} +; then
    echo "linking the object's objects into a fresh repository failed or did not end within $CACHE_COMMAND_SECONDS s"
    return 1
  fi
  # A line that is no size, as `<oid> missing`, is no object read whole, and its leading digits
  # would read as a size.
  # shellcheck disable=SC2016 # awk's own fields
  if ! structural_witness_cache_bounded git -C "$fresh" cat-file --batch-all-objects --batch-check='%(objectsize)' > "$fresh.sizes" ||
    ! size=$(structural_witness_cache_bounded awk '$1 ~ /^[0-9]+$/ { size += $1; next } { bad = 1 }
      END { if (bad) exit 1; printf "%.0f\n", size }' "$fresh.sizes"); then
    echo "listing the object's objects failed, read an object of no size, or did not end within $CACHE_COMMAND_SECONDS s"
    return 1
  fi
  [ "$size" -le "$CACHE_MAX_UNPACKED" ] || { echo "the object's objects inflate to $size bytes, over $CACHE_MAX_UNPACKED"; return 1; }
  if ! printf '%s\n' "$commit" > "$fresh/.git/shallow" ||
    ! structural_witness_cache_bounded git -C "$fresh" update-ref --no-deref HEAD "$commit"; then
    echo "the object holds no commit $commit"
    return 1
  fi
  structural_witness_cache_bounded git -C "$fresh" fsck --full --strict --no-dangling --no-progress > "$fresh.fsck" 2>&1 || rc=$?
  case "$rc" in
    0) ;;
    124 | 137)
      echo "git fsck --full --strict did not end within $CACHE_COMMAND_SECONDS s"
      return 1
      ;;
    *)
      head -n 20 "$fresh.fsck"
      echo "git fsck --full --strict failed after $((SECONDS - step)) s"
      return 1
      ;;
  esac
  echo "git fsck --full --strict passed in $((SECONDS - step)) s"
  step=$SECONDS
  structural_witness_cache_bounded git -C "$fresh" read-tree --reset -u HEAD ||
    { echo "checking out the tree of $commit failed or did not end within $CACHE_COMMAND_SECONDS s"; return 1; }
  echo "checked out the tree of $commit from the checked objects in $((SECONDS - step)) s"
  structural_witness_cache_bounded rm -rf -- "$dir" && structural_witness_cache_bounded mv -- "$fresh" "$dir"
}
structural_witness_cache_checkout() { # structural_witness_cache_checkout <marker> <dir> <commit>
  structural_witness_cache_restore "legion-$3.tar.zst" "$2" "$1" "$3" "$CACHE_MAX_MEMBERS_CHECKOUT" --strip-components=1 repo/.git/objects
}
structural_witness_cache_save_checkout() { structural_witness_cache_save "legion-$2.tar.zst" "$1" repo; }
structural_witness_bun_cache_name() { # structural_witness_bun_cache_name <dir>: the bun cache object for the bun.lock in <dir>
  local sum
  sum=$(structural_witness_cache_bounded sha256sum "$1/bun.lock") || return 1
  printf 'bun-cache-%s.tar.zst' "${sum:0:16}"
}
structural_witness_cache_bun() { # structural_witness_cache_bun <marker> <dir>: the bun cache for the bun.lock in <dir>, into BUN_INSTALL_CACHE_DIR
  local name
  name=$(structural_witness_bun_cache_name "$2") || { echo "$2/bun.lock cannot be read, so no bun cache is restored"; return 0; }
  structural_witness_cache_restore "$name" "$BUN_INSTALL_CACHE_DIR" "$1" "" "$CACHE_MAX_MEMBERS_BUN" --strip-components=1
}
structural_witness_cache_save_bun() {
  local name
  name=$(structural_witness_bun_cache_name "$1") || return 0
  structural_witness_cache_save "$name" "$BUN_INSTALL_CACHE_DIR" bun-cache
}
# structural_witness_browsers_name: the browsers' object, named by the one playwright-core version
# bun.lock pins, which fixes the browser builds `playwright install` fetches.
structural_witness_browsers_name() {
  local pins
  pins=$(structural_witness_cache_bounded grep -o '"playwright-core@[^"]*"' "$SRC/bun.lock") &&
    pins=$(structural_witness_cache_bounded sort -u <<< "$pins") || return 1
  [[ -n $pins && $pins != *$'\n'* ]] || return 1
  pins=${pins#\"playwright-core@}
  printf 'playwright-chromium-%s.tar.zst' "${pins%\"}"
}
structural_witness_cache_browsers() { # structural_witness_cache_browsers <marker>
  local name
  name=$(structural_witness_browsers_name) || { echo "bun.lock pins no one playwright-core version, so the browsers are not restored"; return 0; }
  structural_witness_cache_restore "$name" "$PLAYWRIGHT_BROWSERS_PATH" "$1" "" "$CACHE_MAX_MEMBERS_BROWSERS"
}
structural_witness_cache_save_browsers() {
  local name
  name=$(structural_witness_browsers_name) || return 0
  structural_witness_cache_save "$name" "$PLAYWRIGHT_BROWSERS_PATH" .
}
# structural_witness_cache_step <label> <restore command...>: with --cache, the step cache-<label>,
# which gives the restore its marker, $CACHE/<label>.absent, as its first argument.
structural_witness_cache_step() {
  local label=$1
  shift
  [ -z "$SWJ_CACHE_BUCKET" ] || structural_witness_step "cache-$label" "$1" "$CACHE/$label.absent" "${@:2}"
}
# structural_witness_cache_save_step <label> <save command...>: the step cache-<label>-save, where
# cache-<label> made its marker.
structural_witness_cache_save_step() {
  local label=$1
  shift
  [ ! -f "$CACHE/$label.absent" ] || structural_witness_step "cache-$label-save" "$@"
}
