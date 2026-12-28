//! A plug-in that loads its project itself, unwatched, and names a load program that loads it in the same way. The engine
//! starts that program under the recorder where what it read last time is not all the same now, asks it after the units,
//! and keeps what it read where both loads agree (contract, draft 30).
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::Scratch;
use serde_json::Value;
use std::collections::BTreeMap;
use std::process::{Command, Output, Stdio};
use std::time::{Duration, Instant};

/// A project of the plug-in `loader-plugin`, which names its load program.
struct Project {
    scratch: Scratch,
}

/// What one run said: how each unit ended and why, standard error, and the counts of its profile line.
struct Said {
    units: BTreeMap<String, String>,
    errors: String,
    counts: Value,
}

impl Project {
    fn new(units: &[(&str, &str)]) -> Self {
        let scratch = Scratch::new();
        let pipeline: String = units.iter().map(|(unit, param)| format!("{unit}={param}\n")).collect();
        scratch.write("pipeline.txt", &pipeline);
        for (unit, _) in units {
            scratch.write(&format!("in/{unit}.txt"), "in");
        }
        scratch.write("extra.txt", "extra");
        Self { scratch }
    }

    fn command(&self, extra: &[&str]) -> Command {
        let mut engine = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
        engine.arg("run").arg("--store").arg(self.scratch.store_dir()).arg("--root").arg(self.scratch.path(""));
        engine.args(["--maker", "loader=1"]).args(extra).env("INCREMENTAL_PROFILE", "1");
        engine.args(["--", env!("CARGO_BIN_EXE_loader-plugin"), "--load"]);
        engine
    }

    fn engine(&self, extra: &[&str]) -> Output {
        self.command(extra).output().unwrap()
    }

    fn run(&self) -> Said {
        self.run_with(&[])
    }

    fn run_with(&self, extra: &[&str]) -> Said {
        let ran = self.engine(extra);
        let errors = String::from_utf8_lossy(&ran.stderr).into_owned();
        assert!(ran.status.success(), "{errors}");
        let line = |line: &str| {
            let (word, rest) = line.split_once(' ')?;
            let (unit, why) = rest.trim_start().split_once(": ")?;
            Some((unit.to_owned(), format!("{word}: {why}")))
        };
        let units = String::from_utf8(ran.stdout).unwrap().lines().filter_map(line).collect();
        let profile = errors.lines().find_map(|one| serde_json::from_str::<Value>(one).ok()).unwrap_or_default();
        Said { units, counts: profile["profile"]["counts"].clone(), errors }
    }

    /// The exit code of a run without the plug-in.
    fn if_unchanged(&self) -> Option<i32> {
        self.engine(&["--if-unchanged"]).status.code()
    }

    /// How many times the load program started.
    fn loads(&self) -> usize {
        std::fs::read_to_string(self.scratch.path("state/loads.log")).map_or(0, |log| log.lines().count())
    }

    /// What `incremental-engine` with these words printed, with the plug-in started with these arguments.
    fn printed(&self, words: &[&str], plugin: &[&str]) -> String {
        let mut engine = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
        engine.args(words).arg("--store").arg(self.scratch.store_dir()).arg("--root").arg(self.scratch.path(""));
        let done = engine.arg("--").arg(env!("CARGO_BIN_EXE_loader-plugin")).args(plugin).output().unwrap();
        assert!(done.status.success(), "{}", String::from_utf8_lossy(&done.stderr));
        String::from_utf8(done.stdout).unwrap()
    }
}

#[test]
fn a_load_on_which_both_agree_is_kept_and_does_not_start_again() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    let first = project.run();
    assert!(first.units.values().all(|how| how.starts_with("ran")), "{:?}", first.units);
    assert_eq!(project.loads(), 1, "the load starts beside the plug-in: {}", first.errors);
    assert!(!first.errors.contains("load: "), "{}", first.errors);
    assert!(
        first.counts.get("load_wait_ms").is_some() && first.counts.get("load_cpu_ms").is_some(),
        "{}",
        first.errors
    );
    let again = project.run();
    assert!(again.units.values().all(|how| how.starts_with("kept")), "{:?}", again.units);
    assert_eq!(project.loads(), 1, "what it read is the same, so it does not start: {}", again.errors);
    assert_eq!(again.counts["questions_to_the_plug_in"], 2, "only \"may it be kept\", asked anew: {}", again.errors);
    assert!(again.counts.get("load_wait_ms").is_none(), "{}", again.errors);
}

#[test]
fn an_edit_of_an_input_does_not_start_the_load_and_an_edit_of_the_project_does() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.run();
    project.scratch.write("in/a.txt", "other");
    let input = project.run();
    assert!(input.units["a"].starts_with("ran") && input.units["b"].starts_with("kept"), "{:?}", input.units);
    assert_eq!(project.loads(), 1, "{}", input.errors);
    project.scratch.write("pipeline.txt", "a=three\nb=two\n");
    let edited = project.run();
    assert!(edited.units["a"].starts_with("ran") && edited.units["b"].starts_with("kept"), "{:?}", edited.units);
    assert_eq!(project.loads(), 2, "{}", edited.errors);
    let after = project.run();
    assert!(after.units.values().all(|how| how.starts_with("kept")), "{:?}", after.units);
    assert_eq!(project.loads(), 2, "{}", after.errors);
}

/// An answer that rests on the load counts as unchanged only where this run looked at all that the recorded load read, or
/// ran the load. Else it is asked again: in `status`, where the recorded load does not hold, and where the plug-in names no
/// load, in `status`, in a run of one unit, and in a run of all.
#[test]
fn where_nothing_looked_at_what_the_load_read_what_rests_on_it_is_asked_again() {
    // `status` changes nothing, so the first three share a project; the run of `a` does, so the run of all has its own.
    let cases: [&[(&[&str], &[&str])]; 2] =
        [&[(&["status"], &["--load"]), (&["status"], &[]), (&["run", "a"], &[])], &[(&["run"], &[])]];
    for steps in cases {
        let project = Project::new(&[("a", "one"), ("b", "two")]);
        project.run();
        let again = project.run();
        assert!(again.units.values().all(|how| how.starts_with("kept")), "{:?}", again.units);
        project.scratch.write("pipeline.txt", "a=three\nb=two\n");
        for (words, plugin) in steps {
            let printed = project.printed(words, plugin);
            let a = printed.lines().find(|line| line.split_whitespace().nth(1) == Some("a:")).unwrap_or_default();
            assert!(a.starts_with("runs ") || a.starts_with("ran "), "{words:?} {plugin:?}: {printed}");
            if words[0] == "run" {
                assert!(project.scratch.read("out/a.txt").starts_with("three"), "{words:?}");
            }
        }
    }
}

/// Each way in which the load is not recorded: nothing that rests on it is kept, the run makes no set, and the next run starts
/// the load again.
fn is_not_recorded(fault: &str, what: &str, said: &str) {
    let project = Project::new(&[("a", "one")]);
    project.scratch.write("states/one.txt", "");
    project.scratch.write(fault, what);
    let first = project.run();
    assert!(first.errors.contains("load: not recorded: ") && first.errors.contains(said), "{}", first.errors);
    assert!(first.errors.contains("the load of the project is not recorded"), "no set: {}", first.errors);
    assert_eq!(project.if_unchanged(), Some(3), "{}", first.errors);
    let again = project.run();
    // No layer was kept that rested on the load: the answers that rested on it are asked anew, and none was there to drop.
    let (kept, dropped) = (&again.counts["answers_from_layers"], &again.counts["layers_that_no_longer_held"]);
    assert!(kept == 0 && dropped == 0, "{}", again.errors);
    assert_eq!(project.loads(), 2, "{}", again.errors);
}

#[test]
fn two_loads_that_differ_keep_nothing_that_rests_on_the_load() {
    is_not_recorded("differ.txt", "", r#"the two loads differ: {"own":["param","a"]}"#);
}

#[test]
fn a_load_that_says_that_an_answer_is_not_all_is_not_recorded() {
    is_not_recorded("printed.txt", "", "is not all: it printed something");
}

#[test]
fn a_load_that_the_recorder_did_not_see_whole_is_not_recorded() {
    is_not_recorded("gap.txt", ".", "the recorder did not see all that it used");
    // The load leaves out `state`, and this is another directory.
    is_not_recorded(
        "gap.txt",
        "states",
        "the recorder did not see all that it used: host: states: how much space is free",
    );
}

/// A tool holds locks in its own memory, looks how much space is free there, and changes it. That says nothing about the
/// project.
#[test]
fn what_the_recorder_cannot_see_at_a_path_that_the_load_leaves_out_does_not_count() {
    let project = Project::new(&[("a", "one")]);
    project.scratch.write("gap.txt", "state");
    let first = project.run();
    assert!(!first.errors.contains("load: "), "{}", first.errors);
    assert_eq!(project.if_unchanged(), Some(0), "{}", first.errors);
    project.run();
    assert_eq!(project.loads(), 1, "{}", first.errors);
    project.scratch.write("extra.txt", "edited");
    assert_eq!(project.if_unchanged(), Some(3), "what the load read elsewhere still counts");
}

/// `/proc/stat` is another one at each look. A client that accepts that by its name accepts it for the load as well.
#[test]
fn a_change_that_the_client_accepts_is_no_reason_not_to_record_the_load() {
    let project = Project::new(&[("a", "one")]);
    project.scratch.write("gap.txt", "/proc/stat");
    let space = ["--accept", "host: /proc/stat"];
    let not_accepted = project.run_with(&space);
    assert!(not_accepted.errors.contains("load: not recorded: ") && not_accepted.errors.contains("moved: /proc/stat"));
    let accepts = [&space[..], &["--accept", "moved: /proc/stat"]].concat();
    let first = project.run_with(&accepts);
    assert!(!first.errors.contains("load: "), "{}", first.errors);
    project.run_with(&accepts);
    assert_eq!(project.loads(), 2, "one for each first run above");
}

/// What the client says with `--fact` is what the recorder cannot see, such as an open file that the project reads. The plug-in
/// loads the project with it, so a load that was recorded with another one says nothing about this one.
#[test]
fn a_load_that_was_recorded_with_another_fact_of_the_client_does_not_hold() {
    let project = Project::new(&[("a", "one")]);
    project.run_with(&["--fact", "hidden=1"]);
    project.run_with(&["--fact", "hidden=1"]);
    assert_eq!(project.loads(), 1);
    let other = project.run_with(&["--fact", "hidden=2"]);
    assert_eq!(project.loads(), 2, "{}", other.errors);
    let asked = |said: &Said| said.counts["questions_to_the_plug_in"].as_u64().unwrap();
    let again = project.run_with(&["--fact", "hidden=2"]);
    assert_eq!(project.loads(), 2, "{}", again.errors);
    assert!(asked(&other) > asked(&again), "each answer that rests on the load is asked anew: {}", other.errors);
    assert!(again.units["a"].starts_with("kept"), "{:?}", again.units);
    let status = |fact: &str| project.printed(&["status", "--fact", fact], &["--load"]);
    assert!(status("hidden=2").starts_with("holds"), "{}", status("hidden=2"));
}

/// The client hands the project something at a path that the load leaves out, and says so with `--fact`. A load in a run with
/// another fact is another load, also where it reads the same: a layer made with the one holds not with the other, also for
/// a unit that no run with the other fact asked yet.
#[test]
fn a_layer_made_with_another_fact_does_not_hold_where_the_load_reads_the_same() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.scratch.write("state/hidden.txt", "1");
    project.run_with(&["--fact", "hidden=1"]);
    assert_eq!(project.scratch.read("out/a.txt"), "one1in");
    project.scratch.write("state/hidden.txt", "2");
    let b = project.run_with(&["--fact", "hidden=2", "b"]);
    assert_eq!(project.scratch.read("out/b.txt"), "two2in", "{:?} {}", b.units, b.errors);
    let a = project.run_with(&["--fact", "hidden=2", "a"]);
    assert!(a.units["a"].starts_with("ran"), "{:?} {}", a.units, a.errors);
    assert_eq!(project.scratch.read("out/a.txt"), "one2in");
    // The load of the run with b was not asked about a: it runs again after the units, with a's question.
    assert_eq!(project.loads(), 3, "{}", a.errors);
}

/// What the client accepts goes to the recorder of the load, and the variables that it gives go to the load: a load that was
/// recorded with others does not hold.
#[test]
fn a_load_that_was_recorded_with_another_accept_or_give_does_not_hold() {
    let project = Project::new(&[("a", "one")]);
    project.run();
    let accept = ["--accept", "host: uname"];
    let accepted = project.run_with(&accept);
    assert_eq!(project.loads(), 2, "another accept: {}", accepted.errors);
    project.run_with(&accept);
    assert_eq!(project.loads(), 2);
    let given = project.run_with(&[&accept[..], &["--give", "PATH"]].concat());
    assert_eq!(project.loads(), 3, "another give: {}", given.errors);
}

/// A record of the load by an engine that kept no digest of what the load was handed says nothing of that: the load starts
/// again, and its new record holds.
#[test]
fn a_record_of_the_load_without_a_digest_of_what_it_was_handed_does_not_hold() {
    let project = Project::new(&[("a", "one")]);
    project.run();
    let dir = project.scratch.store_dir().join("loads");
    let mut older = 0;
    for entry in std::fs::read_dir(&dir).unwrap() {
        let path = entry.unwrap().path();
        let kept: Value = serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
        let read = kept.as_array().unwrap().last().unwrap().clone();
        std::fs::write(&path, serde_json::to_vec(&serde_json::json!(["incremental load 1", read])).unwrap()).unwrap();
        older += 1;
    }
    assert_eq!(older, 1, "one record of the load");
    let again = project.run();
    assert_eq!(project.loads(), 2, "{}", again.errors);
    assert!(!again.errors.contains("load: "), "{}", again.errors);
    project.run();
    assert_eq!(project.loads(), 2);
}

/// A unit writes a file that the load read, after the load read it and before the load program ended. The recorder looks
/// again at what the load read when it ends, and the engine looks after the run: either way the load is not recorded.
#[test]
fn a_file_that_changed_after_the_load_read_it_shows_in_the_look_after_the_run() {
    let project = Project::new(&[("touch", "one")]);
    let first = project.run();
    assert!(first.errors.contains("load: not recorded: ") && first.errors.contains("extra.txt"), "{}", first.errors);
    assert_eq!(project.if_unchanged(), Some(3), "{}", first.errors);
}

#[test]
fn a_run_leaves_a_set_that_rests_on_what_the_load_read() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.run();
    assert_eq!(project.if_unchanged(), Some(0));
    project.scratch.write("extra.txt", "edited");
    assert_eq!(project.if_unchanged(), Some(3), "only the load reads it");
    project.scratch.write("extra.txt", "extra");
    // A run in which the load holds leaves such a set as well. The set before it does not hold: an input of `a` changed.
    project.scratch.write("in/a.txt", "other");
    project.run();
    assert_eq!(project.loads(), 1);
    assert_eq!(project.if_unchanged(), Some(0));
    project.scratch.write("extra.txt", "again");
    assert_eq!(project.if_unchanged(), Some(3));
}

/// The engine is killed while it waits for the load program, after it wrote the layers of the run. A layer that rests on
/// the load has an answer of that run alone, so the next run asks the plug-in anew.
#[test]
fn a_layer_made_while_the_load_ran_holds_in_no_later_run() {
    let project = Project::new(&[("a", "one")]);
    project.scratch.write("slow.txt", "");
    let mut engine = project.command(&[]).stdout(Stdio::null()).stderr(Stdio::null()).spawn().unwrap();
    let layers = project.scratch.store_dir().join("layers");
    let began = Instant::now();
    while std::fs::read_dir(&layers).map_or(0, Iterator::count) == 0 {
        assert!(began.elapsed() < Duration::from_secs(60), "the run wrote no layers");
        std::thread::sleep(Duration::from_millis(10));
    }
    engine.kill().unwrap();
    engine.wait().unwrap();
    std::fs::remove_file(project.scratch.path("slow.txt")).unwrap();
    let again = project.run();
    // The layers of the killed run are there, and none of them holds.
    let (kept, dropped) = (&again.counts["answers_from_layers"], &again.counts["layers_that_no_longer_held"]);
    assert!(kept == 0 && dropped.as_u64() > Some(0), "{}", again.errors);
}

/// The recorded load holds only for the questions that it was asked: the load reads what a question needs, as the plug-in
/// does. An answer that rests on the load and asks another question makes the load program run after the units, and what it
/// read for it goes into the record.
#[test]
fn a_question_that_the_recorded_load_was_not_asked_starts_the_load_after_the_units() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.scratch.write("params/b.txt", "1");
    project.run_with(&["a"]);
    project.run_with(&["b"]);
    let before = project.loads();
    project.scratch.write("params/b.txt", "2");
    let asked = project.run_with(&["b"]);
    assert!(asked.units["b"].starts_with("ran"), "{:?}", asked.units);
    assert_eq!(project.loads(), before + 1, "the load program ran after the units: {}", asked.errors);
    assert!(!asked.errors.contains("load: "), "{}", asked.errors);
    project.scratch.write("params/b.txt", "3");
    let again = project.run_with(&["b"]);
    assert!(again.units["b"].starts_with("ran"), "{:?} {}", again.units, again.errors);
    assert_eq!(project.scratch.read("out/b.txt"), "two3in");
    let kept = project.run_with(&["b"]);
    assert!(kept.units["b"].starts_with("kept"), "{:?} {}", kept.units, kept.errors);
}

/// What the record was asked stays in it, as long as all that the load read holds: once each question was asked, runs of one
/// unit and of the other start the load no more. A unit asks new questions twice: in its first run what the plug-in says of
/// it, and in its second the answers that its record has, as a run without a record asks none.
#[test]
fn runs_of_one_unit_and_of_the_other_start_the_load_only_for_a_question_that_is_new() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    let mut loads = Vec::new();
    for unit in ["a", "b", "a", "b"] {
        project.run_with(&[unit]);
        loads.push(project.loads());
    }
    assert_eq!(loads, [1, 2, 3, 4], "one load for each run in which a question is new");
    let first = project.loads();
    for unit in ["a", "b", "a", "b"] {
        let said = project.run_with(&[unit]);
        assert!(said.units[unit].starts_with("kept"), "{:?} {}", said.units, said.errors);
    }
    assert_eq!(project.loads(), first, "no question is new");
}

/// A unit changes what the load reads for a question after the plug-in answered it: the two answers differ, and nothing that
/// rests on the load is recorded. The next run asks again.
#[test]
fn a_unit_that_changes_what_the_load_reads_for_a_question_leaves_no_record_of_it() {
    let project = Project::new(&[("b", "two"), ("write_b", "w")]);
    project.run_with(&["b"]);
    let changed = project.run_with(&["b", "write_b"]);
    assert!(changed.units["b"].starts_with("kept"), "{:?} {}", changed.units, changed.errors);
    assert!(changed.units["write_b"].starts_with("ran"), "{:?}", changed.units);
    assert!(changed.errors.contains("load: not recorded: the two loads differ"), "{}", changed.errors);
    let after = project.run_with(&["b"]);
    assert!(after.units["b"].starts_with("ran"), "{:?} {}", after.units, after.errors);
    assert_eq!(project.scratch.read("out/b.txt"), "twowrittenin");
    assert!(!after.errors.contains("load: "), "{}", after.errors);
}
