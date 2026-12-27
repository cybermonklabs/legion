//! Names and contents of every kind, and a store that lost its objects. Each test has a control: the same check on a way
//! that is wrong, which it catches.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Answer, Asked, Given, Question, Why};
use incremental::world::World;
use std::ffi::OsStr;
use std::fs;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

type Make = fn(&Path);

fn at(dir: &Path, name: &[u8]) -> PathBuf {
    dir.join(OsStr::from_bytes(name))
}

/// Directories that differ, each from each, in what `dir` or `tree` has to show.
fn states() -> Vec<(&'static str, Make)> {
    let put = |dir: &Path, name: &[u8], text: &str| fs::write(at(dir, name), text).unwrap();
    let _ = put;
    fn file(dir: &Path, name: &[u8], text: &str) {
        fs::write(at(dir, name), text).unwrap();
    }
    vec![
        ("empty", |_| {}),
        ("a", |d| file(d, b"a", "")),
        ("a and b", |d| (file(d, b"a", ""), file(d, b"b", "")).0),
        ("a newline b", |d| file(d, b"a\nb", "")),
        ("a newline file newline b", |d| file(d, b"a\nfile\nb", "")),
        ("ab", |d| file(d, b"ab", "")),
        ("a space", |d| file(d, b"a ", "")),
        ("byte ff", |d| file(d, b"\xff", "")),
        ("byte fe", |d| file(d, b"\xfe", "")),
        ("the replacement character", |d| file(d, "\u{fffd}".as_bytes(), "")),
        ("a composed letter", |d| file(d, "\u{e9}".as_bytes(), "")),
        ("a letter in two parts", |d| file(d, "e\u{301}".as_bytes(), "")),
        ("a directory a", |d| fs::create_dir(at(d, b"a")).unwrap()),
        ("a link a", |d| symlink("x", at(d, b"a")).unwrap()),
    ]
}

/// Those that differ only below or inside, which `tree` has to show and `dir` does not.
fn deeper() -> Vec<(&'static str, Make)> {
    fn file(dir: &Path, name: &str, text: &str) {
        fs::create_dir_all(dir.join(name).parent().unwrap()).unwrap();
        fs::write(dir.join(name), text).unwrap();
    }
    vec![
        ("text", |d| file(d, "a", "text")),
        ("a file that says link x", |d| file(d, "a", "link x")),
        ("a link to a newline", |d| symlink("x\n", d.join("a")).unwrap()),
        ("a link to byte ff", |d| symlink(OsStr::from_bytes(b"\xff"), d.join("a")).unwrap()),
        ("a link to byte fe", |d| symlink(OsStr::from_bytes(b"\xfe"), d.join("a")).unwrap()),
        ("a program", |d| {
            file(d, "a", "text");
            fs::set_permissions(d.join("a"), fs::Permissions::from_mode(0o755)).unwrap();
        }),
        ("a/b", |d| file(d, "a/b", "")),
        ("a/ and an empty directory in it", |d| fs::create_dir_all(d.join("a/b")).unwrap()),
        ("a/b/c", |d| file(d, "a/b/c", "")),
        ("a/c", |d| file(d, "a/c", "")),
        ("a/b with text", |d| file(d, "a/b", "1")),
    ]
}

/// The pairs of states between which this answer sees no difference.
fn equal(states: &[(&str, Make)], answer: impl Fn(&Scratch) -> String) -> Vec<String> {
    let mut seen: Vec<(&str, String)> = Vec::new();
    let mut equal = Vec::new();
    for (name, make) in states {
        let scratch = Scratch::new();
        fs::create_dir(scratch.path("d")).unwrap();
        make(&scratch.path("d"));
        let found = answer(&scratch);
        equal.extend(seen.iter().filter(|(_, other)| *other == found).map(|(other, _)| format!("{other} = {name}")));
        seen.push((name, found));
    }
    equal
}

fn asks(question: Question) -> impl Fn(&Scratch) -> String {
    move |scratch| match World::new(scratch.path("")).answer(&question) {
        Some(Answer::Found(text)) => text,
        other => panic!("{other:?}"),
    }
}

#[test]
fn each_name_and_each_kind_changes_the_answers_about_a_directory() {
    let none: [String; 0] = [];
    let all: Vec<(&str, Make)> = states().into_iter().chain(deeper()).collect();
    assert_eq!(equal(&states(), asks(Question::Dir("d".to_owned()))), none);
    assert_eq!(equal(&states(), asks(Question::DirWithout("d".to_owned(), vec!["other".to_owned()]))), none);
    assert_eq!(equal(&all, asks(Question::Tree("d".to_owned()))), none);
    // The control: names as text, one on a line.
    let lossy = |scratch: &Scratch| {
        let names = fs::read_dir(scratch.path("d")).unwrap().map(|entry| entry.unwrap().file_name());
        let mut names: Vec<String> = names.map(|name| name.to_string_lossy().into_owned()).collect();
        names.sort();
        names.join("\n")
    };
    let missed = equal(&states(), lossy);
    assert!(missed.iter().any(|pair| pair == "a and b = a newline b"), "{missed:?}");
    assert!(missed.iter().any(|pair| pair == "byte ff = byte fe"), "{missed:?}");
}

/// Each state is an output, is lost, and comes back as it was.
#[test]
fn each_name_and_each_kind_comes_back_when_an_output_is_restored() {
    let none: [String; 0] = [];
    fn list(dir: &Path) -> String {
        let mut all = String::new();
        let mut entries: Vec<_> = fs::read_dir(dir).unwrap().map(|entry| entry.unwrap().path()).collect();
        entries.sort();
        for path in entries {
            let there = fs::symlink_metadata(&path).unwrap();
            let below = if there.is_dir() { list(&path) } else { String::new() };
            let text = if there.is_file() { fs::read(&path).unwrap() } else { Vec::new() };
            let runs = there.is_file() && there.permissions().mode() & 0o111 != 0;
            let to = fs::read_link(&path);
            all += &format!("({:?} {runs} {to:?} {text:?} {below})", path.file_name().unwrap());
        }
        all
    }
    let mut lost = Vec::new();
    for (name, make) in states().into_iter().chain(deeper()) {
        let scratch = Scratch::new();
        let run = |unit: &str| {
            fs::create_dir(scratch.path("d")).unwrap();
            make(&scratch.path("d"));
            with_path(done(unit, Vec::new()), "all", "d")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        scratch.drive(&mut plugin);
        let before = list(&scratch.path("d"));
        fs::remove_dir_all(scratch.path("d")).unwrap();
        let ends = scratch.drive(&mut plugin);
        if ends["u"] != RESTORED || list(&scratch.path("d")) != before {
            lost.push(format!("{name}: {:?}", ends["u"]));
        }
    }
    assert_eq!(lost, none);
}

#[test]
fn names_of_units_outputs_and_paths_are_any_text() {
    let scratch = Scratch::new();
    let names =
        ["", " ", "a\nb", "a\nkept      c: x", "\"", "\\", "-", "--jobs", "ü", "\u{0}", "../a", &"x".repeat(5000)];
    let path = |name: &str| format!("out\n {}/o \"ut", names.iter().position(|one| *one == name).unwrap());
    scratch.write("in\nput", "1");
    let run = |name: &str| {
        scratch.write(&path(name), &scratch.read("in\nput"));
        with_path(done(name, vec![Asked::Alone(file("in\nput"))]), name, &path(name))
    };
    let answer = |_: Option<&str>, asked: &Question| -> Given { yes(asked) };
    let mut plugin = Closures::new(names.iter().map(|name| unit(name)).collect(), answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in\nput", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| ran_for(end, &file("in\nput"))), "{ends:?}");
    scratch.write("in\nput", "1");
    assert!(scratch.drive(&mut plugin).values().all(|end| *end == RESTORED));
    assert!(names.iter().all(|name| scratch.read(&path(name)) == "1"));
}

/// A name that is not UTF-8 cannot be said in a question, so an honest plug-in asks for its directory.
#[test]
fn a_file_whose_name_is_no_text_is_seen_through_its_directory() {
    let scratch = Scratch::new();
    scratch.write("d/x", "");
    let odd = at(&scratch.path("d"), b"\xff");
    fs::write(&odd, "1").unwrap();
    let tree = Question::Tree("d".to_owned());
    let run = |name: &str| done(name, vec![Asked::Alone(tree.clone())]);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fs::write(&odd, "2").unwrap();
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &tree));
    fs::rename(&odd, at(&scratch.path("d"), b"\xfe")).unwrap();
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &tree));
}

/// A plug-in that says nothing: the engine waits, which the README does not say. This is what is so, not a wish.
#[test]
fn an_engine_waits_for_a_plugin_that_never_answers() {
    let scratch = Scratch::new();
    let mut engine = Command::new(env!("CARGO_BIN_EXE_incremental-engine"))
        .args(["run", "--store", scratch.store_dir().to_str().unwrap(), "--root", scratch.path("").to_str().unwrap()])
        .args(["--", "sleep", "3"])
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    let start = Instant::now();
    std::thread::sleep(Duration::from_millis(1500));
    assert!(engine.try_wait().unwrap().is_none(), "it still waits");
    let output = engine.wait_with_output().unwrap();
    assert!(start.elapsed() > Duration::from_millis(2500) && output.status.code() == Some(2), "{output:?}");
}

#[test]
fn a_store_that_has_no_objects_any_more_runs_what_it_cannot_restore() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out", "made");
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fs::remove_dir_all(scratch.store_dir().join("objects")).unwrap();
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "its output is in its place");
    fs::remove_file(scratch.path("out")).unwrap();
    let ends = drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap();
    assert_eq!(ends["u"], End::Ran(Why::OutputLost("text".to_owned()), None));
}
