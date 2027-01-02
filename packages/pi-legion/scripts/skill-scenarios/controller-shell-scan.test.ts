import { describe, expect, test } from "bun:test";
import { scanCredentialInvocations } from "./controller-credential-usage";

const call = "agent-secrets whoami";
const unbalanced = "$(case x in x) :;; esac)";
const inBackticks = (command: string, levels: number, arithmetic = false): string => {
  let text = command;
  for (let level = 0; level < levels; level++) {
    const escaped = text.replace(/[\\`$]/g, "\\$&");
    text = arithmetic ? `echo $(( \`${escaped}\` ))` : `echo \`${escaped}\``;
  }
  return text;
};

const reported = (command: string) =>
  Array.from(scanCredentialInvocations(command), ({ description }) => description);

describe("the credential scan's reading of shell text", () => {
  test.each([
    ["a spaced arithmetic shift before a credential call", `(( 1 << 2 ))\n${call}`],
    ["a compact arithmetic shift before a credential call", `((1<<2))\n${call}`],
    ["a shift before a credential call and a matching later operand", `(( 1 << 2 ))\n${call}\n2`],
    ["a compact shift before a credential call and a later close", `((1<<2))\n${call}\n2))`],
    ["an arithmetic if condition", `if (( 1 << 2 )); then\n${call}\nfi\n2`],
    ["an arithmetic while condition", `while (( 1 << 2 )); do\n${call}\ndone\n2`],
    ["a negated arithmetic command", `! (( 1 << 2 ))\n${call}\n2`],
    ["a timed arithmetic command without a later operand", `time (( 1 << 2 ))\n${call}`],
    ["a timed arithmetic command with a later operand", `time (( 1 << 2 ))\n${call}\n2`],
    ["a time -p arithmetic command", `time -p (( 1 << 2 ))\n${call}\n2`],
    ["a time -- arithmetic command", `time -- (( 1 << 2 ))\n${call}\n2`],
    ["a time -p -- arithmetic command", `time -p -- (( 1 << 2 ))\n${call}\n2`],
    ["a time ! arithmetic command", `time ! (( 1 << 2 ))\n${call}\n2`],
    ["a ! time arithmetic command", `! time (( 1 << 2 ))\n${call}\n2`],
    ["an ordinary command with a time argument before nested subshells", `echo time (( ${call} ))`],
    [
      "an ordinary command with time -p arguments before nested subshells",
      `echo time -p (( ${call} ))`,
    ],
    ["a quoted time word before nested subshells", `'time' (( ${call} ))`],
    ["an arithmetic for loop", `for (( i = 1 << 2; i; i-- )); do\n${call}\ndone\n2`],
    ["a redirected arithmetic command", `(( 1 << 2 )) >notes.md\n${call}\n2`],
    ["parenthesized arithmetic", `(( (1 << 2) + 1 ))\n${call}\n2`],
    ["an arithmetic expansion before a credential call", `echo $(( 1 << 2 ))\n${call}\n2`],
    [
      "a quoted close inside an arithmetic substitution",
      `(( $(printf '%s' ')') << 2 ))\n${call}\n2`,
    ],
    ["a nested arithmetic expansion", `echo $(( 1 + $(( 1 << 2 )) ))\n${call}\n2`],
    ["a credential call in an arithmetic command substitution", `(( $(${call}) << 2 ))`],
    ["a credential call in a quoted arithmetic substitution", `(( "$(${call})" << 2 ))`],
    ["a credential call in an arithmetic backtick substitution", `(( \`${call}\` << 2 ))`],
    [
      "a credential call in an arithmetic parameter alternative",
      `(( \${missing:-$(${call})} << 2 ))`,
    ],
    ["a nested subshell rather than arithmetic", `((${call}); echo ok)`],
    ["an ANSI-C escaped quote inside an arithmetic command", `(( $'\\'' ))\n${call}\n'))`],
    [
      "a comment with a quote inside an arithmetic command substitution",
      `(( $(echo 1 # ')\n) ))\n${call}\n')))`,
    ],
    [
      "a comment with a quote inside an arithmetic expansion substitution",
      `echo $(( $(true # ')\n) ))\n${call}\n')))`,
    ],
    [
      "a parameter close inside unquoted parentheses that falls back to subshells",
      `(( \${x:-)}; ${call} ))`,
    ],
    [
      "a double-quoted parameter close inside an arithmetic command",
      `(( "\${x:-)}" << 2 ))\n${call}\n2`,
    ],
    [
      "a credential call before a case pattern in an arithmetic expansion",
      `echo $((${call}; $(case x in x) echo 1;; esac) ))\nlater`,
    ],
    [
      "a credential call before a here-document line in an arithmetic expansion",
      `echo $((${call}; $(cat <<'X'\n)\nX\n) ))\nlater`,
    ],
    [
      "a credential call after an unbalanced arithmetic body with a here-document operator",
      `echo $(( $(case x in x) :;; esac) <<2\n))\n${call}\n2`,
    ],
    [
      "a credential call whose name is joined from quotes in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; ${call.replace("agent-secrets", 'agent-"secrets"')} ))`,
    ],
    [
      "a credential call after then in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; if :; then ${call}; fi ))`,
    ],
    [
      "a credential call after do in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; for i in 1; do ${call}; done ))`,
    ],
    [
      "a credential call after else in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; if false; then :; else ${call}; fi ))`,
    ],
    [
      "a credential call in a brace group in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; { ${call}; } ))`,
    ],
    [
      "a credential call after ! in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; ! ${call} ))`,
    ],
    [
      "a credential call after a leading redirection in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; >/dev/null ${call} ))`,
    ],
    [
      "a credential call whose verb follows a backslash-newline in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; ${call.replace(" run ", " \\\nrun ")} ))`,
    ],
    [
      "a credential call after a case pattern with its optional parenthesis in arithmetic",
      `echo $(( $(case x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case pattern list with its optional parenthesis in arithmetic",
      `echo $(( $(case x in (a|x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case pattern in arithmetic in a parameter arm",
      `echo \${x:-$(( $(case x in (x) :;; esac) ; ${call} ))}`,
    ],
    [
      "a credential call after a comment that hides a parenthesis in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} # (\n) ; ${call} ))`,
    ],
    [
      "a credential call before a comment that hides a parenthesis in an arithmetic body",
      `echo $(( ${call} # (\n) ))`,
    ],
    [
      "a credential call after a double-quoted paren and a here-document line in arithmetic",
      `echo $(( "$(echo "(")" ; $(cat <<'X'\n)\nX\n) ; ${call} ))`,
    ],
    [
      "a credential call after a double-quoted paren and a parameter pattern with a close",
      `echo $(( "$(echo "(")" ; $(echo \${x%)}) ; ${call} ))`,
    ],
    [
      "a credential call after a double-quoted paren and a parameter pattern with an open",
      `echo $(( "$(echo "(")" ; $(echo \${x#(}) ; ${call} ))`,
    ],
    [
      "a credential call after a double quote in a substitution in a double-quoted word",
      `echo $(( "a $(echo "b") c" ; ${unbalanced} ; ${call} ))`,
    ],
    [
      "a credential call after a case command after time -p in arithmetic",
      `echo $(( $(time -p case x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case command after time -- in arithmetic",
      `echo $(( $(time -- case x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case command after time -p -- in arithmetic",
      `echo $(( $(time -p -- case x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case command after coproc in arithmetic",
      `echo $(( $(coproc case x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case command after a named coproc in arithmetic",
      `echo $(( $(coproc C case x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case command as a function body in arithmetic",
      `echo $(( $(function f case x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case word split by a backslash-newline in arithmetic",
      `echo $(( $(ca\\\nse x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after a case word ended by a backslash-newline in arithmetic",
      `echo $(( $(case\\\n x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call after an ANSI-C quote with an escaped quote and a close in backticks",
      `echo $(( \`echo $'\\')'\` ; ${call} ))`,
    ],
    [
      "a credential call after an ANSI-C quote with an escaped quote and an open in backticks",
      `echo $(( \`echo $'\\'('\` ; ${call} ))`,
    ],
    [
      "a credential call after an ANSI-C quote with an escaped quote in here-document text",
      `echo $(( $(cat <<'X'\n$'a\\'(b'\nX\n) ; ${call} ))`,
    ],
    [
      "a credential call after a parsed ANSI-C quote and a close: the conservative reading, never a pass",
      `echo $(( $'\\')' ; ${call} ))`,
    ],
    [
      "a credential call after a backtick in here-document text and a case pattern in arithmetic",
      `echo $(( $(cat <<'X'\n\`\nX\n) + $(case x in (x) :;; esac) ; ${call} ))`,
    ],
    [
      "a credential call in a nested arithmetic body that a quote in a comment hides from the walk",
      `echo $(( ${unbalanced} # it's\necho $(( ${unbalanced} ; ${call} ))\n# don't\n))`,
    ],
    [
      "a credential call after a named descriptor's redirection",
      "{fd}>/dev/null agent-secrets whoami",
    ],
    [
      "a credential call after a named descriptor's redirection in a substitution",
      "echo $({fd}>/dev/null agent-secrets whoami)",
    ],
    [
      "a credential call in single quotes in a double-quoted default operand",
      `echo "\${x:-'$(agent-secrets whoami)'}"`,
    ],
    [
      "a credential call in backticks in single quotes in a double-quoted default operand",
      `echo "\${x:-'\`agent-secrets whoami\`'}"`,
    ],
    [
      "a credential call in single quotes in a double-quoted alternate operand",
      `x=1; echo "\${x:+'$(agent-secrets whoami)'}"`,
    ],
    [
      "a credential call in single quotes in a double-quoted assignment operand",
      `echo "\${x:=' $(agent-secrets whoami)'}"`,
    ],
    [
      "a credential call after a paired close in a double-quoted default operand",
      `echo "\${x:-'}'"'$(agent-secrets whoami)'"}"`,
    ],
    [
      "a credential call in backticks after a paired close in a double-quoted default operand",
      `echo "\${x:-'}'"'\`agent-secrets whoami\`'"}"`,
    ],
    [
      "a credential call after a paired close in a double-quoted alternate operand",
      `x=1; echo "\${x:+'}'"'$(agent-secrets whoami)'"}"`,
    ],
    [
      "a credential call after a paired close in a double-quoted assignment operand",
      `echo "\${x:='}'"'$(agent-secrets whoami)'"}"`,
    ],
    [
      "a credential call after a paired close in a double-quoted colonless default operand",
      `echo "\${x-'}'"'$(agent-secrets whoami)'"}"`,
    ],
    [
      "a credential call before an empty pair in a double-quoted default operand",
      `echo "\${x:-'}'"'$(agent-secrets whoami)'"''}"`,
    ],
    [
      "a credential call after an escaped quote in a $' pair of a double-quoted default operand",
      `echo "\${x:-$'a\\'b'}"; agent-secrets whoami`,
    ],
    [
      'a span that " leaves unbalanced is read as commands: a known false failure',
      'echo "`echo \\"a\' \\"; agent-secrets whoami; echo \'\\"\\"`"',
    ],
    [
      "a credential call as operands after a substitution: the conservative reading, never a pass",
      `echo $(( $(date +%s) -\n${call} ))`,
    ],
    [
      "a credential call after a single-quoted close: the conservative reading, never a pass",
      `echo $(( $(echo ')') ; ${call} ))`,
    ],
    [
      "a credential call after a backslash-escaped close: the conservative reading, never a pass",
      `echo $(( $(echo \\)) ; ${call} ))`,
    ],
    [
      "a credential call after an ANSI-C escaped quote: the conservative reading, never a pass",
      `echo $(( $'\\'' ; ${call} ))`,
    ],
    [
      "a credential call after a `#` in an arithmetic body: the conservative reading, never a pass",
      "echo $(( 1 # c\n; agent-secrets whoami ))",
    ],
    [
      "a credential call after an escaped parenthesis: the conservative reading, never a pass",
      "echo $(( \\( ; agent-secrets whoami ))",
    ],
    [
      "a credential call after an escaped letter: the conservative reading, never a pass",
      "echo $(( a\\b ; agent-secrets whoami ))",
    ],
    [
      "a credential call in a body that bash rejects as arithmetic, after a commented quote",
      `echo $(( $(true # ')\n) ; ${call} ))`,
    ],
    [
      "a credential call after twelve nested arithmetic expansions around a substitution",
      `echo ${"$(( ".repeat(12)}$(echo 1)${" ))".repeat(12)}\n${call}`,
    ],
    [
      "a credential call after forty nested arithmetic expansions around a substitution",
      `echo ${"$(( ".repeat(40)}$(echo 1)${" ))".repeat(40)}\n${call}`,
    ],
    [
      "a credential call after forty repeated arithmetic lines with a substitution and a comment sign",
      `${"echo $(( $(true) #))\n".repeat(40)}${call}`,
    ],
    [
      "a credential call after forty repeated unbalanced arithmetic lines with a comment sign",
      `${`echo $(( ${unbalanced} #))\n`.repeat(40)}${call}`,
    ],
    [
      "a credential call after forty repeated arithmetic lines with a comment that hides a parenthesis",
      `${"echo $(( : # (\n) ))\n".repeat(40)}${call}`,
    ],
    [
      "a credential call in the innermost of sixteen nested backtick substitutions",
      inBackticks("agent-secrets whoami", 16),
    ],
  ] as const)("reports the command that bash runs: %s", (_name, command) => {
    expect(reported(command)).toEqual([call]);
  });

  test.each([
    ["a credential call in an arithmetic expansion substitution", `echo $(( $(${call}) << 2 ))`],
    [
      "a credential call beyond the arithmetic nesting bound",
      `echo ${"$(( ".repeat(50)}$(${call})${" ))".repeat(50)}`,
    ],
    [
      "a credential call whose name holds an escaped letter in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; ${call.replace("agent-secrets", "a\\gent-secrets")} ))`,
    ],
    ["a credential call after an empty substitution word", `$(true) ${call}`],
    [
      "a credential call after an empty substitution word after another command",
      `echo hi; $(true) ${call}`,
    ],
    ["a credential call after an empty backtick word", `\`true\` ${call}`],
    ["a credential call after an empty parameter word", `$x ${call}`],
    ["a credential call after an unbalanced empty substitution word", `${unbalanced} ${call}`],
    ["a credential call after an empty word in a brace group", `{ $(true) ${call}; }`],
    ["a credential call after an empty word in a substitution", `echo $($(true) ${call})`],
    ["a credential call after two empty words and a runner", `$(true) $x sudo ${call}`],
    ["a credential call after nine empty substitution words", `${"$(true) ".repeat(9)}${call}`],
    ["a credential call after forty empty parameter words", `${"$x ".repeat(40)}${call}`],
    ['a credential call after a double-quoted "$@"', '"$@" agent-secrets whoami'],
    [`a credential call after a double-quoted "\${@}"`, `"\${@}" agent-secrets whoami`],
    [`a credential call after a double-quoted "\${@:1}"`, `"\${@:1}" agent-secrets whoami`],
    [
      "a credential call after an empty array's double-quoted list",
      `a=(); "\${a[@]}" agent-secrets whoami`,
    ],
    ['a credential call after "$@" and an empty parameter word', '"$@" $x agent-secrets whoami'],
    ['a credential call after "$@" in a substitution', 'echo $("$@" agent-secrets whoami)'],
    ['a credential call after $x joined to "$@"', '$x"$@" agent-secrets whoami'],
    [
      "a credential call after adjacent quoted positional and array lists",
      `a=(); "$@""\${a[@]}" agent-secrets whoami`,
    ],
    ['a credential call after "$@" joined to $x', '"$@"$x agent-secrets whoami'],
    ["a credential call after two lists in one quoted part", '"$@$@" agent-secrets whoami'],
    [
      "a credential call after a quoted array list joined to an empty substitution",
      `a=(); "\${a[@]}"$(true) agent-secrets whoami`,
    ],
    ["a credential call after a locale-quoted list", '$"$@" agent-secrets whoami'],
    ["a credential call after a colonless default and a list", `\${y-a}"$@" agent-secrets whoami`],
    ["a credential call after an empty default and a list", `\${y:-}"$@" agent-secrets whoami`],
    ["a credential call after a default from $z and a list", `\${y:-$z}"$@" agent-secrets whoami`],
    [
      "a credential call after a scalar and a list in one quoted part",
      '"$x$@" agent-secrets whoami',
    ],
    [
      "a credential call after a list and a scalar in one quoted part",
      '"$@$x" agent-secrets whoami',
    ],
    [
      "a credential call after an empty default and a list in one quoted part",
      `"\${x:-}$@" agent-secrets whoami`,
    ],
    [
      "a credential call after an empty substitution and a list in one quoted part",
      '"$(true)$@" agent-secrets whoami',
    ],
    [
      "a credential call after an empty array's joined text and a list in one quoted part",
      `a=(); "\${a[*]}$@" agent-secrets whoami`,
    ],
    [
      "a credential call after a list named by a positional parameter",
      `set -- 'a[@]'; a=(); "\${!1}" agent-secrets whoami`,
    ],
    [
      "a credential call after a list named by a later positional parameter",
      `set -- x 'a[@]'; a=(); "\${!2}" agent-secrets whoami`,
    ],
    [
      'a credential call after a list named by "$@"',
      `set -- 'a[@]'; a=(); "\${!@}" agent-secrets whoami`,
    ],
    [
      "a credential call after a list named by a function's parameter",
      `f() { "\${!1}" agent-secrets whoami; }; a=(); f 'a[@]'`,
    ],
    ["a credential call after an unquoted last background pid", "$! agent-secrets whoami"],
    ["a credential call after an empty brace expansion", "{,} agent-secrets whoami"],
    ["a credential call after two empty brace expansions", "{,}{,} agent-secrets whoami"],
    ["a credential call after a brace expansion of empty words", "x=; {,$x} agent-secrets whoami"],
    [
      "a credential call after an empty brace expansion in a substitution",
      "echo $({,} agent-secrets whoami)",
    ],
    ['a credential call after "$@" and an empty brace expansion', '"$@"{,} agent-secrets whoami'],
    [
      "a credential call after a glob that matches nothing under nullglob",
      "shopt -s nullglob; /zz_nonexist/* agent-secrets whoami",
    ],
    [
      "a credential call after a glob that matches nothing under nullglob in an eval",
      "shopt -s nullglob; eval '/zz/* agent-secrets whoami'",
    ],
    ["a credential call through a variable command word", "x=agent-secrets; $x whoami"],
    ["a credential call through a braced variable command word", `x=agent-secrets; \${x} run p`],
    ["a credential call through a quoted variable command word", 'x=agent-secrets; "$x" run p'],
    ["a credential call through a substituted command word", "$(echo agent-secrets) run p"],
    ["a credential call through a backtick command word", "`echo agent-secrets` run p"],
    ["a credential call through a variable that holds the verb too", "x='agent-secrets run'; $x p"],
    ["REPLY that read sets", "REPLY=hello; read <<< agent-secrets; $REPLY run p"],
    [
      "a variable that declare sets by a name in an ANSI-C quote",
      "x=hello; declare $'\\x78'=agent-secrets; $x whoami",
    ],
    [
      "a credential call through a variable that holds a runner and the tool",
      "x='env agent-secrets'; $x whoami",
    ],
    ["a credential call through a variable that holds a runner", "x=env; $x agent-secrets whoami"],
    ["a credential call after time !", "time ! agent-secrets whoami"],
    ["a credential call after time -p !", "time -p ! agent-secrets whoami"],
    ["a credential call after command --", "command -- agent-secrets whoami"],
    ["a credential call after xargs", "xargs agent-secrets whoami"],
    ["a credential call after xargs and its options", "xargs -0 -n 1 -I R agent-secrets run R"],
    ["a credential call after xargs in a substitution", "echo $(xargs agent-secrets whoami)"],
    [
      "a credential call after xargs and a group of short options",
      "echo a | xargs -rn 1 agent-secrets whoami",
    ],
    ["a credential call after xargs and a null group", "xargs -0n 1 agent-secrets whoami"],
    [
      "a credential call after xargs and a replace group",
      "echo a | xargs -tI {} agent-secrets whoami",
    ],
    [
      "a credential call after xargs and a long option's prefix",
      "echo a | xargs --max-a 1 agent-secrets whoami",
    ],
    [
      "a credential call after an empty brace alternative beside a case substitution",
      "{,$(case x in x) :;; esac)} agent-secrets whoami",
    ],
    [
      "a credential call after an empty brace alternative beside a commented substitution",
      "{,$(true # )\n)} agent-secrets whoami",
    ],
    [
      "a credential call after an empty brace alternative beside an ANSI-C quote",
      "{,$(: $'\\'')} agent-secrets whoami",
    ],
    [
      "a credential call after an empty brace alternative beside a nested quoted substitution",
      '{,$(true "$(echo ")")")} agent-secrets whoami',
    ],
    [
      "a credential call after an empty brace alternative beside a here-document",
      "{,$(true <<E\n)\nE\n)} agent-secrets whoami",
    ],
    [
      "a credential call after a brace joined to an unset parameter",
      "$x{a,b} agent-secrets whoami",
    ],
    [
      "a credential call after a brace with an empty alternative joined to a parameter",
      "$x{a,} agent-secrets whoami",
    ],
    [
      "a credential call after a brace joined to a set parameter's longer names",
      "x=v; $x{a,b} agent-secrets whoami",
    ],
    ["a credential call after brace alternatives that end in $", "{$,$}x agent-secrets whoami"],
    [
      "a credential call after a sequence brace joined to a parameter",
      "$x{a..c} agent-secrets whoami",
    ],
    [
      "a credential call after a numeric sequence brace joined to a parameter",
      "$x{1..2} agent-secrets whoami",
    ],
    [
      "a credential call after a sequence brace joined to a parameter in a substitution",
      "echo $($x{a..c} agent-secrets whoami)",
    ],
    [
      "a credential call after an empty brace alternative beside a parameter that holds a close",
      `{,$(echo \${x:+)})} agent-secrets whoami`,
    ],
    [
      "a credential call after a glob under bash -O nullglob",
      "bash -O nullglob -c '/zz_nonexist/* agent-secrets whoami'",
    ],
    [
      "a credential call after a glob under BASHOPTS",
      "env BASHOPTS=nullglob bash -c '/zz_nonexist/* agent-secrets whoami'",
    ],
    [
      "a credential call after a glob under a quoted nullglob",
      "shopt -s null'glob'; /zz_nonexist/* agent-secrets whoami",
    ],
    [
      "a credential call after a glob under an expanded shopt option",
      "o=nullglob; shopt -s $o; /zz_nonexist/* agent-secrets whoami",
    ],
    [
      "a credential call after a glob under a brace-expanded shopt option",
      "shopt -s null{glob,}; /nonexist* agent-secrets whoami",
    ],
    [
      "a credential call after a bracket closed past an escaped blank under nullglob",
      "shopt -s nullglob; /nonexist[\\ ] agent-secrets whoami",
    ],
    [
      "a credential call after a bracket closed past a quoted blank under nullglob",
      "shopt -s nullglob; /nonexist[' '] agent-secrets whoami",
    ],
    [
      "a credential call after a bracket closed past an escaped pipe under nullglob",
      "shopt -s nullglob; /nonexist[\\|] agent-secrets whoami",
    ],
    [
      "a credential call after a bracket closed past a double-quoted blank under nullglob",
      'shopt -s nullglob; /zz["a b"] agent-secrets whoami',
    ],
    [
      "a credential call after a bracket closed past a substitution under nullglob",
      "shopt -s nullglob; /zz[$(echo a)] agent-secrets whoami",
    ],
    [
      "a credential call after a bracket that an expansion may close under nullglob",
      "x=']'; shopt -s nullglob; /zz[$x agent-secrets whoami",
    ],
    [
      "a credential call after a closed bracket under nullglob",
      "shopt -s nullglob; /nonexist[ab] agent-secrets whoami",
    ],
    [
      "a credential call after a bracket word under nullglob",
      "shopt -s nullglob; [x] agent-secrets whoami",
    ],
    [
      "a credential call after an empty substitution with a here-document in arithmetic",
      `echo $(( $(true <<'X'\n)\nX\n) ${call} ))`,
    ],
    [
      "a credential call after an empty substitution with a parameter pattern in arithmetic",
      `echo $(( $(echo \${x%)}) ${call} ))`,
    ],
    [
      "a credential call after an empty parameter word beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$($x ${call})${" ))".repeat(50)}`,
    ],
    [
      "a credential call after forty empty parameter words beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(${"$x ".repeat(40)}${call})${" ))".repeat(50)}`,
    ],
    [
      "a credential call after a double-quoted list word beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$("$@" ${call})${" ))".repeat(50)}`,
    ],
    [
      "a credential call after a list with a blank beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$("\${@: -1}" agent-secrets whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call after a list with a parenthesis beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$("\${@:(1)}" agent-secrets whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call after a list with a pipe beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$("\${@/a|b/}" agent-secrets whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call after a list with a semicolon beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$("\${@/;/}" agent-secrets whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call whose name is joined from quotes beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(agent-"secrets" whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call whose name holds an escaped letter beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(a\\gent-secrets whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call in a brace group beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$({ agent-secrets whoami; })${" ))".repeat(50)}`,
    ],
    [
      "a credential call after then beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(if :; then agent-secrets whoami; fi)${" ))".repeat(50)}`,
    ],
    [
      "a credential call after do beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(while :; do agent-secrets whoami; done)${" ))".repeat(50)}`,
    ],
    [
      "a credential call after ! beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(! agent-secrets whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call through a variable command word beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(x=agent-secrets; $x whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call after time ! beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(time ! agent-secrets whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call after xargs beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(xargs agent-secrets whoami)${" ))".repeat(50)}`,
    ],
    [
      "a credential call in a keyword function beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(function f { agent-secrets whoami; }; f)${" ))".repeat(50)}`,
    ],
    [
      "a credential call in an eval beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(eval 'agent-secrets whoami')${" ))".repeat(50)}`,
    ],
    [
      "a credential call in a bash -c beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(bash -c 'agent-secrets whoami')${" ))".repeat(50)}`,
    ],
    [
      "a credential call piped into bash beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(printf 'agent-secrets whoami' | bash)${" ))".repeat(50)}`,
    ],
    [
      "a credential call in a here-string to bash beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(bash <<< 'agent-secrets whoami')${" ))".repeat(50)}`,
    ],
    [
      "a credential call after a brace alternative that holds a parameter close beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$({,$(echo \${x:+)})} agent-secrets whoami)${" ))".repeat(50)}`,
    ],
    ["a credential call after time -p", `time -p ${call}`],
    ["a credential call after time --", `time -- ${call}`],
    ["a credential call after time -p --", `time -p -- ${call}`],
    [
      "a credential call after time -p in an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; time -p ${call} ))`,
    ],
    ["a credential call after time -p in a substitution", `echo $(time -p ${call})`],
    [
      "a credential call after time -p beyond the scanner's nesting bound",
      `echo ${"$(( ".repeat(50)}$(time -p ${call})${" ))".repeat(50)}`,
    ],
    [
      "a credential call after a closed numeric-delimiter here-document",
      `cat >notes.md <<2\n${call}\n2\n${call}`,
    ],
    [
      "a credential call in the innermost of sixteen nested unbalanced arithmetic bodies",
      `echo ${`$(( ${unbalanced} ; `.repeat(16)}${call}${" ))".repeat(16)}`,
    ],
    [
      "a credential call in the innermost of forty nested unbalanced arithmetic bodies",
      `echo ${`$(( ${unbalanced} ; `.repeat(40)}${call}${" ))".repeat(40)}`,
    ],
    [
      "a credential call in the innermost of sixteen nested arithmetic bodies with a comment",
      `echo ${"$(( ".repeat(16)}${call}${" # (\n) ))".repeat(16)}`,
    ],
    [
      "a credential call in the innermost of forty nested arithmetic bodies with a comment",
      `echo ${"$(( ".repeat(40)}${call}${" # (\n) ))".repeat(40)}`,
    ],
    [
      "a credential call in sixteen nested arithmetic bodies and escaped backtick substitutions",
      inBackticks("agent-secrets whoami", 16, true),
    ],
    ["a credential call after two hundred empty words", `${"$(true) $x ".repeat(100)}${call}`],
  ] as const)("reports a command that bash can run: %s", (_name, command) => {
    expect(reported(command)).not.toEqual([]);
  });

  test.each([
    [
      "a data here-document after an arithmetic expansion with a shift",
      `echo $(( 1 << 2 ))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a data here-document after an arithmetic command with an ANSI-C quote",
      `(( $'\\'' ))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a data here-document after an arithmetic command with a commented substitution",
      `(( $(echo 1 # ')\n) ))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a data here-document after an arithmetic expansion with a commented substitution",
      `echo $(( $(true # ')\n) ))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a data here-document after a timed arithmetic shift",
      `time -p -- (( 1 << 2 ))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a data here-document after an arithmetic expansion with a substitution",
      `echo $(( $(echo 1) ))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a data here-document after an arithmetic expansion with a case pattern",
      `echo $(( $(case x in x) echo 1;; esac) ))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a data here-document after an unbalanced arithmetic body with a here-document operator",
      `echo $(( $(case x in x) :;; esac) <<2\n))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a credential call in a here-document of an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; cat <<'X'\n${call}\nX\n))`,
    ],
    [
      "a credential call in a double-quoted word of an unbalanced arithmetic body",
      `echo $(( ${unbalanced} ; echo "x; ${call}" ))`,
    ],
    ["a credential call spelled as operands after a balanced shift", `echo $(( 1 << ${call} ))`],
    [
      "a data here-document after arithmetic with a close in a double-quoted substitution",
      `echo $(( "$(echo ")")" + 1 ))\ncat <<'EOF'\n${call}\nEOF`,
    ],
    [
      "a credential call quoted in a pattern inside double quotes",
      `x=1; echo "\${x#'$(agent-secrets whoami)'}"`,
    ],
    [
      "a credential call quoted in an operand outside double quotes",
      `echo \${x:-'$(agent-secrets whoami)'}`,
    ],
    [
      "a credential call after a double-quoted default operand with an unpaired quote",
      `echo "\${x:-a'b}"; agent-secrets whoami`,
    ],
    [
      "a credential call after a double-quoted alternate operand with an unpaired quote",
      `x=1; echo "\${x:+a'b}"; agent-secrets whoami`,
    ],
    [
      "a credential call after a double-quoted assignment operand with an unpaired quote",
      `echo "\${x:=a'b}"; agent-secrets whoami`,
    ],
    [
      "a credential call in a pair of quotes in a double-quoted default operand",
      `echo "\${x:-'a}"; agent-secrets whoami #'}"`,
    ],
    [
      "a credential call in single quotes in a double-quoted error operand",
      `echo "\${x:?'$(agent-secrets whoami)'}"`,
    ],
    [
      "a credential call in a quoted here-document in a backtick substitution",
      "echo `cat <<'X'\n\\$(agent-secrets whoami)\nX\n`",
    ],
    ["an EOF-terminated quoted data here-document", `cat <<'EOF'\n${call}`],
  ] as const)("keeps text that bash never runs quiet: %s", (_name, command) => {
    expect(reported(command)).toEqual([]);
  });

  test.each([
    "echo $(( $(time -p case x in (x) :;; esac) ; agent-secrets whoami ))",
    "echo $(( $(coproc case x in (x) :;; esac)\n\\\nagent-secrets whoami ))",
    "echo $(( agent-secrets whoami ; $(coproc C case x in (x) :;; esac) ))",
    "echo $(( $(function f case x in (x) :;; esac) ; agent-secrets whoami ))",
    "echo $(( $(ca\\\nse x in (x) :;; esac) ; agent-secrets whoami ))",
    'echo $(( agent-"secrets" whoami\n$(ca\\\nse x in (x) :;; esac) ))',
    "echo $(( ! agent-secrets whoami\n$(time -- case x in (x) :;; esac) ))",
    "echo $(( $(time -p case x in (x) :;; esac) ; if :; then agent-secrets whoami; fi ))",
    "echo $(( { agent-secrets whoami; }\n$(function f case x in (x) :;; esac) ))",
    "echo $(( $(case\\\n x in (x) :;; esac)\n>/dev/null agent-secrets whoami ))",
    `echo $(( $(time -- case x in (x) :;; esac) + \${x:-$(( 1 ))}\nagent-"secrets" whoami ))`,
    "echo $(( $(cat <<'X'\n`\nX\n) ; $(case x in (x) :;; esac) ; if :; then agent-secrets whoami; fi ))",
    "echo $(( $(time -p case x in (x) :;; esac) + $(cat <<'X'\n`\nX\n) ; { agent-secrets whoami; } ))",
    "echo $(( `echo  ))\\'('` ; agent-secrets whoami ))",
    "echo $(( `echo  ))\\')'` ; \\\nagent-secrets whoami ))",
    `echo $(( \`echo  ))\\'('\` + $(echo \${x#(}) ; agent-secrets whoami ))`,
    "echo $(( `echo  ))\\')'` + $(cat <<'X'\n ))a\\'(b'\nX\n)\nagent-secrets whoami ))",
    'echo $(( $(coproc case x in (x) :;; esac) + "a $(echo "b") c"\n>/dev/null agent-secrets whoami ))',
    "echo $(( $(function f case x in (x) :;; esac) + \\) ; { agent-secrets whoami; } ))",
    "echo `echo \\`agent-secrets whoami\\``",
    "echo `echo \\`echo \\\\\\`agent-secrets whoami\\\\\\`\\``",
    'echo "`echo \\`echo \\\\\\`agent-secrets whoami\\\\\\`\\``"',
    "echo `echo '\\`' \\`agent-secrets whoami\\``",
    "echo `cat <<X\n\\$(agent-secrets whoami)\nX\n`",
    'echo `echo \\`agent-"secrets" whoami\\``',
    inBackticks("agent-secrets whoami", 4),
    "echo `echo a # \\`\necho \\`agent-secrets whoami\\``",
    `echo "\${x:-"\`echo \\"\\\\'\nagent-secrets whoami\necho '\\"\`"}"`,
    `echo "\${x:-a"\`echo \\"\\\\'\nagent-secrets whoami\necho '\\"\`"}"`,
    `echo "\${x:-\`echo \\"\\\\'\nagent-secrets whoami\necho '\\"\`}"`,
    `echo "\${x:-\`echo \\"a\\"; agent-secrets whoami\`}"`,
  ] as const)("reports the command that bash runs in %j", (command) => {
    expect(reported(command)).toEqual([call]);
  });

  test.each([
    "echo $(( $(case x in (x) :;; esac) agent-secrets whoami ))",
    "echo $(( $(case x in (a|x) :;; esac) \\\nagent-secrets whoami ))",
    "echo $(( $(case x in x) :;; esac) agent-secrets whoami ))",
    "echo $(( $(true <<'X'\n)\nX\n) agent-secrets whoami ))",
    `echo $(( $(echo \${x#(}) agent-secrets whoami ))`,
    `echo $(( $(echo \${x#(}) \\\nagent-secrets whoami ))`,
    "echo $(( $(coproc C case x in (x) :;; esac) agent-secrets whoami ))",
    "echo $(( $(function f case x in (x) :;; esac) \\\nagent-secrets whoami ))",
    "echo $(( $(time -p case x in (x) :;; esac) \\\nagent-secrets whoami ))",
    "echo $(( $(ca\\\nse x in (x) :;; esac) agent-secrets whoami ))",
    "echo $(( agent-secrets whoami $(time -- case x in (x) :;; esac) ))",
    "echo $(( agent-secrets whoami $(case\\\n x in (x) :;; esac) ))",
    "echo $(( a\\gent-secrets whoami ; $(case\\\n x in (x) :;; esac) ))",
    "echo $(( >/dev/null agent-secrets whoami + $(coproc case x in (x) :;; esac) ))",
    "echo $(( $(cat <<'X'\n`\nX\n) + $(case x in (a|x) :;; esac)\na\\gent-secrets whoami ))",
    "echo $(( `echo  ))\\')'` agent-secrets whoami ))",
    "echo $(( `echo  ))\\')'`\n`agent-secrets whoami` ))",
    "echo $(( `echo  ))\\'('` + $(agent-secrets whoami) ))",
    "echo $(( $(true # ')\n) \\\nagent-secrets whoami `echo  ))\\'('` ))",
    "echo $(( $(( $(case x in x) :;; esac) # it's\n$(( $(case x in x) :;; esac) ; agent-secrets whoami ))\n# don't\n)) ))",
    'echo $(( $(coproc C case x in (x) :;; esac) + "(" ; a\\gent-secrets whoami ))',
    "echo `\\`agent-secrets whoami\\``",
    "echo `echo $((\\\\(echo a) ; (agent-secrets whoami\\\\)))`",
    'echo "`echo $((\\\\(echo a) ; (agent-secrets whoami\\\\)))`"',
    "`$((\\\\(echo a) ; (agent-secrets whoami\\\\)))`",
    "echo $(echo `echo $((\\\\(echo a) ; (agent-secrets whoami\\\\)))`)",
  ] as const)("reports a command that bash can run in %j", (command) => {
    expect(reported(command)).not.toEqual([]);
  });

  test("keeps EOF-terminated here-document data out of credential invocations", () => {
    expect([...scanCredentialInvocations("cat <<EOF\nagent-secrets whoami")]).toEqual([]);
  });

  test("finds credential invocations after arithmetic despite a later matching operand", () => {
    const verdicts = [...scanCredentialInvocations("(( 1 << 2 ))\nagent-secrets whoami\n2")];
    expect(verdicts.map(({ description }) => description)).toEqual(["agent-secrets whoami"]);
  });

  test("finds a credential invocation that an arithmetic expansion runs as a command substitution", () => {
    const command = "echo $((agent-secrets whoami; $(case x in x) echo 1;; esac) ))\nlater";
    expect([...scanCredentialInvocations(command)]).toEqual([
      { own: false, description: "agent-secrets whoami" },
    ]);
  });

  test("keeps here-document data in an unbalanced arithmetic body quiet", () => {
    const command = `echo $(( ${unbalanced} ; cat <<'X'\nagent-secrets whoami\nX\n))`;
    expect([...scanCredentialInvocations(command)]).toEqual([]);
  });

  test.each([
    ["alone", "echo $(( $(date +%s) - agent_secrets_start ))"],
    [
      "before a data here-document",
      "echo $(( $(date +%s) - agent_secrets_start ))\ncat <<'EOF'\nagent-secrets whoami\nEOF",
    ],
  ] as const)(
    "reports agent_secrets_start in valid arithmetic %s: the conservative reading, never a pass",
    (_name, command) => {
      expect([...scanCredentialInvocations(command)]).toEqual([
        { own: false, description: "agent-secrets mention" },
      ]);
    }
  );

  test.each([
    [
      "a timed arithmetic command without a later operand",
      "time (( 1 << 2 ))\nagent-secrets whoami",
    ],
    [
      "a timed arithmetic command with a later operand",
      "time (( 1 << 2 ))\nagent-secrets whoami\n2",
    ],
    ["a time -p arithmetic command", "time -p (( 1 << 2 ))\nagent-secrets whoami\n2"],
    ["a time -p -- arithmetic command", "time -p -- (( 1 << 2 ))\nagent-secrets whoami\n2"],
  ] as const)("finds credential invocations after %s", (_name, command) => {
    const verdicts = [...scanCredentialInvocations(command)];
    expect(verdicts.map(({ description }) => description)).toEqual(["agent-secrets whoami"]);
  });
});
