//! What somebody else does while a build runs: writes into a file of a module, builds in the same place, or kills the build.
//! Each test names the script and the case with a real Lean that shows what its program stands in for (`programs/stand_in.rs`).
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

use std::fs;
use std::io::Write as _;
use std::os::unix::fs::symlink;
use std::process::{Child, Command, Output, Stdio};
use std::time::{Duration, Instant};

mod project;

use project::{Project, built, others};

/// Starts a build of it, with these variables beside the short list.
fn start(project: &Project, more: &[(&str, &str)]) -> Child {
    let mut command = Command::new(env!("CARGO_BIN_EXE_leanplug"));
    project.with(&mut command, &[], more).stdout(Stdio::piped()).stderr(Stdio::piped()).spawn().unwrap()
}

/// Each module that compiled since the build began, as often as it did.
fn compiled(project: &Project) -> Vec<String> {
    let log = fs::read_to_string(project.0.join("log")).unwrap_or_default();
    log.lines().filter_map(|line| Some(line.split_once(' ')?.0.to_owned())).collect()
}

/// How often this module compiled.
fn times(compiled: &[String], module: &str) -> usize {
    compiled.iter().filter(|name| *name == module).count()
}

/// What a build said on both of its outputs.
fn said(output: &Output) -> String {
    format!("{}{}", String::from_utf8_lossy(&output.stdout), String::from_utf8_lossy(&output.stderr))
}

/// How a build ended, each module that it compiled, and what it said.
fn ended(project: &Project, build: Child) -> (Option<i32>, Vec<String>, String) {
    let output = build.wait_with_output().unwrap();
    (output.status.code(), compiled(project), said(&output))
}

/// Builds it to its end.
fn build(project: &Project) -> (Option<i32>, Vec<String>, String) {
    ended(project, start(project, &[]))
}

/// Builds it, which has to end well and leave what a build from nothing of the same sources leaves. Then nothing compiles.
fn is_as_from_nothing(project: &Project, fresh: &Project, what: &str) {
    let (code, _, said) = build(project);
    assert_eq!(code, Some(0), "{what}: {said}");
    assert_eq!(build(fresh).0, Some(0), "{what}: a build from nothing");
    assert_eq!(others(&built(project), &built(fresh)), [""; 0], "{what}: as from nothing");
    assert_eq!(build(project).1, [""; 0], "{what}: nothing changed");
}

/// Waits until this is so, for 20 s at most.
fn until(what: &str, is_so: impl Fn() -> bool) {
    let end = Instant::now() + Duration::from_secs(20);
    while !is_so() {
        assert!(Instant::now() < end, "it never comes to this: {what}");
        std::thread::sleep(Duration::from_millis(1));
    }
}

/// Another project with the sources of this one, and no build yet.
fn fresh(project: &Project, name: &str) -> Project {
    let fresh = Project::new(name, "", 2);
    for module in ["Fast", "Use.M0", "Use.M1"] {
        fs::copy(project.source(module), fresh.source(module)).unwrap();
    }
    fresh
}

/// Somebody writes into the `.olean` of an import, in place and with as many bytes, while a module that was handed it compiles.
/// The module compiles once more in that build, which ends well. The next build leaves what a build from nothing leaves, and
/// the one after it compiles nothing.
///
/// Real: `test/import_writes.py`, case `open-cp`.
#[test]
fn a_module_compiles_once_more_where_somebody_wrote_into_an_import_while_it_compiled() {
    let project = Project::new("open-cp", "-- one\n", 2);
    assert_eq!(build(&project).0, Some(0), "all of them compile from nothing");
    let gate = project.0.join("gate");
    project.write("Use.M1", &format!("import Fast\nimport Use.M0\n-- waits until {} has go\n", gate.display()));
    let run = start(&project, &[]);
    until("Use.M1 compiles", || compiled(&project).contains(&"Use.M1".to_owned()));
    let olean = project.0.join("root/.lake/build/lib/lean/Use/M0.olean");
    let mut bytes = fs::read(&olean).unwrap();
    bytes[0] = 1;
    fs::OpenOptions::new().write(true).open(&olean).unwrap().write_all(&bytes).unwrap();
    fs::write(&gate, "go").unwrap();
    let (code, compiled, said) = ended(&project, run);
    assert_eq!(code, Some(0), "{said}");
    assert_eq!(times(&compiled, "Use.M1"), 2, "it compiles once more: {compiled:?} {said}");
    is_as_from_nothing(&project, &fresh(&project, "open-cp-fresh"), "the next build");
}

/// Somebody writes into the new `.olean` of a module right after its `lean` ended, before this program read it. The module
/// compiles once more in that build, which ends well and leaves what a build from nothing leaves. Where that comes at each
/// compile, the build fails the module, names its `.olean`, and compiles nothing that imports it.
///
/// Real: `test/import_writes.py`, cases `ended-cp` and `ended-each`: `lean` puts the SHA-256 of each file as it wrote it into
/// its contribution record.
#[test]
fn a_module_compiles_once_more_where_somebody_wrote_into_its_new_olean_after_its_lean_ended() {
    let project = Project::new("ended", "-- one\n", 2);
    assert_eq!(build(&project).0, Some(0), "all of them compile from nothing");
    let count = project.0.join("count");
    fs::write(&count, "1").unwrap();
    let text = format!("import Fast\n-- writes into its olean while {} counts\n", count.display());
    project.write("Use.M0", &text);
    let (code, compiled, said) = build(&project);
    assert_eq!(code, Some(0), "{said}");
    assert_eq!(times(&compiled, "Use.M0"), 2, "it compiles once more: {compiled:?} {said}");
    let fresh = fresh(&project, "ended-fresh");
    assert_eq!(build(&fresh).0, Some(0), "a build from nothing");
    assert_eq!(others(&built(&project), &built(&fresh)), [""; 0], "as from nothing");
    assert_eq!(build(&project).1, [""; 0], "nothing changed");
    fs::write(&count, "100").unwrap();
    project.write("Use.M0", &format!("{text}-- two\n"));
    project.write("Use.M1", "import Fast\nimport Use.M0\n-- two\n");
    let (code, compiled, said) = build(&project);
    assert_ne!(code, Some(0), "{said}");
    assert!(said.contains("Use/M0.olean"), "it names the file: {said}");
    assert!(!compiled.contains(&"Use.M1".to_owned()), "nothing that imports it compiles: {compiled:?}");
}

/// A second build in the same checkout while the first compiles. It ends at once with 2, says that another engine works there,
/// and compiles nothing. The first ends well, and then the checkout holds what a build from nothing leaves.
///
/// Real: `test/at_once.py`, case `same-checkout`, which lets the second build wait for the first as well.
#[test]
fn a_second_build_in_the_same_place_ends_at_once_and_says_why() {
    let project = Project::new("same-checkout", "-- one\n", 2);
    assert_eq!(build(&project).0, Some(0), "all of them compile from nothing");
    let gate = project.0.join("gate");
    project.write("Use.M0", &format!("import Fast\n-- waits until {} has go\n", gate.display()));
    let first = start(&project, &[]);
    until("Use.M0 compiles", || compiled(&project).contains(&"Use.M0".to_owned()));
    let mut second = start(&project, &[]);
    let end = Instant::now() + Duration::from_secs(3);
    while second.try_wait().unwrap().is_none() && Instant::now() < end {
        std::thread::sleep(Duration::from_millis(1));
    }
    let is_at_once = second.try_wait().unwrap().is_some();
    let compiled_then = compiled(&project);
    fs::write(&gate, "go").unwrap();
    let second = second.wait_with_output().unwrap();
    assert!(is_at_once, "the second ends while the first still compiles: {}", said(&second));
    assert_eq!(second.status.code(), Some(2), "{}", said(&second));
    assert!(said(&second).contains("another engine works in"), "{}", said(&second));
    assert_eq!(compiled_then, [""; 0], "the second compiles nothing");
    let (code, _, said) = ended(&project, first);
    assert_eq!(code, Some(0), "the first: {said}");
    is_as_from_nothing(&project, &fresh(&project, "same-checkout-fresh"), "after both");
}

/// Two checkouts with one store build the same sources at once, and the first is killed once the first new file of a module is
/// in its place, while it holds the locks of its checkout. The second ends well. The first builds again, ends well, and holds
/// what a build from nothing leaves; so does a third checkout that takes all from the store.
///
/// Real: `test/at_once.py`, case `killed-placing`.
#[test]
fn a_build_that_is_killed_while_it_holds_a_lock_leaves_nothing_in_the_way() {
    let (one, two) = (Project::new("killed-one", "-- one\n", 2), Project::new("killed-two", "-- one\n", 2));
    assert_eq!(build(&one).0, Some(0), "one is built");
    symlink(one.0.join("store"), two.0.join("store")).unwrap();
    assert_eq!(build(&two).0, Some(0), "two is built");
    for each in [&one, &two] {
        each.write("Use.M0", "import Fast\n-- two\n");
    }
    let (holds, place) = (one.0.join("holds"), "one file is in place");
    fs::create_dir(&holds).unwrap();
    fs::write(holds.join(format!("{place}.hold")), "").unwrap();
    let mut first = start(&one, &[("LEANPLUG_HOLDS", holds.to_str().unwrap())]);
    until(place, || holds.join(format!("{place}.reached")).exists());
    let second = start(&two, &[]);
    first.kill().unwrap();
    first.wait().unwrap();
    fs::remove_file(holds.join(format!("{place}.hold"))).unwrap();
    let (code, _, said) = ended(&two, second);
    assert_eq!(code, Some(0), "the build of two: {said}");
    let fresh = fresh(&one, "killed-fresh");
    assert_eq!(build(&fresh).0, Some(0), "a build from nothing");
    assert_eq!(others(&built(&two), &built(&fresh)), [""; 0], "two as from nothing");
    let (code, _, said) = build(&one);
    assert_eq!(code, Some(0), "the build of one after the kill: {said}");
    assert_eq!(others(&built(&one), &built(&fresh)), [""; 0], "one as from nothing");
    for each in [&one, &two] {
        assert_eq!(build(each).1, [""; 0], "nothing changed");
    }
    let three = Project::new("killed-three", "-- one\n", 2);
    three.write("Use.M0", "import Fast\n-- two\n");
    symlink(one.0.join("store"), three.0.join("store")).unwrap();
    let (code, compiled, said) = build(&three);
    assert_eq!(code, Some(0), "a third checkout with the store: {said}");
    assert_eq!(compiled, [""; 0], "it takes all from the store");
    assert_eq!(others(&built(&three), &built(&fresh)), [""; 0], "three as from nothing");
}
