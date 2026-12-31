//! `run --then-record`: the results come without the recorder, and the records are made behind the user.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::{Scratch, engine_program, program};
use serde_json::{Value, json};
use std::fs;
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::time::{Duration, Instant};

/// So long nothing here takes, and what waits longer has failed.
const LONG: Duration = Duration::from_secs(60);

fn until(what: &str, is_so: impl Fn() -> bool) {
    let began = Instant::now();
    while !is_so() {
        assert!(began.elapsed() < LONG, "never: {what}");
        std::thread::sleep(Duration::from_millis(10));
    }
}

/// Runs these units, and gives what the engine says of each and what it wrote to standard error.
fn run(scratch: &Scratch, options: &[&str], units: &[&str]) -> (Vec<String>, String) {
    let mut engine = engine_program();
    engine.args(["run", "--store"]).arg(scratch.store_dir()).arg("--root").arg(scratch.path("")).args(options);
    let ran = engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin")]).args(units).output().unwrap();
    let said = String::from_utf8(ran.stderr).unwrap();
    let lines = String::from_utf8(ran.stdout).unwrap().lines().map(str::to_owned).collect();
    assert_ne!(ran.status.code(), Some(2), "{said}");
    (lines, said)
}

/// The word that a run says of a unit, such as `kept`.
fn end_of(lines: &[String], unit: &str) -> String {
    let words = lines.iter().map(|line| line.split_whitespace().collect::<Vec<_>>());
    let word = words.filter(|words| words[1].trim_end_matches(':') == unit).map(|words| words[0].to_owned()).next();
    word.unwrap_or_else(|| panic!("nothing is said of {unit}: {lines:?}"))
}

/// The file that says which process records.
fn left(scratch: &Scratch) -> PathBuf {
    let mut all = fs::read_dir(scratch.store_dir().join("recordings")).unwrap().map(|entry| entry.unwrap().path());
    all.find(|path| path.extension().is_some_and(|kind| kind == "json")).expect("a recording")
}

fn is_there(number: &Value) -> bool {
    let stat = fs::read_to_string(format!("/proc/{number}/stat")).unwrap_or_default();
    stat.rsplit_once(')').is_some_and(|(_, rest)| !rest.starts_with(" Z"))
}

fn wait_for_the_recording(scratch: &Scratch) {
    let left: Value = serde_json::from_slice(&fs::read(left(scratch)).unwrap()).unwrap();
    until("the recording ends", || !is_there(&left["recorder"]["number"]));
}

#[test]
fn what_ran_without_the_recorder_is_kept_once_it_is_recorded_behind_the_user() {
    let scratch = Scratch::new();
    scratch.write("a.txt", "one");
    let units = ["one=read:a.txt", "two=read:b.txt"];
    let (lines, said) = run(&scratch, &["--then-record"], &units);
    assert_eq!([end_of(&lines, "one"), end_of(&lines, "two")], ["ran", "ran"], "{lines:?}");
    assert!(said.contains("2 results are not recorded yet"), "{said}");
    wait_for_the_recording(&scratch);
    let (lines, said) = run(&scratch, &["--then-record"], &units);
    assert_eq!([end_of(&lines, "one"), end_of(&lines, "two")], ["kept", "kept"], "{lines:?}");
    assert!(!said.contains("recorded"), "{said}");
    scratch.write("a.txt", "two");
    let (lines, said) = run(&scratch, &["--then-record"], &units);
    assert_eq!([end_of(&lines, "one"), end_of(&lines, "two")], ["ran", "kept"], "{lines:?}");
    assert!(said.contains("1 results are not recorded yet"), "{said}");
    wait_for_the_recording(&scratch);
}

/// The recording goes on behind all else that the machine does, and a unit can ask for that. Its record holds for the user all the same.
#[test]
fn a_unit_that_asks_how_far_behind_it_runs_is_recorded_as_a_run_of_the_user() {
    let scratch = Scratch::new();
    let units = ["asks=shell:nice > /dev/null", "quiet=shell:echo same > /dev/null"];
    let options = ["--then-record"];
    let ends = |lines: &[String]| ["asks", "quiet"].map(|unit| end_of(lines, unit));
    let (lines, _) = run(&scratch, &options, &units);
    assert_eq!(ends(&lines), ["ran", "ran"], "{lines:?}");
    wait_for_the_recording(&scratch);
    let (lines, said) = run(&scratch, &options, &units);
    assert_eq!(ends(&lines), ["kept", "kept"], "{lines:?}\n{said}");
}

/// The recorder would need ten minutes for this unit. Whoever comes next waits for none of that, and nothing of it goes on.
#[test]
fn the_next_command_ends_the_recording_and_all_that_it_started() {
    for next in ["run", "status"] {
        let scratch = Scratch::new();
        let number = scratch.store_dir().join("number");
        let line = format!("test -z \"$INCREMENTAL_MARK\" || {{ echo $$ > {}; exec sleep 600; }}", number.display());
        let slow = format!("slow=shell:{line}");
        run(&scratch, &["--then-record"], &[&slow]);
        until("the unit runs under the recorder", || {
            fs::read_to_string(&number).is_ok_and(|text| text.ends_with('\n'))
        });
        let sleeps = json!(fs::read_to_string(&number).unwrap().trim().parse::<u32>().unwrap());
        assert!(is_there(&sleeps));
        let began = Instant::now();
        let mut engine = engine_program();
        engine.args([next, "--store"]).arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        // What a script writes, with a slash at its end or without one, is the same project.
        assert!(scratch.path("").as_os_str().as_encoded_bytes().ends_with(b"/"));
        let ran = engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin"), &slow]).output().unwrap();
        let (took, said) = (began.elapsed(), String::from_utf8_lossy(&ran.stderr).into_owned());
        assert!(ran.status.success(), "{next}: {said}");
        assert!(took < LONG, "{next} took {took:?}");
        assert!(!is_there(&sleeps), "{next}: what the recording started goes on");
    }
}

/// What differs is said, and what failed first is not kept as good. The third unit shows that the recording was used at all.
#[test]
fn a_unit_that_ends_otherwise_under_the_recorder() {
    let scratch = Scratch::new();
    let units = [
        "good_first=fails:test -z \"$INCREMENTAL_MARK\"",
        "bad_first=fails:test -n \"$INCREMENTAL_MARK\"",
        "same=read:a",
    ];
    let ends = |lines: &[String]| ["good_first", "bad_first", "same"].map(|unit| end_of(lines, unit));
    let (lines, _) = run(&scratch, &["--then-record"], &units);
    assert_eq!(ends(&lines), ["ran", "failed", "ran"], "{lines:?}");
    for round in 0..2 {
        wait_for_the_recording(&scratch);
        let (lines, said) = run(&scratch, &["--then-record"], &units);
        assert_eq!(ends(&lines), ["ran", "failed", "kept"], "round {round}: {lines:?}\n{said}");
        assert!(said.contains("good_first: it had a result when it ran without the recorder, and failed"), "{said}");
        assert!(
            said.contains("bad_first: it failed without the recorder, and had a result as it was recorded"),
            "{said}"
        );
        assert!(!said.contains("same: "), "{said}");
    }
    wait_for_the_recording(&scratch);
}

/// The number of the recording can be that of another process by now.
#[test]
fn another_process_with_the_number_of_the_recording_is_left_alone() {
    let scratch = Scratch::new();
    run(&scratch, &["--then-record"], &["one=read:a"]);
    wait_for_the_recording(&scratch);
    let path: &Path = &left(&scratch);
    let mut said: Value = serde_json::from_slice(&fs::read(path).unwrap()).unwrap();
    let mut other = program("sleep").arg("600").spawn().unwrap();
    said["recorder"]["number"] = json!(other.id());
    fs::write(path, said.to_string()).unwrap();
    // As the first run, since a plug-in that gets other variables has other answers.
    let (lines, _) = run(&scratch, &["--then-record"], &["one=read:a"]);
    let goes_on = other.try_wait().unwrap().is_none();
    other.kill().unwrap();
    other.wait().unwrap();
    assert!(goes_on, "the other process was ended");
    assert_eq!(end_of(&lines, "one"), "kept");
}

/// Who asks for a run although a result holds, and sees it fail, is told what becomes of that result.
#[test]
fn a_result_that_a_run_without_the_recorder_contradicts() {
    let scratch = Scratch::new();
    let units = ["unsteady=fails:test -n \"$INCREMENTAL_MARK\"", "steady=read:a"];
    // With the recorder the plug-in gets no other variable than these, so the runs beside it get no other either.
    let same = ["--accept", "plug-in", "--give", "HOME", "--give", "LANG"];
    let again = |option: &[&str]| run(&scratch, &[&same, option].concat(), &units);
    let ends = |lines: &[String]| ["unsteady", "steady"].map(|unit| end_of(lines, unit));
    let (lines, said) = again(&["--watch"]);
    assert_eq!(ends(&lines), ["ran", "ran"], "{lines:?}\n{said}");
    let (lines, said) = again(&[]);
    assert_eq!(ends(&lines), ["kept", "kept"], "{lines:?}\n{said}");
    let (lines, said) = again(&["--force"]);
    assert_eq!(ends(&lines), ["failed", "ran"], "{lines:?}\n{said}");
    let what = "unsteady: it failed with nothing changed since a run that gave a result. That result is not used again";
    assert_eq!(said.matches("is not used again").count(), 1, "{said}");
    assert!(said.contains(what), "{said}");
    let (lines, said) = again(&[]);
    assert_eq!(ends(&lines), ["failed", "kept"], "{lines:?}\n{said}");
}

/// A unit with a record that holds. Without the recorder it waits as long as the file `waits` is there, once it has written its number.
struct Waiting {
    scratch: Scratch,
    waits: PathBuf,
    number: PathBuf,
    unit: String,
}

impl Waiting {
    /// What these runs are given, as in the scene above.
    const SAME: [&str; 6] = ["--accept", "plug-in", "--give", "HOME", "--give", "LANG"];

    fn new() -> Self {
        let scratch = Scratch::new();
        let [waits, number] = ["waits", "number"].map(|name| scratch.store_dir().join(name));
        let waiting = format!("{{ echo $$ > {}; exec sleep 600; }}", number.display());
        let unit = format!("slow=fails:test -n \"$INCREMENTAL_MARK\" || ! test -e {} || {waiting}", waits.display());
        let one = Self { scratch, waits, number, unit };
        assert_eq!(one.run(&["--watch"]), "ran");
        assert_eq!(one.run(&[]), "kept");
        one
    }

    fn run(&self, options: &[&str]) -> String {
        let (lines, _) = run(&self.scratch, &[&Self::SAME, options].concat(), &[&self.unit]);
        end_of(&lines, "slow")
    }

    /// Runs it though it holds, in a group of processes of its own as a shell does, and gives the engine and the unit's process.
    fn starts_again(&self) -> (std::process::Child, i32) {
        fs::write(&self.waits, "").unwrap();
        let mut engine = engine_program();
        engine.args(["run", "--force", "--store"]).arg(self.scratch.store_dir());
        engine.arg("--root").arg(self.scratch.path("")).args(Self::SAME).stdout(Stdio::null()).stderr(Stdio::null());
        let engine =
            engine.args(["--", env!("CARGO_BIN_EXE_marked-plugin"), &self.unit]).process_group(0).spawn().unwrap();
        until("the unit runs", || fs::read_to_string(&self.number).is_ok_and(|text| text.ends_with('\n')));
        (engine, fs::read_to_string(&self.number).unwrap().trim().parse().unwrap())
    }
}

fn send(signal: i32, to: i32) {
    // SAFETY: a call with two numbers.
    assert_eq!(unsafe { libc::kill(to, signal) }, 0, "{}", std::io::Error::last_os_error());
}

/// Who ends a run by Ctrl-C has not seen the unit fail, so its earlier result stays.
#[test]
fn a_result_stays_where_the_user_ends_the_run_that_asks_for_it_again() {
    let one = Waiting::new();
    let (mut engine, unit) = one.starts_again();
    send(libc::SIGINT, -engine.id().cast_signed());
    assert!(!engine.wait().unwrap().success());
    until("the unit ends", || !is_there(&json!(unit)));
    fs::remove_file(&one.waits).unwrap();
    assert_eq!(one.run(&[]), "kept");
}

/// The unit alone was ended, by whom nobody knows. That is a failure, as each other end without a result.
#[test]
fn a_result_goes_where_something_ends_the_unit_that_is_asked_for_again() {
    let one = Waiting::new();
    let (mut engine, unit) = one.starts_again();
    send(libc::SIGKILL, unit);
    assert_eq!(engine.wait().unwrap().code(), Some(1));
    fs::remove_file(&one.waits).unwrap();
    assert_eq!(one.run(&[]), "ran");
}
