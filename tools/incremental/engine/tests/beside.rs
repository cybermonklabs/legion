//! What a unit could have used and did not (`beside`): it never decides, and a keep names what changed in it. These tests
//! drive the command, so that they build on a version of the engine without the word too, and fail there.
#![allow(missing_docs)]

use serde_json::{Value, json};
use std::fs;
use std::path::PathBuf;
use std::process::Command;
use std::sync::atomic::{AtomicUsize, Ordering};

/// A project of the plug-in `unused` of `tests/programs/plugin.rs`, with its store beside it.
struct Project(PathBuf);

impl Project {
    fn new(plan: &Value) -> Self {
        static NEXT: AtomicUsize = AtomicUsize::new(0);
        let name = format!("incremental-beside-{}-{}", std::process::id(), NEXT.fetch_add(1, Ordering::Relaxed));
        let project = Self(std::env::temp_dir().join(name));
        project.write("plan.json", &plan.to_string());
        project
    }

    fn write(&self, path: &str, text: &str) {
        let path = self.0.join("project").join(path);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, text).unwrap();
    }

    /// Runs a command of the engine with this plug-in, and gives what it printed and what it said beside that.
    fn engine(&self, command: &str, by: &[&str], plugin: &[&str]) -> (Vec<String>, String) {
        let mut engine = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
        engine.arg(command).arg("--store").arg(self.0.join("store")).arg("--root").arg(self.0.join("project"));
        for by in by {
            engine.args(["--by", by]);
        }
        let done = engine.arg("--").args(plugin).output().unwrap();
        let (said, told) = (String::from_utf8(done.stdout).unwrap(), String::from_utf8(done.stderr).unwrap());
        assert!(done.status.success(), "{said}\n{told}");
        (said.lines().map(str::to_owned).collect(), told)
    }

    fn unused(&self, command: &str, by: &[&str]) -> (Vec<String>, String) {
        let greeting = json!({"speaks": 3, "name": "unused", "version": "1"}).to_string();
        self.engine(command, by, &[env!("CARGO_BIN_EXE_test-plugin"), "unused", &greeting])
    }

    /// The questions that the plug-in was asked since the last call, each with who asked.
    fn asked(&self) -> Vec<Value> {
        let path = self.0.join("asked.log");
        let asked = fs::read_to_string(&path).unwrap_or_default();
        fs::write(&path, "").unwrap();
        asked.lines().map(|line| serde_json::from_str(line).unwrap()).collect()
    }

    /// The records of a unit, as `show` prints them.
    fn records(&self, unit: &str) -> Vec<Value> {
        let shown = Command::new(env!("CARGO_BIN_EXE_incremental-engine"))
            .arg("show")
            .arg("--store")
            .arg(self.0.join("store"))
            .arg(unit)
            .output()
            .unwrap();
        let shown = String::from_utf8(shown.stdout).unwrap();
        shown.lines().map(|line| serde_json::from_str(line).unwrap()).collect()
    }
}

impl Drop for Project {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

const VOUCHES: &str = "nothing that it used changed; the plug-in vouches that this is all";

fn kept(unit: &str) -> String {
    format!("kept      {unit}: {VOUCHES}")
}

fn code(name: &str) -> Value {
    json!({"own": ["code", name]})
}

/// Contract test 16: a unit whose question beside it changed, and each that it asked is as it was, is kept, and the change
/// is named with the commit of the run of its record. `status` says the same, and nothing runs for it.
#[test]
fn a_kept_unit_names_what_changed_beside_it_with_the_commit_of_its_run() {
    let project = Project::new(&json!({
        "units": [{"unit": "a"}, {"unit": "b"}],
        "runs": {
            "a": {"asked": ["f"], "beside": ["g", "h"], "complete": true},
            "b": {"asked": ["f"], "beside": ["h"], "complete": true},
        },
    }));
    for name in ["f", "g", "h"] {
        project.write(&format!("code/{name}"), &format!("{name} 1"));
    }
    let (first, _) = project.unused("run", &["commit=first"]);
    assert!(first.iter().all(|line| line.starts_with("ran ")), "{first:?}");
    project.write("code/g", "g 2");
    let changed = r#"beside    a: {"own":["code","g"]} was g 1, and is g 2; the run of its record (commit first) did not use it"#;
    let (second, told) = project.unused("run", &["commit=second"]);
    assert_eq!(second, [kept("a"), kept("b"), changed.to_owned()]);
    let count = "2 units were kept: 1 of them could have used something that changed and did not, 0 have a gap";
    assert!(told.contains(count), "{told}");
    let (now, told) = project.unused("status", &[]);
    assert_eq!(now, [format!("holds     a: {VOUCHES}"), format!("holds     b: {VOUCHES}"), changed.to_owned()]);
    assert!(told.contains(count), "{told}");
    // What the unit asked still decides: its new run has the new answer beside it, and names nothing.
    project.write("code/f", "f 2");
    let (third, _) = project.unused("run", &["commit=third"]);
    assert!(third.iter().all(|line| line.starts_with("ran ")), "{third:?}");
    let (fourth, _) = project.unused("run", &["commit=fourth"]);
    assert_eq!(fourth, [kept("a"), kept("b")]);
}

/// Contract test 16, the second half: a list that is not all is kept, and the gap is called unknown. Where the run gave no
/// commit, the report says so.
#[test]
fn a_list_that_is_not_all_says_that_its_gap_is_not_known() {
    let project = Project::new(&json!({
        "units": [{"unit": "cut"}, {"unit": "silent"}, {"unit": "whole"}],
        "runs": {
            "cut": {"asked": ["f"], "beside": ["g"], "complete": "the analysis stopped"},
            "silent": {"asked": ["f"], "beside": ["g"]},
            "whole": {"asked": ["f"], "beside": ["g"], "complete": true},
        },
    }));
    project.write("code/f", "f 1");
    project.write("code/g", "g 1");
    project.unused("run", &[]);
    let (second, told) = project.unused("run", &[]);
    let gap = "beside    cut: more that it could have used may have changed, and that gap is not known: the analysis stopped";
    let unsaid = "beside    silent: more that it could have used may have changed, and that gap is not known: nobody said \
                  that it is all";
    assert_eq!(second, [kept("cut"), kept("silent"), kept("whole"), gap.to_owned(), unsaid.to_owned()]);
    assert!(told.contains("3 units were kept: 0 of them could have used something that changed and did not, 2 have a gap"));
    project.write("code/g", "g 2");
    let (third, _) = project.unused("run", &[]);
    let g = r#"{"own":["code","g"]} was g 1, and is g 2; the run of its record (no commit was given) did not use it"#;
    assert!(third.contains(&format!("beside    whole: {g}")), "{third:?}");
    assert!(third.contains(&format!("beside    cut: {g}")) && third.contains(&gap.to_owned()), "{third:?}");
    assert_eq!(third[..3], [kept("cut"), kept("silent"), kept("whole")]);
}

/// The questions beside many units are looked up once for all of them, and once more for each asker where the answer
/// depends on who asks. The decision itself asks none of them.
#[test]
fn each_question_beside_is_looked_up_once_for_all_units() {
    for by_asker in [false, true] {
        let shared: Vec<String> = (0..20).map(|number| format!("s{number}")).collect();
        let asker = |number: usize| if number % 2 == 0 { "p" } else { "q" };
        let units = (0..30).map(|number| json!({"unit": format!("u{number}"), "asker": asker(number)}));
        let units: Vec<Value> = units.map(|unit| if by_asker { unit } else { json!({"unit": unit["unit"]}) }).collect();
        let runs = (0..30).map(|number| {
            let beside: Vec<String> = shared.iter().cloned().chain([format!("only{number}")]).collect();
            (format!("u{number}"), json!({"asked": ["f"], "beside": beside, "complete": true}))
        });
        let runs: serde_json::Map<String, Value> = runs.collect();
        let project = Project::new(&json!({"units": units, "runs": runs, "by_asker": by_asker}));
        for name in shared.iter().cloned().chain((0..30).map(|number| format!("only{number}"))).chain(["f".to_owned()]) {
            project.write(&format!("code/{name}"), &name);
        }
        project.unused("run", &[]);
        project.asked();
        let (second, _) = project.unused("run", &[]);
        assert!(second.iter().all(|line| line.starts_with("kept ")), "{second:?}");
        let asked = project.asked();
        let beside = asked.iter().filter(|one| one["question"] != code("f") && one["question"].get("own").is_some());
        let mut beside: Vec<(String, String)> =
            beside.map(|one| (one["asker"].to_string(), one["question"]["own"][1].to_string())).collect();
        let count = beside.len();
        beside.sort();
        beside.dedup();
        assert_eq!(count, beside.len(), "a question was asked twice: {asked:?}");
        // For all, and with `by_asker` once for each of the two askers: each shared one for both, each other for its own.
        let (shared_count, own_count) = if by_asker { (3, 2) } else { (1, 1) };
        assert_eq!(count, shared_count * shared.len() + own_count * 30, "{beside:?}");
    }
}

/// A question that the unit asked, in its own list, in parts or in a shared line, is left out of the list beside it, and so
/// is a second mention of one question. What it asked decides as before.
#[test]
fn a_question_that_the_unit_asked_is_not_beside_it() {
    let project = Project::new(&json!({
        "units": [{"unit": "a"}],
        "runs": {"a": {"asked": ["f"], "parts": ["p"], "shared": ["s"], "beside": ["f", "p", "s", "g", "g"], "complete": true}},
    }));
    for name in ["f", "p", "s", "g"] {
        project.write(&format!("code/{name}"), &format!("{name} 1"));
    }
    project.unused("run", &[]);
    let records = project.records("a");
    assert_eq!(records[0]["beside"], json!({"asked": [[code("g"), "g 1"]], "complete": true}), "{records:?}");
    for name in ["f", "p", "s"] {
        project.write(&format!("code/{name}"), &format!("{name} 2"));
        let (again, _) = project.unused("run", &[]);
        assert!(again[0].starts_with("ran       a: {\"own\":[\"code\""), "{name}: {again:?}");
        assert_eq!(again.len(), 1, "{again:?}");
    }
}

/// The record holds the list in the order of the file's table, each as the difference to the one before, whatever the order
/// in which the plug-in gave it, by facts or in full. It reads back as it was given.
#[test]
fn the_record_holds_the_list_as_sorted_differences() {
    let names = ["g0", "g1", "g2", "g3", "g4", "g5"];
    let last_first: Vec<&str> = names.iter().rev().copied().collect();
    for facts in [true, false] {
        let project = Project::new(&json!({
            "units": [{"unit": "a"}],
            "runs": {"a": {"asked": ["f"], "beside": last_first, "complete": true, "facts": facts}},
        }));
        for name in names.iter().chain(&["f"]) {
            project.write(&format!("code/{name}"), name);
        }
        project.unused("run", &[]);
        let files: Vec<PathBuf> = fs::read_dir(project.0.join("store/records")).unwrap().map(|one| one.unwrap().path()).collect();
        assert_eq!(files.len(), 1, "{files:?}");
        let bytes = fs::read(&files[0]).unwrap();
        // The last part of the file: its kind, one record, at place 0, complete, six notes, and then their differences.
        let tail = &bytes[bytes.len() - 11..];
        assert_eq!(tail[..5], [2, 1, 0, 0, 6], "{tail:?}");
        assert!(tail[6..].iter().all(|step| (1..0x80).contains(step)), "{tail:?}");
        let records = project.records("a");
        let mut asked: Vec<Value> = records[0]["beside"]["asked"].as_array().unwrap().clone();
        asked.sort_by_key(Value::to_string);
        let given: Vec<Value> = names.iter().map(|name| json!([code(name), name])).collect();
        assert_eq!(asked, given, "{records:?}");
        // And it is used: a kept unit names nothing.
        let (again, _) = project.unused("run", &[]);
        assert_eq!(again, [kept("a")]);
    }
}

/// A plug-in that leaves the list out sees what it saw, and is told once that it names nothing beside its records.
#[test]
fn a_plug_in_without_the_list_is_told_once_that_it_names_nothing_beside_its_records() {
    let project = Project::new(&json!({}));
    project.write("lines.txt", "one\ntwo\n");
    let toy = || project.engine("run", &[], &[env!("CARGO_BIN_EXE_toy-plugin")]);
    let (first, told) = toy();
    assert_eq!(first.len(), 3, "{first:?}");
    assert!(!told.contains("names nothing"), "nothing was kept: {told}");
    let (second, told) = toy();
    assert_eq!(second, [kept("count"), kept("first"), kept("upper")]);
    let nothing = "the plug-in names nothing beside its records";
    assert_eq!(told.matches(nothing).count(), 1, "{told}");
}
