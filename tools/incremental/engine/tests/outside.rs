//! A program that a plug-in names outside: nobody records what it does, each record says so, and it is there no longer than the run.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::{Scratch, engine_program};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::os::unix::process::CommandExt;
use std::path::Path;
use std::process::{Command, Output, Stdio};
use std::time::{Duration, Instant};

const WATCHED: [&str; 3] = ["--watch", "--accept", "plug-in"];
const OUTSIDE: &str = "was to do a part of the work where nobody records it, and was not started: ";

struct Project {
    scratch: Scratch,
    options: Vec<&'static str>,
}

/// How each unit ended, such as `ran`, how many the program outside and the plug-in made ready, and what the engine wrote to its errors.
struct Said {
    ends: BTreeMap<String, String>,
    steps: Vec<String>,
    errors: String,
}

impl Project {
    /// Two units, and a program outside that is a copy of the plug-in.
    fn new(options: &[&'static str]) -> Self {
        let scratch = Scratch::new();
        scratch.write("a.in", "a one ");
        scratch.write("b.in", "b one ");
        scratch.write("hidden", "hidden one");
        fs::copy(env!("CARGO_BIN_EXE_outside-plugin"), scratch.path("step")).unwrap();
        Self { scratch, options: options.to_vec() }
    }

    fn engine(&self, command: &str, store: &Path, words: &[&str]) -> Output {
        self.command(command, store, words).output().unwrap()
    }

    fn command(&self, command: &str, store: &Path, words: &[&str]) -> Command {
        let mut engine = engine_program();
        engine.arg(command).arg("--store").arg(store).arg("--root").arg(self.scratch.path(""));
        engine.args(words).args(&self.options).args(["--", env!("CARGO_BIN_EXE_outside-plugin")]);
        engine.arg(self.scratch.path("step")).args(["a", "b"]).stdin(Stdio::null());
        engine
    }

    fn run(&self) -> Said {
        let _ = fs::remove_file(self.scratch.path("steps"));
        let ran = self.engine("run", &self.scratch.store_dir(), &[]);
        let errors = String::from_utf8(ran.stderr).unwrap();
        let lines = String::from_utf8(ran.stdout).unwrap();
        let end = |line: &str| {
            let (word, rest) = line.split_once(' ').unwrap();
            let unit = rest.trim_start().split_once(": ").unwrap().0;
            (unit.to_owned(), word.to_owned())
        };
        let ends: BTreeMap<_, _> = lines.lines().map(end).collect();
        assert_eq!(
            ran.status.success(),
            ends.values().all(|end| end != "failed") && ends.len() == 2,
            "{errors}{lines}"
        );
        let steps = fs::read_to_string(self.scratch.path("steps")).unwrap_or_default();
        let mut steps: Vec<String> = steps.lines().map(str::to_owned).collect();
        steps.sort();
        Said { ends, steps, errors }
    }

    /// What the newest record of this unit says.
    fn record(&self, unit: &str) -> String {
        let shown =
            engine_program().args(["show", "--store"]).arg(self.scratch.store_dir()).arg(unit).output().unwrap();
        assert!(shown.status.success(), "{}", String::from_utf8_lossy(&shown.stderr));
        String::from_utf8(shown.stdout).unwrap().lines().next().expect("a record").to_owned()
    }

    fn nothing_of_the_program_is_left(&self) {
        let pids = self.scratch.read("outside.pids");
        let left: Vec<&str> = pids.split(' ').filter(|pid| Path::new("/proc").join(pid).exists()).collect();
        assert_eq!(left, Vec::<&str>::new());
    }
}

fn ends(a: &str, b: &str) -> BTreeMap<String, String> {
    [("a", a), ("b", b)].map(|(unit, end)| (unit.to_owned(), end.to_owned())).into()
}

/// The word stands in each record, with the name of the program and not with its place or the path of its socket: these are others in the
/// next run, and nothing would be kept.
#[test]
fn each_record_says_which_program_nobody_watched() {
    let project = Project::new(&WATCHED);
    let first = project.run();
    assert_eq!(
        (first.ends, &first.steps[..]),
        (ends("ran", "ran"), &["outside a".to_owned(), "outside b".to_owned()][..])
    );
    assert!(first.errors.contains("the program outside says this to a person"), "{}", first.errors);
    assert!(!first.errors.contains(OUTSIDE), "{}", first.errors);
    project.nothing_of_the_program_is_left();
    for unit in ["a", "b"] {
        let record = project.record(unit);
        assert!(record.contains(r#""plug-in: what its program outside did (step)""#), "{record}");
        assert!(!record.contains("hidden"), "nobody saw that it read this: {record}");
        assert!(record.contains(&format!("made/{unit}")), "what it wrote is a file as any other one: {record}");
    }
    let again = project.run();
    assert_eq!((again.ends, again.steps.len()), (ends("kept", "kept"), 0));
    project.scratch.write("a.in", "a two ");
    let edited = project.run();
    assert_eq!((edited.ends, &edited.steps[..]), (ends("ran", "kept"), &["outside a".to_owned()][..]));
    // Somebody writes into what the program outside had made.
    project.scratch.write("made/b", "another");
    assert_eq!(project.run().ends, ends("kept", "ran"));
}

#[test]
fn a_plug_in_does_the_step_itself_where_its_program_was_not_started() {
    let with = Project::new(&WATCHED);
    let without = Project::new(&WATCHED);
    fs::set_permissions(without.scratch.path("step"), fs::Permissions::from_mode(0o644)).unwrap();
    let edits: [(&str, &str); 4] = [("a.in", "a one "), ("a.in", "a two "), ("b.in", "b two "), ("a.in", "a one ")];
    for (file, text) in edits {
        for project in [&with, &without] {
            project.scratch.write(file, text);
        }
        for _ in 0..2 {
            let (one, other) = (with.run(), without.run());
            assert_eq!(one.ends, other.ends, "{file} {text}");
            assert_eq!(
                one.steps,
                other.steps.iter().map(|step| step.replace("plug-in", "outside")).collect::<Vec<_>>()
            );
            assert!(!one.errors.contains(OUTSIDE), "{}", one.errors);
            let line = other.errors.lines().filter(|line| line.contains(OUTSIDE)).collect::<Vec<_>>();
            assert!(line.len() == 1 && line[0].contains("which takes longer"), "{}", other.errors);
            for unit in ["a", "b"] {
                let made = format!("made/{unit}");
                assert_eq!(with.scratch.read(&made), without.scratch.read(&made));
            }
        }
    }
    assert!(!without.record("a").contains("its program outside"), "no such program did anything");
}

/// Without the word all that the plug-in's own process used counts, and nobody would see what this program used.
#[test]
fn a_program_outside_starts_only_where_somebody_accepts_what_the_plug_in_does() {
    let project = Project::new(&["--watch"]);
    let ran = project.run();
    assert_eq!((ran.ends, &ran.steps[..]), (ends("ran", "ran"), &["plug-in a".to_owned(), "plug-in b".to_owned()][..]));
    assert!(ran.errors.contains(&format!("{OUTSIDE}this run does not say --accept plug-in")), "{}", ran.errors);
    // Where nobody records there is nothing to be outside of, and nobody needs to hear that.
    let project = Project::new(&[]);
    let ran = project.run();
    assert_eq!((ran.ends, &ran.steps[..]), (ends("ran", "ran"), &["plug-in a".to_owned(), "plug-in b".to_owned()][..]));
    assert!(!ran.errors.contains(OUTSIDE), "{}", ran.errors);
}

#[test]
fn another_program_outside_with_the_same_name_runs_what_rests_on_it() {
    let project = Project::new(&WATCHED);
    project.run();
    assert_eq!(project.run().ends, ends("kept", "kept"));
    let mut other = fs::read(project.scratch.path("step")).unwrap();
    other.push(b'\n');
    fs::write(project.scratch.path("step"), other).unwrap();
    assert_eq!(project.run().ends, ends("ran", "ran"));
    assert_eq!(project.run().ends, ends("kept", "kept"), "once");
}

#[test]
fn where_the_program_outside_ends_too_early_the_units_that_need_it_fail_and_nothing_of_it_counts() {
    let project = Project::new(&WATCHED);
    project.scratch.write("dies", "");
    let ran = project.run();
    assert_eq!((ran.ends, ran.steps.len()), (ends("failed", "failed"), 0));
    project.nothing_of_the_program_is_left();
    fs::remove_file(project.scratch.path("dies")).unwrap();
    assert_eq!(project.run().ends, ends("ran", "ran"));
    assert_eq!(project.scratch.read("made/a"), "A ONE HIDDEN ONE");
}

/// Starts a run, ends it with this signal while the program outside is in the middle of a step, and says which of that program and its child
/// still live ten seconds later. A signal of the keyboard goes to all processes of the terminal's group, `kill -9` to the engine alone.
fn left_after(signal: i32, goes_to_the_group: bool) -> Vec<i32> {
    let project = Project::new(&WATCHED);
    project.scratch.write("leaves", "");
    project.scratch.write("waits", "");
    let mut engine = project.command("run", &project.scratch.store_dir(), &[]);
    let mut engine = engine.process_group(0).stdout(Stdio::null()).stderr(Stdio::null()).spawn().unwrap();
    let until = |what: &str, is: &mut dyn FnMut() -> bool| {
        let begin = Instant::now();
        while !is() {
            assert!(begin.elapsed() < Duration::from_secs(60), "not within a minute: {what}");
            std::thread::sleep(Duration::from_millis(5));
        }
    };
    until("the program outside is in the middle of a step", &mut || project.scratch.path("waiting").exists());
    let pids = project.scratch.read("outside.pids");
    let mut pids: Vec<i32> = pids.split(' ').map(|pid| pid.parse().unwrap()).collect();
    assert_eq!(pids.len(), 2, "UNKNOWN: no child of the program outside");
    // One that has ended and that nobody has asked for yet is a `Z`.
    let lives = |pid: &i32| {
        let stat = fs::read_to_string(format!("/proc/{pid}/stat")).unwrap_or_default();
        stat.rsplit_once(") ").is_some_and(|(_, state)| !state.starts_with('Z'))
    };
    assert!(pids.iter().all(lives), "UNKNOWN: one ended before the engine did, so this shows nothing");
    let engine_pid = i32::try_from(engine.id()).unwrap();
    // SAFETY: `kill` takes two numbers, and the engine is a child of this process that nobody has waited for.
    assert_eq!(unsafe { libc::kill(if goes_to_the_group { -engine_pid } else { engine_pid }, signal) }, 0);
    assert!(!engine.wait().unwrap().success());
    let begin = Instant::now();
    while pids.iter().any(lives) && begin.elapsed() < Duration::from_secs(10) {
        std::thread::sleep(Duration::from_millis(5));
    }
    pids.retain(lives);
    for pid in &pids {
        // SAFETY: as above; it lived a moment ago, and this test started it.
        unsafe { libc::kill(*pid, libc::SIGKILL) };
    }
    pids
}

#[test]
fn a_program_outside_ends_with_all_that_it_started_where_the_engine_is_killed() {
    assert_eq!(left_after(libc::SIGKILL, false), Vec::<i32>::new());
}

#[test]
fn a_program_outside_ends_with_all_that_it_started_where_somebody_presses_ctrl_c() {
    assert_eq!(left_after(libc::SIGINT, true), Vec::<i32>::new());
}

/// The plug-in does not say that the step reads `hidden`. The program outside reads it unseen, so an edit of it changes nothing. In the check
/// the plug-in does the step, and the recorder sees it. The check has a store of its own, so each unit runs there.
#[test]
fn the_check_of_what_the_plug_in_read_starts_no_program_outside_and_so_finds_what_that_one_would_have_read() {
    let project = Project::new(&WATCHED);
    project.run();
    project.scratch.write("hidden", "hidden two");
    assert_eq!(project.run().ends, ends("kept", "kept"), "the fault: nobody says that it counts");
    let _ = fs::remove_file(project.scratch.path("steps"));
    let checked = project.engine("check", &project.scratch.store_dir().with_extension("check"), &["--beside", "20"]);
    let (found, errors) = (String::from_utf8(checked.stdout).unwrap(), String::from_utf8(checked.stderr).unwrap());
    let steps = project.scratch.read("steps");
    assert!(steps.lines().all(|step| step.starts_with("plug-in ")), "{steps}");
    assert!(!errors.contains(OUTSIDE), "{errors}");
    assert!(!checked.status.success() && found.contains(r#""file":"hidden""#), "{found}{errors}");
}
