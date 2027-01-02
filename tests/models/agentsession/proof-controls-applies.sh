#!/usr/bin/env bash
set -euo pipefail
repo=$PWD
model=tests/models/agentsession
control_dir=$model/proof-controls
entry=$(jq -ce '.models[] | select(.id == "agentsession")' tests/models/manifest.json)
preserve=$(jq -er '[.depths.ci.legs[] | select(.part == "inductive" and .obligation == "preserve") | .name] | select(length > 0)[]' <<<"$entry")
implies=$(jq -er '[.depths.ci.legs[] | select(.part == "inductive" and .obligation == "implies") | .name] | select(length > 0)[]' <<<"$entry")
registered=$(jq -er '[.faults[].patch] | select(length > 0)[]' <<<"$entry")
mapfile -t preservation <<<"$preserve"
mapfile -t implication <<<"$implies"
mapfile -t faults <<<"$registered"
shopt -s nullglob
patches=("$control_dir"/*.patch)
(( ${#patches[@]} == ${#preservation[@]} + ${#implication[@]} )) || {
  echo 'proof-controls: expected one patch per preservation part and one per implication part' >&2
  exit 1
}
for name in "${preservation[@]}" "${implication[@]}"; do
  if [[ ! -f $control_dir/$name.patch ]]; then
    printf 'proof-controls: missing mutation %s\n' "$name" >&2
    exit 1
  fi
done
for patch in "${patches[@]}"; do
  name=${patch##*/}
  name=${name%.patch}
  if ! jq -e --arg name "$name" '.depths.ci.legs | any(.name == $name and .part == "inductive" and (.obligation == "preserve" or .obligation == "implies"))' <<<"$entry" >/dev/null; then
    printf 'proof-controls: %s names no preservation or implication part\n' "$name" >&2
    exit 1
  fi
done
scratch_root=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/proof-controls.XXXXXXXX")
trap 'rm -rf -- "$scratch_root"' EXIT
# Every git apply here runs with no inherited GIT_ variable, no repository (a GIT_DIR under /dev/null,
# which cannot exist, makes git treat each copy as plain files, wherever it is), no user or system config and no
# attributes file, as control-run.sh and the models runner apply the same patches.
unset "${!GIT_@}"
export GIT_DIR=/dev/null/no-git-repository GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
# Under bazel test each model file is a runfiles link, and every proof control runs in a copy made
# with `cp -RL` (bazel/tools/with-tools.sh), so git there patches the file's content, as it does in
# the copies below. Run anywhere else, git would patch a tracked symlink as a link, so refuse one.
if [[ -z ${TEST_SRCDIR:-} ]]; then
  dir=.
  for file in ${model//\// }; do
    dir=$dir/$file
    if [[ -L $dir ]]; then
      printf 'proof-controls: %s is a symlink, and git refuses a path beyond one\n' "$dir" >&2
      exit 1
    fi
  done
  for file in "$model"/*.qnt; do
    if [[ -L $file ]]; then
      printf 'proof-controls: %s is a symlink, which git patches as a link, not as the module file this check reads\n' "$file" >&2
      exit 1
    fi
  done
fi
# in_scope PATCH LOG checks each hunk of PATCH against the tree in $scratch, given LOG, the output of
# `git apply --check -v` there. Each section of PATCH must edit a different file, the one git checked
# for it, and PATCH may hold nothing else but git headers and `#` comments before its first section,
# so a binary section or a second section for one file is refused. A no-newline marker must end its
# side of the last hunk of its section, since git joins the marked line to the next line of that side.
# Each file it reads must keep the layout the model files use: every module starts with
# `module NAME {` and ends with `}` alone, both at column 0, with no block comment, no string that
# continues on a later line, no carriage return before the end of a line and no code between modules,
# so the module of each line is exact. git
# matches text exactly: it ignores no whitespace and fixes none. A hunk must match exactly one
# place, the place git applied it. All its edits must lie in one module, the one its header names if
# it has a header. A hunk in a file of several modules, or one that git moved off its stated line,
# must have a header. git takes a hunk's stated line whenever the hunk matches there, so a hunk whose
# text repeats elsewhere can land in the wrong module with no offset at all. No added or removed line
# may start or end a module, so no control can move a fault's edit into another module. Last, it
# compares each file before and after git applied PATCH to a copy of it (see applied), so a way of
# writing a patch that this reading of the patch misses still cannot change a second module.
in_scope() {
  LC_ALL=C awk -v root="$scratch" -v post="$scratch_root/outcome" -v name="${1##*/}" '
    function refuse(why) {
      printf "proof-controls: %s %s\n", name, why > "/dev/stderr"
      bad = 1
    }
    # The code of a line: the line with each string literal replaced by a space, without its `//`
    # comment.
    # A quote left over opens a string that ends on a later line.
    function code_of(line,   c) {
      c = line
      gsub(/"[^"]*"/, " ", c)
      sub(/\/\/.*$/, "", c)
      return c
    }
    function layout(file, n, why) {
      if (substr(file, 1, 1) == "@") {
        file = "the patched " substr(file, 2)
      }
      refuse(sprintf("cannot place edits in %s: line %d %s (every module must start with `module NAME {` and end with `}` alone, both at column 0, with no block comments, no string that continues on a later line, no carriage return before the end of a line and no code between modules)", file, n, why))
    }
    # load reads file and checks its layout, so that the module of each line is exact: mod_of[file, n] is
    # the module that holds line n, and gap_of[file, n] the module that holds a line added after it.
    # A file named "@" path is path after the patch, in post. part[file, i, j] is line j of the ith
    # module, and part[file, 0, j] line j of the text outside every module.
    function load(file,   line, n, got, c, open, bare, path, at) {
      if (file in loaded) {
        return
      }
      loaded[file] = 1
      path = substr(file, 1, 1) == "@" ? post "/" substr(file, 2) : root "/" file
      open = ""
      gap_of[file, 0] = ""
      while ((got = (getline line < path)) > 0) {
        # A line that looks like a number would compare as one, so 9007199254740992 would equal
        # 9007199254740993. Make every line a string.
        line = line ""
        text[file, ++n] = line
        if (substr(file, 1, 1) != "@") {
          where[file, line] = where[file, line] " " n
        }
        c = code_of(line)
        bare = line
        sub(/\r$/, "", bare)
        if (index(bare, "\r") > 0) {
          layout(file, n, "holds a carriage return before its end")
        }
        if (index(c, "/*") > 0) {
          layout(file, n, "opens a block comment")
        }
        if (index(c, "\"") > 0) {
          layout(file, n, "opens a string that ends on a later line")
        }
        if (c ~ /^module [A-Za-z_][A-Za-z0-9_]* \{[ \t\r]*$/) {
          if (open != "") {
            layout(file, n, "declares a module inside " open)
          }
          open = c
          sub(/[ \t\r]+$/, "", open)
          modules[file]++
          named[file, modules[file]] = open
          mod_of[file, n] = open
          gap_of[file, n] = open
        } else if (c ~ /(^|[^A-Za-z0-9_])module([ \t\r]|$)/) {
          layout(file, n, "uses `module` other than in a declaration line")
          mod_of[file, n] = open
          gap_of[file, n] = open
        } else if (c ~ /^}/) {
          if (c !~ /^}[ \t\r]*$/ || open == "") {
            layout(file, n, "has a `}` at column 0 that does not end a module alone")
          }
          mod_of[file, n] = open
          gap_of[file, n] = ""
          part[file, modules[file], ++parts[file, modules[file]]] = line
          open = ""
          continue
        } else {
          if (open == "" && c ~ /[^ \t\r]/) {
            layout(file, n, "holds code outside every module")
          }
          mod_of[file, n] = open
          gap_of[file, n] = open
        }
        at = open == "" ? 0 : modules[file]
        part[file, at, ++parts[file, at]] = line
      }
      size[file] = n
      close(path)
      if (got < 0) {
        refuse("names " file ", which this check cannot read")
      } else if (open != "") {
        layout(file, n, "ends the file inside " open)
      }
    }
    # The module an edit of hunk k at line at changes: the module of a removed line itself, or the module
    # around the gap an added line fills.
    function scope_of(file, k, e, at) {
      load(file)
      if (kind[k, e] == "-") {
        return mod_of[file, at + edit[k, e]]
      }
      return gap_of[file, at + edit[k, e] - 1]
    }
    # compare reads file before and after git applied section s to a copy of it. The file must hold the
    # same modules in the same order and keep its layout, the text outside every module must not change,
    # and exactly one module must change: the one each header of the section names.
    # 1 when part i of files a and b holds the same lines.
    function same(a, b, i,   j) {
      if (parts[a, i] != parts[b, i]) {
        return 0
      }
      for (j = 1; j <= parts[a, i]; j++) {
        if (part[a, i, j] != part[b, i, j]) {
          return 0
        }
      }
      return 1
    }
    function compare(s, file,   after, i, changed, which, h, k) {
      after = "@" file
      load(file)
      load(after)
      if (modules[file] != modules[after]) {
        refuse(sprintf("changes %s from %d modules to %d", file, modules[file], modules[after]))
        return
      }
      for (i = 1; i <= modules[file]; i++) {
        if (named[file, i] != named[after, i]) {
          refuse(sprintf("changes module %d of %s from `%s` to `%s`", i, file, named[file, i], named[after, i]))
          return
        }
      }
      if (!same(file, after, 0)) {
        refuse(sprintf("changes text of %s outside every module", file))
      }
      changed = 0
      for (i = 1; i <= modules[file]; i++) {
        if (!same(file, after, i)) {
          changed++
          which = named[file, i]
        }
      }
      if (changed != 1) {
        refuse(sprintf("changes %d modules of %s; a patch must change exactly one module of each file", changed, file))
        return
      }
      for (h = 1; h <= hunks[s]; h++) {
        k = s SUBSEP h
        if (header[k] != "" && header[k] != which) {
          refuse(sprintf("changes `%s` in %s, but hunk #%d names `%s`", which, file, h, header[k]))
        }
      }
    }
    # 1 when the pre-change lines of hunk k are the lines of file from line at on.
    function matches_at(file, k, at, n,   j) {
      if (at < 1 || at + n - 1 > size[file]) {
        return 0
      }
      for (j = 1; j <= n; j++) {
        if (text[file, at + j - 1] != pre[k, j]) {
          return 0
        }
      }
      return 1
    }
    # marker takes a `\ No newline at end of file` line, which ends the side of the line before it:
    # git joins that line to the next line of the same side, so no such line may follow.
    function marker() {
      if (lastc == "") {
        refuse(sprintf("hunk #%d of %s has a no-newline marker that follows no line", hunks[sections], from_file))
      }
      if (lastc != "+") {
        closed_old = 1
      }
      if (lastc != "-") {
        closed_new = 1
      }
      marked = 1
      lastc = ""
    }
    FNR == NR {
      if (old > 0 || new > 0) {
        c = substr($0, 1, 1)
        if (c == "\\") {
          marker()
          next
        }
        if (c != " " && c != "-" && c != "+" && c != "") {
          refuse("has a hunk line this check cannot read: " $0)
        }
        lastc = c == "" ? " " : c
        if ((lastc != "+" && closed_old) || (lastc != "-" && closed_new)) {
          refuse(sprintf("hunk #%d of %s goes on after its no-newline marker, which joins lines: %s", hunks[sections], from_file, $0))
        }
        if (c != "-") {
          new--
        }
        # edit holds the place of the line in the pre-change lines: a removed line is that line,
        # and an added line goes before it.
        if (c == "+" || c == "-") {
          edit[k, ++edits[k]] = line
          kind[k, edits[k]] = c
          body = code_of(substr($0, 2))
          bare = $0
          sub(/\r$/, "", bare)
          if (body ~ /(^|[^A-Za-z0-9_])module([ \t\r]|$)/ || body ~ /^}/ || index(body, "/*") > 0 || index(body, "\"") > 0 || index(bare, "\r") > 0) {
            refuse(sprintf("hunk #%d of %s adds or removes a line that can move where a module starts or ends: %s", hunks[sections], from_file, $0))
          }
        }
        if (c != "+") {
          old--
          pre[k, ++lines[k]] = substr($0, 2)
          line++
        }
        next
      }
      if ($0 ~ /^(old mode|new mode|deleted file mode|new file mode|rename from|rename to|copy from|copy to|similarity index) /) {
        refuse("changes a file mode or name: " $0)
      } else if (substr($0, 1, 4) == "--- ") {
        froms++
        from_file = substr($0, 5)
        sub(/\t.*/, "", from_file)
        sub(/\r$/, "", from_file)
        sub(/^a\//, "", from_file)
      } else if (substr($0, 1, 4) == "+++ ") {
        sections++
        to_file = substr($0, 5)
        sub(/\t.*/, "", to_file)
        sub(/\r$/, "", to_file)
        sub(/^b\//, "", to_file)
        if (from_file == "/dev/null" || to_file == "/dev/null") {
          refuse("creates or deletes a file: " (from_file == "/dev/null" ? to_file : from_file))
        } else if (from_file != to_file) {
          refuse("names two files in one section: " from_file " and " to_file)
        } else if (to_file !~ /^[A-Za-z0-9_.\/-]+$/ || to_file ~ /(^|\/)\.\.?(\/|$)/ || to_file ~ /^\//) {
          refuse("names a path this check does not read: " to_file)
        } else if (to_file in sectioned) {
          refuse("has two sections for " to_file ", and git checks the second against the result of the first")
        }
        sectioned[to_file] = 1
        marked = 0
        path[sections] = from_file == "/dev/null" || to_file == "/dev/null" ? "" : from_file
        hunks[sections] = 0
      } else if (match($0, /^@@ -[0-9]+(,[0-9]+)? \+[0-9]+(,[0-9]+)? @@/)) {
        split(substr($0, 4, RLENGTH - 6), ranges, " ")
        o = split(substr(ranges[1], 2), from, ",")
        w = split(substr(ranges[2], 2), to, ",")
        if (marked) {
          refuse(sprintf("has a hunk after the no-newline marker of hunk #%d of %s", hunks[sections], from_file))
        }
        closed_old = 0
        closed_new = 0
        lastc = ""
        hunks[sections]++
        k = sections SUBSEP hunks[sections]
        old = o > 1 ? from[2] + 0 : 1
        new = w > 1 ? to[2] + 0 : 1
        # A hunk that removes no line names the line it follows.
        start[k] = from[1] + (old == 0)
        header[k] = substr($0, RLENGTH + 2)
        sub(/^[ \t]+/, "", header[k])
        sub(/[ \t\r]+$/, "", header[k])
        line = 0
        total++
      } else if ($0 ~ /^index [0-9a-f]+\.\.[0-9a-f]+ / && $0 !~ /^index [0-9a-f]+\.\.[0-9a-f]+ 100644$/) {
        refuse("names a file mode other than a regular file: " $0)
      } else if ($0 ~ /^(diff --git |index [0-9a-f]+\.\.[0-9a-f]+)/) {
        # git headers between sections.
      } else if (substr($0, 1, 1) == "\\" && total > 0) {
        marker()
      } else if (froms > 0 || ($0 !~ /^#/ && $0 != "")) {
        # Only a `#` comment or a blank line may come before the first section.
        refuse("has a line outside its hunks that this check cannot read: " $0)
      }
      next
    }
    /^Checking patch .*\.\.\.$/ {
      section++
      checked_path[section] = substr($0, 16, length($0) - 18)
      next
    }
    /^Hunk #[0-9]+ succeeded at [0-9]+ \(offset -?[0-9]+ lines?\)\.$/ {
      split($0, word, " ")
      key = section SUBSEP (substr(word[2], 2) + 0)
      if (!(key in start)) {
        refuse("has git place " $0 ", which this check cannot find")
        next
      }
      offset[key] = word[7] + 0
      next
    }
    /offset|succeeded/ {
      refuse("has a git line this check cannot read: " $0)
    }
    END {
      if (total == 0) {
        refuse("changes no line")
      }
      if (section != sections) {
        refuse(sprintf("has %d file sections that git checked, but this check read %d", section, sections))
      }
      for (s = 1; s <= sections; s++) {
        file = path[s]
        if (file != "" && checked_path[s] != file) {
          refuse(sprintf("patches %s, but git checked %s for that section", file, checked_path[s]))
        }
        for (h = 1; h <= hunks[s]; h++) {
          k = s SUBSEP h
          if (file == "") {
            skipped++
            continue
          }
          at = start[k] + offset[k]
          load(file)
          matches = 0
          m = split(where[file, pre[k, 1]], candidate, " ")
          for (c = 1; c <= m; c++) {
            matches += matches_at(file, k, candidate[c] + 0, lines[k])
          }
          if (lines[k] == 0) {
            refuse(sprintf("hunk #%d of %s has no context or removed line, so this check cannot place it", h, file))
          } else if (matches != 1 || !matches_at(file, k, at, lines[k])) {
            refuse(sprintf("hunk #%d of %s matches %d places in the file it patches, not exactly the one at line %d where git applies it", h, file, matches, at))
          }
          scope = scope_of(file, k, 1, at)
          if (scope == "") {
            refuse(sprintf("hunk #%d of %s edits a line outside every module", h, file))
          }
          for (e = 2; e <= edits[k]; e++) {
            if (scope_of(file, k, e, at) != scope) {
              refuse(sprintf("hunk #%d of %s edits both `%s` and `%s`", h, file, scope, scope_of(file, k, e, at)))
              break
            }
          }
          if (header[k] == "" && modules[file] > 1) {
            refuse(sprintf("hunk #%d of %s has no header, and %s holds %d modules, so the hunk must name one", h, file, file, modules[file]))
          } else if (header[k] == "" && offset[k] != 0) {
            refuse(sprintf("hunk #%d of %s lands at line %d, %d lines from its stated line, and has no header to name its scope", h, file, at, offset[k]))
          } else if (header[k] != "" && header[k] != scope) {
            refuse(sprintf("hunk #%d of %s edits `%s` at line %d, %d lines from its stated line, outside `%s`, the scope its header names", h, file, scope, at, offset[k], header[k]))
          }
          checked++
        }
        if (file != "") {
          compare(s, file)
        }
      }
      if (checked != total - skipped) {
        refuse(sprintf("checked %d of its %d hunks", checked, total - skipped))
      }
      exit bad
    }
  ' "$repo/$1" - <<<"$2"
}
check() {
  git -C "$scratch" -c core.attributesFile=/dev/null -c apply.ignoreWhitespace=no -c apply.whitespace=nowarn apply --check -v -- "$repo/$1" 2>&1
}
# applied PATCH LOG copies each file git checked, as LOG names them, from $scratch into
# $scratch_root/outcome and applies PATCH there, so that in_scope can compare each file before and
# after the patch, whatever git did.
applied() {
  local out=$scratch_root/outcome line file
  while IFS= read -r line; do
    [[ $line =~ ^Checking\ patch\ (.*)\.\.\.$ ]] || continue
    file=${BASH_REMATCH[1]}
    [[ $file =~ ^[A-Za-z0-9_./-]+/[A-Za-z0-9_.-]+$ && $file != /* && ! $file =~ (^|/)\.\.?(/|$) ]] || return 1
    [[ -d $out/${file%/*} ]] || mkdir -p -- "$out/${file%/*}"
    cp -- "$scratch/$file" "$out/$file" || return 1
  done <<<"$2"
  git -C "$out" -c core.attributesFile=/dev/null -c apply.ignoreWhitespace=no -c apply.whitespace=nowarn apply -- "$repo/$1" >/dev/null 2>&1
}
# placed PATCH LOG runs both checks.
placed() {
  if ! applied "$1" "$2"; then
    printf 'proof-controls: %s does not apply to a copy of the files git checked\n' "${1##*/}" >&2
    return 1
  fi
  in_scope "$1" "$2"
}
# Every fault must also pass these checks on the unpatched model.
scratch=$scratch_root/unpatched
mkdir -p -- "$scratch/$model"
cp -- "$model"/*.qnt "$scratch/$model/"
for fault in "${faults[@]}"; do
  if ! log=$(check "$fault"); then
    printf 'proof-controls: registered fault %s does not apply to the unpatched model\n' "$fault" >&2
    exit 1
  fi
  placed "$fault" "$log" || exit 1
done
for patch in "${patches[@]}"; do
  name=${patch##*/}
  scratch=$scratch_root/${name%.patch}
  mkdir -p -- "$scratch/$model"
  cp -- "$model"/*.qnt "$scratch/$model/"
  if ! log=$(check "$patch"); then
    printf 'proof-controls: %s does not apply\n' "$name" >&2
    exit 1
  fi
  placed "$patch" "$log" || exit 1
  git -C "$scratch" -c core.attributesFile=/dev/null -c apply.ignoreWhitespace=no -c apply.whitespace=nowarn apply -- "$repo/$patch"
  for fault in "${faults[@]}"; do
    if ! log=$(check "$fault"); then
      printf 'proof-controls: %s invalidates registered fault %s\n' "$name" "$fault" >&2
      exit 1
    fi
    placed "$fault" "$log" || exit 1
  done
  printf 'proof-controls: %s applies and keeps all %s registered fault patches, each at one place and in its own module\n' "$name" "${#faults[@]}"
done
