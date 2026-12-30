//! A plug-in that loads its project itself, unwatched, and names a load program that loads it in the same way. The engine
//! starts that program under the recorder in each run, asks it after the units, and compares its answers with the plug-in's.
//! No layer that rests on the load is kept (contract, draft 34).
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::{Closures, Scratch, asker, by_asker, done, engine_program, file, got, layer, own, yes};
use incremental::drive::{End, Now, status};
use incremental::message::Question;
use incremental::store::{Maker, OLDER_PARTS, Store};
use incremental::world::digest;
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};
use std::process::{Command, Output, Stdio};
use std::time::{Duration, Instant};

/// What standard error says where nothing that rests on the load may be kept.
const NOT_KEPT: &str = "load: nothing that rests on it is kept: ";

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
        let mut engine = engine_program();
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

    /// How many times the load program started.
    fn loads(&self) -> usize {
        std::fs::read_to_string(self.scratch.path("state/loads.log")).map_or(0, |log| log.lines().count())
    }

    /// What `incremental-engine` with these words printed, with the plug-in started with these arguments.
    fn printed(&self, words: &[&str], plugin: &[&str]) -> String {
        let mut engine = engine_program();
        engine.args(words).arg("--store").arg(self.scratch.store_dir()).arg("--root").arg(self.scratch.path(""));
        let done = engine.arg("--").arg(env!("CARGO_BIN_EXE_loader-plugin")).args(plugin).output().unwrap();
        assert!(done.status.success(), "{}", String::from_utf8_lossy(&done.stderr));
        String::from_utf8(done.stdout).unwrap()
    }

    /// Each layer that the store keeps for the plug-in, as its question, with whether it rests on the load: by itself, or
    /// through another layer.
    fn layers(&self) -> BTreeMap<String, bool> {
        let mut store = Store::open(&self.scratch.store_dir()).unwrap();
        let maker = Maker { plugin: "loader".to_owned(), version: "1".to_owned(), ..Maker::default() };
        let layers = store.layers(&maker, |_| 0).unwrap();
        let text = |question: &Question| serde_json::to_string(question).unwrap();
        let rests: BTreeMap<String, Vec<String>> = layers
            .iter()
            .map(|((_, question), layer)| {
                let notes = layer.notes.iter().map(|note| text(store.facts.question(*note))).collect();
                (text(store.facts.questions.get(*question)), notes)
            })
            .collect();
        let load = text(&Question::Load("project".to_owned()));
        let mut on_load: BTreeSet<&String> = BTreeSet::new();
        loop {
            let more: Vec<&String> = rests
                .iter()
                .filter(|(question, notes)| {
                    !on_load.contains(question) && notes.iter().any(|note| *note == load || on_load.contains(note))
                })
                .map(|(question, _)| question)
                .collect();
            if more.is_empty() {
                break;
            }
            on_load.extend(more);
        }
        rests.keys().map(|question| (question.clone(), on_load.contains(question))).collect()
    }
}

#[test]
fn the_load_starts_in_each_run_and_a_unit_on_which_both_agree_is_kept() {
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
    assert_eq!(project.loads(), 2, "it starts in each run: {}", again.errors);
    assert!(!again.errors.contains("load: "), "{}", again.errors);
    assert_eq!(again.counts["answers_from_layers"], 0, "each answer rests on the load: {}", again.errors);
    assert!(again.counts.get("load_wait_ms").is_some(), "{}", again.errors);
}

#[test]
fn an_edit_of_an_input_or_of_the_project_runs_only_the_unit_that_it_changes() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.run();
    project.scratch.write("in/a.txt", "other");
    let input = project.run();
    assert!(input.units["a"].starts_with("ran") && input.units["b"].starts_with("kept"), "{:?}", input.units);
    project.scratch.write("pipeline.txt", "a=three\nb=two\n");
    let edited = project.run();
    assert!(edited.units["a"].starts_with("ran") && edited.units["b"].starts_with("kept"), "{:?}", edited.units);
    let after = project.run();
    assert!(after.units.values().all(|how| how.starts_with("kept")), "{:?}", after.units);
    assert_eq!(project.loads(), 4, "{}", after.errors);
}

/// An answer that rests on the load is asked again: in `status`, which starts no load, also where the plug-in names none,
/// in a run of one unit, and in a run of all.
#[test]
fn an_answer_that_rests_on_the_load_is_asked_again_where_the_load_read_another_thing() {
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

/// Each way in which the load does not agree with the plug-in, or is not seen whole: standard error says why, and the keep
/// on the load does not stand, so the unit runs in the same run. The first run asks no param, as the unit has no record;
/// the second asks it for the record of the first, and asks the load it too. No layer in the store rests on the load.
///
/// The load starts once more where it does not hold: with the plug-in that starts anew. The first run asks a param of nobody,
/// so two loads that differ show only in the second one, and `loads` says how many starts that makes.
fn keeps_nothing(fault: &str, what: &str, said: &str, loads: usize) {
    let project = Project::new(&[("a", "one")]);
    project.scratch.write("states/one.txt", "");
    project.scratch.write(fault, what);
    project.run();
    let layers = project.layers();
    assert!(layers.values().all(|on_load| !on_load), "{layers:?}");
    let again = project.run();
    assert!(again.errors.contains(NOT_KEPT) && again.errors.contains(said), "{}", again.errors);
    assert!(again.units["a"].starts_with("ran"), "{:?} {}", again.units, again.errors);
    assert_eq!(project.loads(), loads, "{}", again.errors);
}

#[test]
fn two_loads_that_differ_keep_nothing_that_rests_on_the_load() {
    keeps_nothing("differ.txt", "", r#"the two loads differ: {"own":["param","a"]}"#, 3);
}

#[test]
fn a_load_that_says_that_an_answer_is_not_all_keeps_nothing_that_rests_on_it() {
    keeps_nothing("printed.txt", "", "is not all: it printed something", 4);
}

#[test]
fn a_load_that_the_recorder_did_not_see_whole_keeps_nothing_that_rests_on_it() {
    keeps_nothing("gap.txt", ".", "the recorder did not see all that it used", 4);
    // The load leaves out `state`, and this is another directory.
    keeps_nothing(
        "gap.txt",
        "states",
        "the recorder did not see all that it used: host: states: how much space is free",
        4,
    );
}

/// A load program that does not start, as there is none, or that ends before it answers, as it does not exist or does
/// nothing: no keep may rest on the load in that run, so the unit runs, and says why. Both runs name the same broken
/// program, so nothing else differs between them, and the plug-in answers the same; the first run makes the record.
#[test]
fn where_the_load_program_does_not_start_or_ends_at_once_no_unit_is_kept_on_the_load() {
    let cases = [
        ("", "it did not start: its command is empty"),
        ("/nonexistent/load-program", "it did not say which plug-in it is"),
        ("/bin/true", "it did not say which plug-in it is"),
    ];
    for (command, said) in cases {
        let project = Project::new(&[("a", "one")]);
        project.scratch.write("load-command.txt", command);
        let first = project.run();
        assert!(first.units["a"].starts_with("ran"), "{command}: {:?} {}", first.units, first.errors);
        let again = project.run();
        assert!(again.errors.contains(&format!("{NOT_KEPT}{said}")), "{command}: {}", again.errors);
        let why = format!(
            "ran: its record is not used: it rests on the load of the project, which does not hold in this run: {said}"
        );
        assert!(again.units["a"].starts_with(&why), "{command}: {:?} {}", again.units, again.errors);
        let told = project.scratch.read("state/why.log");
        let told: serde_json::Value = serde_json::from_str(told.lines().last().unwrap()).unwrap();
        assert_eq!(told["excluded"]["kind"], "load", "{command}: {told}");
        assert_eq!(project.loads(), 0, "{command}: {}", again.errors);
    }
}

/// A tool holds locks in its own memory, looks how much space is free there, and changes it. That says nothing about the
/// project.
#[test]
fn what_the_recorder_cannot_see_at_a_path_that_the_load_leaves_out_does_not_count() {
    let project = Project::new(&[("a", "one")]);
    project.scratch.write("gap.txt", "state");
    for _ in 0..2 {
        let said = project.run();
        assert!(!said.errors.contains("load: "), "{}", said.errors);
    }
}

/// The kernel's `random/uuid` is another one at each look. A client that accepts that by its name accepts it for the load as well.
#[test]
fn a_change_that_the_client_accepts_is_no_reason_against_the_load() {
    let project = Project::new(&[("a", "one")]);
    project.scratch.write("gap.txt", "/proc/sys/kernel/random/uuid");
    let space = ["--accept", "host: /proc/sys/kernel/random/uuid"];
    let not_accepted = project.run_with(&space);
    assert!(
        not_accepted.errors.contains(NOT_KEPT) && not_accepted.errors.contains("moved: /proc/sys/kernel/random/uuid")
    );
    let accepts = [&space[..], &["--accept", "moved: /proc/sys/kernel/random/uuid: *"]].concat();
    for _ in 0..2 {
        let said = project.run_with(&accepts);
        assert!(!said.errors.contains("load: "), "{}", said.errors);
    }
    assert_eq!(project.loads(), 4, "one for each run, and one for the plug-in that started anew in the first one");
}

/// The client hands the project something at a path that the load leaves out. A layer made with one such thing must not hold
/// where the load reads the same with another, also for a unit that no run with the other asked yet.
#[test]
fn a_layer_made_with_another_fact_does_not_hold_where_the_load_reads_the_same() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.scratch.write("state/hidden.txt", "1");
    project.run();
    assert_eq!(project.scratch.read("out/a.txt"), "one1in");
    project.scratch.write("state/hidden.txt", "2");
    let b = project.run_with(&["b"]);
    assert_eq!(project.scratch.read("out/b.txt"), "two2in", "{:?} {}", b.units, b.errors);
    let a = project.run_with(&["a"]);
    assert!(a.units["a"].starts_with("ran"), "{:?} {}", a.units, a.errors);
    assert_eq!(project.scratch.read("out/a.txt"), "one2in");
    assert_eq!(project.loads(), 3, "one in each run: {}", a.errors);
}

/// After a run of a project with a load, the store keeps no layer that rests on `{"load": "project"}`, by itself or through
/// another answer, and the next run takes no answer from such a layer.
#[test]
fn the_store_keeps_no_layer_that_rests_on_the_load() {
    for deep in [false, true] {
        let project = Project::new(&[("a", "one"), ("b", "two")]);
        if deep {
            project.scratch.write("deep.txt", "");
        }
        project.run();
        let layers = project.layers();
        assert!(layers.values().all(|on_load| !on_load), "deep {deep}: {layers:?}");
        let again = project.run();
        assert!(again.units.values().all(|how| how.starts_with("kept")), "deep {deep}: {:?}", again.units);
        assert_eq!(again.counts["answers_from_layers"], 0, "deep {deep}: {}", again.errors);
    }
}

/// `status` starts no load, so it cannot know about a unit whose record rests on it, and says so. A unit behind it waits.
#[test]
fn status_says_of_a_unit_that_rests_on_the_load_that_only_a_run_can_know() {
    let project = Project::new(&[("a", "one"), ("after_a", "two"), ("b", "three")]);
    let first = project.run();
    assert!(first.units.values().all(|how| how.starts_with("ran")), "{:?}", first.units);
    let lines = |plugin: &[&str]| project.printed(&["status"], plugin);
    let printed = lines(&["--load"]);
    let unknown =
        |unit: &str| format!("unknown   {unit}: it rests on the load of the project, which only a run starts");
    let expected = [unknown("a"), "waits     after_a: it needs a".to_owned(), unknown("b")];
    assert_eq!(printed.lines().collect::<Vec<_>>(), expected, "{printed}");
}

/// The units of two askers ask the same, and only what the one asker gets rests on the load. The units of one asker are decided
/// by one walk through its answers, which says nothing of the other asker. And where a file changes on which the answers of one
/// asker rest, each of its units runs, also those that are decided after the first.
#[test]
fn what_one_asker_gets_rests_on_the_load_and_what_another_gets_does_not() {
    let scratch = Scratch::new();
    ["plain", "loads"].iter().for_each(|asker| scratch.write(asker, "1"));
    let load = Question::Load("project".to_owned());
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), None) if kind == "code" => by_asker(),
        (Question::Own(kind, _), Some(asker)) if kind == "code" => layer(&scratch.read(asker), &[own("binary", asker)]),
        (Question::Own(_, of), _) if of == "loads" => layer(&scratch.read(of), &[file(of), load.clone()]),
        (Question::Own(_, of), _) => layer(&scratch.read(of), &[file(of)]),
        _ => yes(asked),
    };
    let asker_of = |unit: &str| unit.split_once('.').unwrap().1.to_owned();
    let run = |unit: &str| done(unit, vec![got(own("code", "F"), &scratch.read(&asker_of(unit)))]);
    let names = ["1.plain", "2.loads", "3.plain", "4.loads", "5.plain"];
    let units = names.iter().map(|unit| asker(unit, &asker_of(unit))).collect();
    let mut plugin = Closures::new(units, answer, run);
    scratch.drive(&mut plugin);
    let now = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    let is_unknown = |unit: &&&str| matches!(now[**unit], Now::Unknown);
    assert_eq!(names.iter().filter(is_unknown).collect::<Vec<_>>(), [&"2.loads", &"4.loads"], "{now:?}");
    for changed in ["loads", "plain"] {
        scratch.write(changed, "2");
        let ends = scratch.drive(&mut plugin);
        let ran = ends.iter().filter(|(_, end)| matches!(end, End::Ran(..))).map(|(unit, _)| unit.as_str());
        assert!(ran.eq(names.into_iter().filter(|unit| asker_of(unit) == changed)), "{changed}: {ends:?}");
    }
}

/// The engine is killed while it waits for the load program, after it wrote the layers of the run. No layer of that run
/// rests on the load either, so the next run takes none and drops none.
#[test]
fn a_run_that_is_killed_while_the_load_runs_keeps_no_layer_that_rests_on_it() {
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
    let (kept, dropped) = (&again.counts["answers_from_layers"], &again.counts["layers_that_no_longer_held"]);
    assert!(kept == 0 && dropped == 0, "{}", again.errors);
}

/// The plug-in keeps from its start what a tool with a pool keeps: a worker, which holds a lock that the plug-in waits for
/// at its start, and a temporary directory. The load does not hold, so the engine starts the plug-in anew. The new process
/// does not wait for what the old one kept, nor finds it in its own temporary directory, and the run ends soon.
#[test]
fn a_plug_in_that_starts_anew_neither_waits_for_nor_finds_what_its_old_process_kept() {
    let project = Project::new(&[("a", "one")]);
    project.scratch.write("hold.txt", "");
    let temporary = project.scratch.path("temporary");
    std::fs::create_dir_all(&temporary).unwrap();
    let first = project.command(&[]).env("TMPDIR", &temporary).output().unwrap();
    assert!(first.status.success(), "{}", String::from_utf8_lossy(&first.stderr));
    project.scratch.write("differ.txt", "");
    let mut engine =
        project.command(&[]).env("TMPDIR", &temporary).stdout(Stdio::piped()).stderr(Stdio::piped()).spawn().unwrap();
    let began = Instant::now();
    while engine.try_wait().unwrap().is_none() {
        if began.elapsed() > Duration::from_secs(60) {
            engine.kill().unwrap();
            let workers = project.scratch.read("state/workers.log");
            let _ = Command::new("kill").arg("-KILL").args(workers.split_whitespace()).status();
            panic!("the run did not end: the new process waits for what the old one kept; workers: {workers}");
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    let again = engine.wait_with_output().unwrap();
    let (errors, printed) = (String::from_utf8_lossy(&again.stderr), String::from_utf8_lossy(&again.stdout));
    assert!(again.status.success() && errors.contains(NOT_KEPT) && errors.contains("the two loads differ"), "{errors}");
    assert!(printed.lines().any(|line| line.starts_with("ran ") && line.contains(" a: ")), "{printed}");
    let starts = project.scratch.read("state/starts.log");
    assert_eq!(starts.lines().collect::<Vec<_>>(), ["0", "0", "0"], "one start in the first run, two in the second");
}

/// A unit that is kept in the first pass and runs in the second, as the load does not hold, is reported once, as run, and
/// never first as kept: nothing about a unit is printed before the load is confirmed.
#[test]
fn a_unit_kept_before_the_load_did_not_hold_is_reported_once_as_run_and_only_after_the_load() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.run();
    project.scratch.write("differ.txt", "");
    let ran = project.engine(&[]);
    let printed = String::from_utf8(ran.stdout).unwrap();
    for unit in ["a:", "b:"] {
        let lines: Vec<&str> = printed.lines().filter(|line| line.split_whitespace().nth(1) == Some(unit)).collect();
        assert!(lines.len() == 1 && lines[0].starts_with("ran "), "{unit} {printed}");
    }
    // The load waits a minute before its first line. The engine is killed once `a` ran and the pass ended.
    std::fs::remove_file(project.scratch.path("differ.txt")).unwrap();
    project.scratch.write("slow.txt", "");
    project.scratch.write("in/a.txt", "other");
    let mut engine = project.command(&[]).stdout(Stdio::piped()).stderr(Stdio::null()).spawn().unwrap();
    let began = Instant::now();
    while !project.scratch.read("out/a.txt").ends_with("other") {
        assert!(began.elapsed() < Duration::from_secs(60), "a did not run");
        std::thread::sleep(Duration::from_millis(10));
    }
    std::thread::sleep(Duration::from_secs(1));
    engine.kill().unwrap();
    let killed = engine.wait_with_output().unwrap();
    assert_eq!(String::from_utf8_lossy(&killed.stdout), "", "printed before the load was confirmed");
}

/// Runs the engine with a greeting limit of 2 s, and gives how it ended and its standard error. A run that does not end
/// within a minute fails the test: the engine waits for good.
fn run_greeted(project: &Project) -> (bool, String) {
    let mut command = project.command(&[]);
    command.env("INCREMENTAL_GREETING_S", "2").stdout(Stdio::null()).stderr(Stdio::piped());
    let mut engine = command.spawn().unwrap();
    let began = Instant::now();
    while engine.try_wait().unwrap().is_none() {
        if began.elapsed() > Duration::from_secs(60) {
            engine.kill().unwrap();
            panic!("the run did not end: the engine waits for a first line that never comes");
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    let ended = engine.wait_with_output().unwrap();
    (ended.status.success(), String::from_utf8_lossy(&ended.stderr).into_owned())
}

/// A plug-in that never says which plug-in it is, at its first start or at its second, after the load did not hold: the
/// engine ends it after the limit, and ends with an error that names it and the start. A load program that does not say
/// it within the limit is a load that does not hold, and the run ends well.
#[test]
fn a_program_that_does_not_say_which_plug_in_it_is_within_the_limit_ends_the_wait() {
    let silent = "it did not say which plug-in it is within 2 s of its";
    let first = Project::new(&[("a", "one")]);
    first.scratch.write("mute.txt", "");
    first.scratch.write("state/greeted", "");
    let (good, errors) = run_greeted(&first);
    let plugin = env!("CARGO_BIN_EXE_loader-plugin");
    assert!(!good && errors.contains(&format!("plug-in {plugin}: {silent} first start")), "{errors}");
    let second = Project::new(&[("a", "one")]);
    second.run();
    second.scratch.write("mute.txt", "");
    second.scratch.write("differ.txt", "");
    let (good, errors) = run_greeted(&second);
    assert!(!good && errors.contains(&format!("plug-in loader: {silent} second start")), "{errors}");
    let load = Project::new(&[("a", "one")]);
    load.run();
    load.scratch.write("slow.txt", "");
    let (good, errors) = run_greeted(&load);
    assert!(good && errors.contains(NOT_KEPT) && errors.contains(&format!("{silent} first start")), "{errors}");
}

/// A store as an older engine left it: `loads` has a record of the load in the last form that it wrote, of which all that
/// the load read still holds, and `sets` has a file. A run ends well, starts the load, and decides each unit on this run's
/// answers; nothing fails because of these files. `collect` removes both directories.
#[test]
fn an_older_store_with_a_held_load_and_sets_fails_nothing_and_is_not_believed() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.run();
    let store = project.scratch.store_dir();
    let program = std::fs::canonicalize(env!("CARGO_BIN_EXE_loader-plugin")).unwrap();
    let load = json!({"command": [program, "load"], "leaves_out": ["state"]});
    let name = digest(json!(["loader", "1", load]).to_string().as_bytes());
    let file = |path: &str| {
        let answer = digest(project.scratch.read(path).as_bytes());
        json!([{ "file": path }, answer])
    };
    let read = json!([file("extra.txt"), file("pipeline.txt")]);
    let asked = json!([{"own": ["param", "a"]}, {"own": ["param", "b"]}]);
    let held = json!(["incremental load 3", digest(b"what it was handed"), read, asked]);
    std::fs::create_dir_all(store.join("loads")).unwrap();
    std::fs::write(store.join("loads").join(name), held.to_string()).unwrap();
    std::fs::create_dir_all(store.join("sets")).unwrap();
    std::fs::write(store.join("sets").join(digest(b"loader\x001")), b"incremental sets 2\nnot read\n").unwrap();
    // What the load leaves out changes the plug-in's answers, and the record of the load says nothing of it.
    project.scratch.write("state/hidden.txt", "2");
    let said = project.run();
    assert!(!said.errors.contains("load: ") && !said.errors.contains("not used"), "{}", said.errors);
    assert_eq!(project.loads(), 2, "the load started: {}", said.errors);
    assert!(said.units.values().all(|how| how.starts_with("ran")), "{:?}", said.units);
    assert_eq!(
        (project.scratch.read("out/a.txt"), project.scratch.read("out/b.txt")),
        ("one2in".into(), "two2in".into())
    );
    let mut collect = engine_program();
    let collected = collect.arg("collect").arg("--store").arg(&store).output().unwrap();
    assert!(collected.status.success(), "{}", String::from_utf8_lossy(&collected.stderr));
    for part in OLDER_PARTS {
        assert!(!store.join(part).exists(), "{part}");
    }
    let after = project.run();
    assert!(after.units.values().all(|how| how.starts_with("kept")), "{:?}", after.units);
}

/// A unit writes a file that the load read, after the load read it and before the load program ended. The recorder looks
/// again at what the load read when it ends, and the engine looks after the run: either way standard error says so.
#[test]
fn a_file_that_changed_after_the_load_read_it_shows_in_the_look_after_the_run() {
    let project = Project::new(&[("touch", "one")]);
    let first = project.run();
    assert!(first.errors.contains(NOT_KEPT) && first.errors.contains("extra.txt"), "{}", first.errors);
}

/// An answer for one unit reads what no other reads, in the plug-in and in the load: each run asks it anew, and the two
/// loads agree.
#[test]
fn an_answer_that_reads_more_for_one_question_is_asked_anew_in_each_run() {
    let project = Project::new(&[("a", "one"), ("b", "two")]);
    project.scratch.write("params/b.txt", "1");
    project.run_with(&["a"]);
    project.run_with(&["b"]);
    project.scratch.write("params/b.txt", "2");
    let asked = project.run_with(&["b"]);
    assert!(asked.units["b"].starts_with("ran"), "{:?}", asked.units);
    assert!(!asked.errors.contains("load: "), "{}", asked.errors);
    assert_eq!(project.scratch.read("out/b.txt"), "two2in");
    let kept = project.run_with(&["b"]);
    assert!(kept.units["b"].starts_with("kept"), "{:?} {}", kept.units, kept.errors);
    assert_eq!(project.loads(), 4);
}

/// A unit changes what the load reads for a question after the plug-in answered it: the two answers differ, standard error
/// says so, and the unit that was kept on the old answer runs in the same run, with what was written. The next run keeps it.
#[test]
fn a_unit_that_changes_what_the_load_reads_for_a_question_makes_a_unit_on_it_run_in_the_same_run() {
    let project = Project::new(&[("b", "two"), ("write_b", "w")]);
    project.run_with(&["b"]);
    let changed = project.run_with(&["b", "write_b"]);
    assert!(changed.units["b"].starts_with("ran"), "{:?} {}", changed.units, changed.errors);
    assert!(changed.units["write_b"].starts_with("ran"), "{:?}", changed.units);
    assert!(changed.errors.contains(&format!("{NOT_KEPT}the two loads differ")), "{}", changed.errors);
    assert_eq!(project.scratch.read("out/b.txt"), "twowrittenin");
    let after = project.run_with(&["b"]);
    assert!(after.units["b"].starts_with("kept"), "{:?} {}", after.units, after.errors);
    assert!(!after.errors.contains("load: "), "{}", after.errors);
}

/// What a run says of a unit that ran in it and that the next one starts.
fn starts_later(errors: &str, unit: &str) -> bool {
    errors.lines().any(|line| line.starts_with(&format!("{unit}: ")) && line.contains("the next run starts it"))
}

/// A unit makes anew what the load of the run read: `count_u` writes a count that the load of `u` reads. `u` then has the
/// count from before, so it starts again, once the load read what is there. `count_u` ran, and stays: what it makes would be
/// another count each time (seed 108794 of the search). What it was told of itself is the same after the new load, so its
/// record is good and the next run keeps both.
#[test]
fn a_unit_that_makes_anew_what_the_load_read_makes_the_run_load_again() {
    let project = Project::new(&[("u", "p"), ("count_u", "c")]);
    project.scratch.write("state/limit", "2");
    let has = || (project.scratch.read("given/u.txt"), project.scratch.read("out/u.txt"));
    let ran = project.run();
    assert_eq!(has(), ("1".to_owned(), "p1in".to_owned()), "{}", ran.errors);
    assert!(ran.errors.contains(NOT_KEPT), "{}", ran.errors);
    assert!(!ran.errors.contains("the next run starts it"), "{}", ran.errors);
    assert_eq!(project.loads(), 2, "{}", ran.errors);
    let after = project.run();
    assert_eq!(has(), ("1".to_owned(), "p1in".to_owned()), "{}", after.errors);
    assert!(after.units.values().all(|how| how.starts_with("kept")), "{:?} {}", after.units, after.errors);
}

/// A load that does not hold has all units decided once more. Nothing here rests on it. A unit whose record may miss
/// something starts once in each run all the same: that run says that the next one starts it, and why. So does one that
/// fails, which needs no word for that. The controls are a load that holds, and a unit that misses nothing.
#[test]
fn a_unit_with_a_gap_in_its_record_starts_once_in_a_run_whose_load_does_not_hold() {
    let gap = "its record is not used: its record may miss something: it left a process running";
    for does_hold in [false, true] {
        let project = Project::new(&[("loose_u", "p"), ("u", "p"), ("fails_u", "p")]);
        project.scratch.write("apart.txt", "");
        if !does_hold {
            project.scratch.write("printed.txt", "");
        }
        let mut before = Vec::new();
        for (run, starts) in [(0, vec!["fails_u", "loose_u", "u"]), (1, vec!["fails_u", "loose_u"])]
            .into_iter()
            .chain([(2, vec!["fails_u", "loose_u"])])
        {
            let ran = project.engine(&[]);
            let (said, errors) = (String::from_utf8_lossy(&ran.stdout), String::from_utf8_lossy(&ran.stderr));
            let what = format!("the load holds {does_hold}, run {run}: {said} {errors}");
            assert_eq!(errors.contains("nothing that rests on it is kept"), !does_hold, "{what}");
            let log = project.scratch.read("state/ran.log");
            let all: Vec<String> = log.lines().map(str::to_owned).collect();
            let mut started = all[before.len()..].to_vec();
            started.sort_unstable();
            assert_eq!(started, starts, "{what}");
            before = all;
            let of = |word: &str, unit: &str| {
                let is_of = |line: &&str| line.starts_with(word) && line.contains(&format!(" {unit}: "));
                said.lines().find(is_of).unwrap_or_default().to_owned()
            };
            // The end that is told is that of the one start.
            let why = if run == 0 { "it has no record" } else { gap };
            assert!(of("ran", "loose_u").contains(why), "{what}");
            assert!(!of("failed", "fails_u").is_empty(), "{what}");
            assert_eq!(starts_later(&errors, "loose_u"), !does_hold, "{what}");
            assert!(does_hold || errors.contains(&format!("loose_u: {gap}, and nothing starts twice")), "{what}");
            assert!(!starts_later(&errors, "u") && !starts_later(&errors, "fails_u"), "{what}");
        }
    }
}

/// A unit that makes another thing at each start, which the load reads, starts once for each edit, and the unit behind it has
/// what fits at the end of that same run: no run gives the old value as a success, and each comes to an end.
#[test]
fn a_unit_that_makes_another_thing_each_time_starts_once_for_each_edit() {
    let project = Project::new(&[("u", "p"), ("count_u", "c")]);
    for run in 1..=3 {
        let ran = project.run();
        let has = (project.scratch.read("given/u.txt"), project.scratch.read("out/u.txt"));
        assert_eq!(has, (run.to_string(), format!("p{run}in")), "{}", ran.errors);
        let after = project.run();
        assert!(after.units.values().all(|how| how.starts_with("kept")), "{:?} {}", after.units, after.errors);
        project.scratch.write("in/count_u.txt", &format!("edit {run}"));
    }
}
