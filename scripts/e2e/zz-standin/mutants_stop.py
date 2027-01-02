'''Breaks one judgment at a time in agent-stop.sh; its self-test must go red for each.'''
import subprocess

path = "scripts/e2e/agent-stop.sh"
good = open(path).read()
faults = {
    "any cancelled task counts": (" and (.key | IN($keys[])))", ")"),
    "a task that stands counts": ("any(.tasks[]; .cancelled and ", "any(.tasks[]; "),
    "the other agent may end": ("elif $is == [] then", "elif false then"),
    "the other agent may be a new one": ("elif ($is | map(del(.conversation))) != ($was | map(del(.conversation))) then", "elif false then"),
    "the other agent may have another conversation": ("elif $is != $was then", "elif false then"),
    "a lost conversation is another one": ("elif any($is[]; .conversation == null) then", "elif false then"),
    "an old agent is a new one": (" - [$before[] | {agent, generation}]", ""),
    "a time before the stop counts": ("select(. > $after)", "select(true)"),
    "a cut counts as a way to the pod": ('.action == "count" and ', ""),
    "any lost event is the stop": ('.action == "lose" and .most > 0', '.action == "lose" and .requests > 0'),
    "a line before the stop counts": ("$1 > from && ", ""),
    "a line after the end counts": (" && $1 <= to", ""),
    "two new attempts are fine": ("elif ($new | length) != 1 then", "elif $new == [] then"),
    "two starts are fine": ("elif $new[0].starts != 1 then", "elif false then"),
    "no attempt before the stop is fine": ('if $was == [] then "UNKNOWN Dispatch had no attempt', 'if false then "UNKNOWN Dispatch had no attempt'),
    "the control holds on the turn alone": ("(^|; )job\\ wrote", "wrote"),
    "silence is fine": ("$now - $last > 60 then", "$now - $last > 6000 then"),
    "nobody saw the other agent": ('if $was == [] then "UNKNOWN nobody', 'if false then "UNKNOWN nobody'),
    "no conversation is fine": ("any($was[]; .conversation == null)", "false"),
    "the quiet minutes look for another name": ("(.agent | IN($place, $agent) | not)", "(.agent | IN($place, $agent))"),
    "the quiet minutes miss an architect": ("$place == \"\" or (", "("),
    "the count starts at the last reading": ("stopped=${at[0]} began=${at[1]}", ":"),
    "the agent has its plan name": ("select(.agent | IN($place, $agent)) | {gen", "select(.agent == $agent) | {gen"),
    "work that cannot be compared is fine": ('echo "UNKNOWN nobody can compare the work', ': "UNKNOWN nobody can compare the work'),
    "the work is an argument": ('jq -nr --slurpfile before "$1" --slurpfile after "$2"', 'jq -nr --argjson before "[$(cat "$1")]" --argjson after "[$(cat "$2")]"'),
    "the agent has the name of its place only": ("select(.agent | IN($place, $agent)) | {gen", "select(.agent == $place) | {gen"),
    "the quiet minutes know the place only": ("(.agent | IN($place, $agent) | not)", ".agent != $place"),
    "a launch is its generation": ("print pid, generation[pid], home[pid]", 'print pid, generation[pid], "x"'),
    "a launch is its state directory": ("print pid, generation[pid], home[pid]", 'print pid, "1", home[pid]'),
    "each launch is an old one": ("old = is[id[1]] in was", "old = 1"),
    "a process that nobody can read is an old one": ("else next", "else old = 1"),
    "a known process that nobody can read has ended": ('if (index(seen, " " $1 " ")) old = 1', "if (0) old = 1"),
    "a file that stood still is fine": ("$1 > at - 5 && $1 <= at", "$1 <= at"),
    "a later line is fine": ("$1 > at - 5 && $1 <= at", "$1 > at - 5"),
    "a launch after the stop is fine": ('map("the agent \\(.) was launched', 'map(empty | "the agent \\(.) was launched'),
    "the other agent may not be launched": (" | unique - [$stays] |", " | unique |"),
    "launches that cannot be compared are fine": ('echo "UNKNOWN nobody can compare the launches', ': "UNKNOWN nobody can compare the launches'),
    "an old attempt may start again": ("elif $is - $was != $new then", "elif false then"),
    "a new agent may run beside an old one": ("elif any($ends[]; ", "elif any(empty; "),
    "an old launch without an end is fine": (". == null or (moment >", ". != null and (moment >"),
    "a time is compared with its last letter": ('def moment: sub("Z$"; "");', "def moment: .;"),
    "the time since the move back is not counted from it": ("fromdateiso8601) - $moved", "fromdateiso8601) - 0"),
    "the first conversation counts": ("conversation: $sessions[-1]", "conversation: $sessions[0]"),
}
try:
    for name, (old, new) in faults.items():
        if good.count(old) != 1:
            print("MUTANT NOT PLANTED", name, good.count(old))
            continue
        open(path, "w").write(good.replace(old, new))
        ran = subprocess.run(["bash", path, "--self-test"], capture_output=True, text=True, timeout=120)
        lines = [line for line in ran.stderr.splitlines() if line.startswith("FAIL")]
        print("red" if ran.returncode else "STAYS GREEN", "|", name, "|", *[line[:110] for line in lines[:1]], flush=True)
finally:
    open(path, "w").write(good)
