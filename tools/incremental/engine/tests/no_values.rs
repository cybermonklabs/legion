//! A store and the lines for a reader hold no value of a variable or an argument, and no text of a run that failed.
#![allow(missing_docs)]

mod common;

use common::{Closures, Scratch, done, engine_program, file, layer, own, program, program_at, test_named, unit, yes};
use incremental::drive::{End, drive, status};
use incremental::engine::Engine;
use incremental::hidden::Key;
use incremental::message::{Answer, Asked, Ended, Full, Given, Output, Question, Seen, Used, Why};
use incremental::say::because;
use incremental::store::{Maker, Store, key_for_look, key_in, moment_in};
use incremental::world::World;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::SystemTime;

/// A value that nothing else holds. The engine once showed the first twelve characters of a long one, so those count too.
const VALUE: &str = "q7Zk9XwPb2Lm-and-the-rest-of-a-password";

fn holds_value(bytes: &[u8]) -> bool {
    bytes.windows(12).any(|part| part == &VALUE.as_bytes()[..12])
}

/// The files below this directory that hold the value.
fn files_with_value(dir: &Path) -> Vec<PathBuf> {
    files_that(dir, holds_value)
}

/// The files below this directory whose bytes are so.
fn files_that(dir: &Path, holds: impl Fn(&[u8]) -> bool) -> Vec<PathBuf> {
    let mut found = Vec::new();
    let mut count = 0;
    let mut dirs = vec![dir.to_owned()];
    while let Some(dir) = dirs.pop() {
        for entry in fs::read_dir(dir).unwrap() {
            let path = entry.unwrap().path();
            if path.is_dir() {
                dirs.push(path);
            } else {
                count += 1;
                found.extend(holds(&fs::read(&path).unwrap()).then_some(path));
            }
        }
    }
    assert!(count > 2, "only {count} files were read");
    found
}

fn variable(name: &str) -> Question {
    Question::Variable(name.to_owned())
}

fn reason(end: &End) -> String {
    match end {
        End::Ran(why, _) | End::Failed(why, _) => because(why),
        end => panic!("{end:?}"),
    }
}

#[test]
fn no_value_that_a_plug_in_tells_and_no_text_of_a_failure_goes_into_the_store() {
    let scratch = Scratch::new();
    let value = || Answer::Found(VALUE.to_owned());
    let run = |name: &str| {
        let mut ran = done(name, vec![Asked::Got(variable("NOT_SET_HERE"), value())]);
        ran.asked.push(Asked::Said(variable("NOR_THIS_ONE"), value(), VALUE.to_owned()));
        ran.asked.push(Asked::Said(own("param", "p"), Answer::Found("digest".to_owned()), VALUE.to_owned()));
        if name == "bad" {
            (ran.ended, ran.word) = (Ended::Failed, Some(format!("the password {VALUE} is wrong")));
        }
        ran
    };
    // What it says for a reader beside an answer that the engine keeps.
    let answer = |_: Option<&str>, asked: &Question| match (asked, layer("digest", &[file("in")])) {
        (Question::Own(..), Given::Full(full)) => Given::Full(Full { text: Some(VALUE.to_owned()), ..full }),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("bad"), unit("good")], answer, run);
    plugin.shared = vec![Asked::Got(variable("SHARED"), value())];
    for _ in 0..2 {
        let ends = scratch.drive(&mut plugin);
        assert!(
            matches!(&ends["bad"], End::Failed(_, word) if word.contains(VALUE)),
            "the host still hears it: {ends:?}"
        );
        assert!(matches!(ends["good"], End::Ran(..)), "{ends:?}");
        assert!(ends.values().all(|end| !holds_value(reason(end).as_bytes())), "{ends:?}");
        assert_eq!(files_with_value(&scratch.store_dir()), [""; 0].map(PathBuf::from));
        assert_eq!(fs::read_dir(scratch.store_dir().join("layers")).unwrap().count(), 1);
    }
    let again = scratch.drive(&mut plugin);
    assert_eq!(reason(&again["good"]), r#"{"variable":"NOT_SET_HERE"} is no longer set"#);
    // The search finds a value that may be there, since a unit made it.
    let run = |name: &str| {
        scratch.write("out", VALUE);
        let mut ran = done(name, Vec::new());
        ran.outputs.insert("out".to_owned(), Output::Path("out".into()));
        ran.outputs.insert("text".to_owned(), Output::Text(VALUE.to_owned()));
        ran
    };
    scratch.drive(&mut Closures::new(vec![unit("made")], |_, asked| yes(asked), run));
    let found = files_with_value(&scratch.store_dir());
    let is_in = |part: &str| found.iter().any(|path| path.starts_with(scratch.store_dir().join(part)));
    assert!(is_in("objects") && is_in("records"), "{found:?}");
}

/// What a unit sees in part goes into the lists of the store and to the plug-in that compares two answers, and why it runs is
/// said in other words than for a question that it used whole.
#[test]
fn no_value_that_a_unit_sees_in_part_goes_into_the_store_or_to_a_reader() {
    // Cargo sets it for each test. Another unit sees this one, whose value the engine finds itself.
    let (found_here, its_value) = ("CARGO_MANIFEST_DIR", env!("CARGO_MANIFEST_DIR"));
    let others = [2, 3].map(|number| format!("{VALUE}{number}"));
    // An answer of the plug-in to its own question is in the store as it is. With that one the search finds the value.
    for (of, is_hidden) in [(variable("NOT_SET_HERE"), true), (own("k", "v"), false)] {
        let scratch = Scratch::new();
        let mut said = Vec::new();
        for value in [VALUE, &others[0], &others[1]] {
            let (mut given, mut looks) = (unit("given"), unit("looks"));
            given.sees = Some(vec![Seen::Asked(Question::View("all".to_owned()))]);
            given.views.insert("all".to_owned(), vec![Seen::Got(of.clone(), Answer::Found(value.to_owned()))]);
            looks.sees = Some(vec![Seen::Asked(variable(found_here))]);
            let run = |name: &str| {
                let mut ran = done(name, Vec::new());
                ran.used = Some(Used { keys: vec![(vec![1], vec![2])], list: false });
                ran
            };
            let mut plugin = Closures::new(vec![given, looks], |_, asked| yes(asked), run);
            plugin.differs = Box::new(|_| Some(vec![(vec![1], vec![2])]));
            let ends = scratch.drive(&mut plugin);
            assert!(!holds_value(reason(&ends["given"]).as_bytes()), "{ends:?}");
            assert_eq!(matches!(ends["looks"], End::Kept(_)), !said.is_empty(), "{ends:?}");
            said.push(reason(&ends["given"]));
            let compared = format!("{:?}", plugin.compared.borrow());
            assert_eq!(holds_value(compared.as_bytes()), !is_hidden && said.len() > 1, "{compared}");
        }
        let question = serde_json::to_string(&of).unwrap();
        let changed = format!("{question} changed, and gives something else under the key 1/2, which it used");
        assert_eq!(said, ["it has no record", &changed, &changed]);
        let found = files_with_value(&scratch.store_dir());
        let is_in = |start: &str| found.iter().any(|path| path.starts_with(scratch.store_dir().join(start)));
        let differs = fs::read_dir(scratch.store_dir()).unwrap().map(|entry| entry.unwrap().file_name());
        let differs = differs.map(|name| name.into_string().unwrap()).find(|name| name.starts_with("differs-"));
        let differs = differs.expect("the store has what the plug-in said of two answers");
        if is_hidden {
            assert_eq!(found, [""; 0].map(PathBuf::from));
        } else {
            assert!(is_in("views") && is_in(&differs), "{found:?}");
        }
        let has_its = |path: &PathBuf| {
            let bytes = fs::read(path).unwrap();
            bytes.windows(its_value.len()).any(|part| part == its_value.as_bytes())
        };
        let views = fs::read_dir(scratch.store_dir().join("views")).unwrap().map(|entry| entry.unwrap().path());
        let views: Vec<PathBuf> = views.collect();
        assert!(!views.is_empty() && !views.iter().any(has_its), "{views:?}");
    }
}

/// With the program, which finds the variables itself or hears of them from the recorder.
#[test]
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
fn no_value_that_the_engine_finds_goes_into_the_store_or_to_a_reader() {
    let scratch = Scratch::new();
    let run = |value: &str, units: &[&str]| {
        let mut engine = engine_program();
        engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        engine
            .args(["--watch", "--give", "DEMO_LEVEL", "--", program_at(env!("CARGO_BIN_EXE_marked-plugin"))])
            .args(units);
        let ran = engine.env("DEMO_LEVEL", value).output().unwrap();
        assert!(ran.status.success(), "{}", String::from_utf8_lossy(&ran.stderr));
        (String::from_utf8(ran.stdout).unwrap(), [ran.stderr, fs::read(scratch.path("used")).unwrap()].concat())
    };
    // It uses the variable and gives another thing. An argument has the value too.
    let argument = format!("used=shell:: {VALUE}; test -n \"$DEMO_LEVEL\" && echo yes > used");
    let used = "used=shell:test -n \"$DEMO_LEVEL\" && echo yes > used";
    let longer = format!("{VALUE}2");
    let mut said = String::new();
    for (value, unit) in [(VALUE, used), (&longer, used), (&longer, &argument), (VALUE, &argument)] {
        let (lines, rest) = run(value, &[unit]);
        assert!(!holds_value(lines.as_bytes()) && !holds_value(&rest), "{lines}");
        assert_eq!(files_with_value(&scratch.store_dir()), [""; 0].map(PathBuf::from));
        said.push_str(&lines);
    }
    assert!(said.contains(r#"{"variable":"DEMO_LEVEL"} changed"#), "{said}");
    assert!(said.contains(r#"{"arguments":null} changed"#), "{said}");
    // The unit whose result is the value shows that the plug-in has it, and that the search finds it.
    run(VALUE, &[used, "level=variable:DEMO_LEVEL"]);
    assert_ne!(files_with_value(&scratch.store_dir()), [""; 0].map(PathBuf::from));
}

#[test]
fn what_rests_on_a_variable_is_kept_with_the_same_key_alone() {
    // Cargo sets the first for each test, and nobody says that it holds no secret.
    let (secret, plain) = ("CARGO_MANIFEST_DIR", "PATH");
    let scratch = Scratch::new();
    let run = |name: &str| done(name, vec![Asked::Alone(variable(name))]);
    let mut plugin = Closures::new(vec![unit(secret), unit(plain)], |_, asked| yes(asked), run);
    let mut ends = |key: Option<u8>, named: &[&str]| {
        let named = named.iter().map(|name| (*name).to_owned()).collect();
        let world = World::new(scratch.path("")).hiding(key.and_then(|key| Key::new(&[key; 32])), named);
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        drive(&mut engine, &[], 4).unwrap()
    };
    let is_kept = |end: &End| matches!(end, End::Kept(_));
    assert!(ends(Some(1), &[]).values().all(|end| !is_kept(end)));
    assert!(ends(Some(1), &[]).values().all(is_kept));
    let other = ends(Some(2), &[]);
    assert!(is_kept(&other[plain]), "{other:?}");
    let said = reason(&other[secret]);
    assert!(said.contains(secret) && said.contains("another key"), "{said}");
    // A host without a key has that of the store, which is there again in the next run.
    assert!(!is_kept(&ends(None, &[])[secret]));
    assert!(is_kept(&ends(None, &[])[secret]));
    // What the host says holds no secret needs no key.
    assert!(!is_kept(&ends(Some(1), &["CARGO_*"])[secret]));
    assert!(is_kept(&ends(Some(3), &["CARGO_*"])[secret]));
}

#[test]
fn a_store_has_one_key_that_nobody_else_may_read() {
    let scratch = Scratch::new();
    drop(scratch.store());
    let dir = scratch.store_dir();
    let keys: Vec<Key> = std::thread::scope(|scope| {
        let all: Vec<_> = (0..16).map(|_| scope.spawn(|| key_in(&dir).unwrap())).collect();
        all.into_iter().map(|one| one.join().unwrap()).collect()
    });
    assert!(keys.windows(2).all(|two| two[0] == two[1]), "each of the engines that come first has another one");
    assert_eq!(fs::metadata(dir.join("key")).unwrap().permissions().mode() & 0o777, 0o600);
    assert_eq!(fs::read_dir(dir.join("scratch")).unwrap().count(), 0, "nothing is left over");
    // What is no key is replaced.
    fs::write(dir.join("key"), "short").unwrap();
    let key = key_in(&dir).unwrap();
    assert!(key != keys[0] && key == key_in(&dir).unwrap());
}

#[test]
fn after_a_run_that_failed_the_reason_is_what_changed_since_the_last_good_one() {
    let scratch = Scratch::new();
    scratch.write("in", "good");
    let run = |name: &str| {
        let mut ran = done(name, vec![Asked::Alone(file("in"))]);
        if scratch.read("in") == "bad" {
            (ran.ended, ran.word) = (Ended::Failed, Some("it is bad".to_owned()));
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let changed = |end: &End| {
        let (End::Ran(why, _) | End::Failed(why, _)) = end else { panic!("{end:?}") };
        assert!(matches!(why, Why::Changed { question, .. } if *question == file("in")), "{why:?}");
    };
    assert_eq!(reason(&scratch.drive(&mut plugin)["u"]), "it has no record");
    scratch.write("in", "bad");
    changed(&scratch.drive(&mut plugin)["u"]);
    changed(&scratch.drive(&mut plugin)["u"]);
    scratch.write("in", "good");
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Kept(_)), "the good run holds again");
}

/// A session that starts the tests can have a password among its variables. No test hands it on to a program ([`program`]), so
/// that no store of a test has its name or its value, also where a unit writes all variables that it has into its output.
#[test]
fn a_variable_of_the_session_that_starts_the_tests_is_in_no_store() {
    let (name, this) = ("PLANTED_PASSWORD", "a_variable_of_the_session_that_starts_the_tests_is_in_no_store");
    if std::env::var_os(name).is_none() {
        // This test once more, started by a session that has the variable.
        let mut again = program(std::env::current_exe().unwrap());
        let again = again.args(["--exact", &test_named(this)]).env(name, VALUE).output().unwrap();
        let said = String::from_utf8_lossy(&again.stdout).into_owned();
        assert!(
            again.status.success() && said.contains("1 passed"),
            "{said}{}",
            String::from_utf8_lossy(&again.stderr)
        );
        return;
    }
    let with = |mut engine: Command| {
        let scratch = Scratch::new();
        engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        let ran =
            engine.args(["--", program_at(env!("CARGO_BIN_EXE_marked-plugin")), "all=shell:env"]).output().unwrap();
        assert!(ran.status.success(), "{}", String::from_utf8_lossy(&ran.stderr));
        let store = scratch.store_dir();
        let has =
            |text: &str| files_that(&store, |bytes| bytes.windows(text.len()).any(|part| part == text.as_bytes()));
        assert!(!has("PATH=").is_empty(), "the store has the variables that the unit wrote");
        (has(name).len(), files_with_value(&store).len())
    };
    assert_eq!(with(engine_program()), (0, 0));
    // The control: a program that gets the variable leaves both.
    let mut hands_on = engine_program();
    hands_on.env(name, VALUE);
    let (names, values) = with(hands_on);
    assert!(names > 0 && values > 0, "{names} files with the name and {values} with the value");
}

/// Each path below this directory, with the bytes of a file and the time of each entry: what a look must leave as it is.
fn as_it_is(dir: &Path) -> BTreeMap<PathBuf, (Option<Vec<u8>>, SystemTime)> {
    let mut found = BTreeMap::new();
    let mut dirs = vec![dir.to_owned()];
    while let Some(dir) = dirs.pop() {
        for entry in fs::read_dir(&dir).unwrap() {
            let path = entry.unwrap().path();
            let there = fs::symlink_metadata(&path).unwrap();
            let bytes = there.is_file().then(|| fs::read(&path).unwrap());
            if there.is_dir() {
                dirs.push(path.clone());
            }
            found.insert(path, (bytes, there.modified().unwrap()));
        }
    }
    found
}

/// A look that runs nothing, as a host makes one ([`Store::open_for_look`], [`key_for_look`]), at a unit that reads a
/// variable: whether it would run, and what was apart from the project while it looked.
fn look(scratch: &Scratch, plugin: &mut Closures) -> (bool, Option<PathBuf>) {
    let (store, apart) = Store::open_for_look(&scratch.store_dir()).unwrap();
    let key = key_for_look(&scratch.store_dir()).unwrap();
    let world = World::new(scratch.path("")).hiding(Some(key), Vec::new());
    let mut engine = Engine::new(world, store, Some(plugin), Maker::default()).unwrap();
    let runs = !matches!(status(&mut engine, &[]).unwrap()["CARGO_MANIFEST_DIR"], incremental::drive::Now::Holds(_));
    engine.keep_digests();
    drop(engine);
    (runs, apart.as_ref().map(|apart| apart.path().to_owned()))
}

#[test]
fn a_look_in_a_project_without_a_store_leaves_no_file() {
    let scratch = Scratch::new();
    let name = "CARGO_MANIFEST_DIR";
    scratch.write("lib/a.py", "read");
    let reads = |name: &str| done(name, vec![Asked::Alone(variable(name)), Asked::Alone(file("lib/a.py"))]);
    let mut plugin = Closures::new(vec![unit(name)], |_, asked| yes(asked), reads);
    let project = as_it_is(&scratch.path(""));

    let (runs, apart) = look(&scratch, &mut plugin);

    assert!(runs, "nothing was kept, so the unit would run");
    assert!(!scratch.store_dir().exists(), "a look makes no store where none is");
    assert_eq!(as_it_is(&scratch.path("")), project, "a look writes nothing in the project");
    assert!(!apart.expect("the look had a store of its own").exists(), "that store went with the look");
    // The control: the store that a run opens is made, with its key.
    drop(scratch.store());
    key_in(&scratch.store_dir()).unwrap();
    assert!(scratch.store_dir().join("key").is_file());
}

#[test]
fn a_look_leaves_the_store_that_a_run_made_as_it_was() {
    let scratch = Scratch::new();
    let name = "CARGO_MANIFEST_DIR";
    let mut plugin =
        Closures::new(vec![unit(name)], |_, asked| yes(asked), |name| done(name, vec![Asked::Alone(variable(name))]));
    let ends = {
        let mut engine = scratch.engine(&mut plugin);
        drive(&mut engine, &[], 4).unwrap()
    };
    assert!(!matches!(ends[name], End::Kept(_)), "the first run runs the unit");
    std::thread::sleep(std::time::Duration::from_millis(20));
    let store = as_it_is(&scratch.store_dir());

    let (runs, apart) = look(&scratch, &mut plugin);

    assert!(!runs, "the look finds the unit kept, with the key of the store");
    assert_eq!(apart, None, "the look reads the store that is there");
    assert_eq!(as_it_is(&scratch.store_dir()), store, "a look leaves each file and each time of the store as it was");
    // The control: a named file there for a moment changes the time of its directory, and the comparison sees it.
    moment_in(&scratch.store_dir().join("scratch")).unwrap();
    assert_ne!(as_it_is(&scratch.store_dir()), store);
}
