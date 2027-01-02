//! What a unit writes into the output of another one, and says that it changed without calling it an output of its own.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Asked, Own, Question};
use incremental::world::World;
use std::cell::RefCell;
use std::collections::BTreeMap;
use std::fs;
use std::thread::sleep;
use std::time::{Duration, SystemTime};

/// Until the times of files tell what came before from what comes now.
fn later() {
    sleep(Duration::from_millis(70));
}

/// What `writer` says of itself: what it changed, whose names it read, when all of that was over, and what else it asked.
struct Says {
    changed: &'static [&'static str],
    lists: Option<&'static [&'static str]>,
    ended: Option<u64>,
    asked: Vec<Asked>,
}

/// It changed these, and read the names of no directory.
fn changed(changed: &'static [&'static str]) -> Says {
    listed(changed, &[])
}

/// It changed the first, and read the names of the second. All of that is over now.
fn listed(changed: &'static [&'static str], lists: &'static [&'static str]) -> Says {
    later();
    let now = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap();
    Says { changed, lists: Some(lists), ended: Some(now.as_nanos().try_into().unwrap()), asked: Vec::new() }
}

/// What `writer` does in `out/plan` while it runs, and what it says of that.
type Act = fn(&Scratch) -> Says;

/// How `writer` asks for the directory: by the name of the output, once it ran, or by its path before that. A plug-in whose units
/// name their needs by path does the second.
#[derive(Clone, Copy, Debug, PartialEq)]
enum By {
    Name,
    Path,
}

/// How the runs after the first end, with nothing changed between them, and what is in `out/plan` after each. `plan` makes that
/// directory with `a`, `b` and `sub/c`. `writer` needs it and does `act` in there.
fn later_runs(by: By, act: Act) -> Vec<(BTreeMap<String, End>, Vec<String>)> {
    let scratch = Scratch::new();
    scratch.write("plan.src", "one");
    later();
    let started = RefCell::new(Vec::new());
    let runs = |name: &str| {
        started.borrow_mut().push(name.to_owned());
        if name == "plan" {
            let _ = fs::remove_dir_all(scratch.path("out/plan"));
            ["a", "b", "sub/c"].iter().for_each(|one| scratch.write(&format!("out/plan/{one}"), one));
            later();
            let source = file("plan.src");
            let answer = World::new(scratch.path("")).answer(&source).unwrap();
            return with_path(done(name, vec![Asked::Got(source, answer)]), "dir", "out/plan");
        }
        later();
        let says = act(&scratch);
        later();
        scratch.write("out/writer", "done");
        let mut asked = says.asked;
        if by == By::Name {
            asked.push(Asked::Alone(Question::Output("plan".to_owned(), "dir".to_owned())));
        }
        let mut ran = with_path(done(name, asked), "text", "out/writer");
        let texts = |all: &[&str]| all.iter().map(|path| (*path).to_owned()).collect();
        let (changed, lists) = (texts(says.changed), says.lists.map(texts));
        ran.own = Some(Box::new(Own { changed, lists, ended: says.ended, ..Own::default() }));
        ran
    };
    let units = vec![unit("plan"), needs("writer", &["plan"])];
    let answers = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "writer" && by == By::Path => {
            value(serde_json::json!({"asks": [{"tree": "out/plan"}], "complete": "it can open any path"}))
        }
        _ => yes(asked),
    };
    let mut plugin = Closures::new(units, answers, runs);
    let mut run = || drive(&mut scratch.engine(&mut plugin), &[], 4).unwrap();
    let first = run();
    assert!(first.values().all(|end| matches!(end, End::Ran(..))), "{first:?}");
    let all: Vec<_> = (0..2).map(|_| (run(), names(&scratch.path("out/plan")))).collect();
    println!("started: {:?}", started.borrow());
    all
}

/// Somebody else has a file there, and takes it away again.
fn is_there_for_a_while(scratch: &Scratch, path: &str) {
    scratch.write(path, "x");
    later();
    fs::remove_file(scratch.path(path)).unwrap();
}

/// Puts another directory with this file in the place of `dir`, and then the old one again, which waits beside it.
fn swaps(scratch: &Scratch, dir: &str, file: &str) {
    let aside = scratch.path(&format!("{dir}.aside"));
    fs::rename(scratch.path(dir), &aside).unwrap();
    scratch.write(file, "other");
    later();
    fs::remove_dir_all(scratch.path(dir)).unwrap();
    fs::rename(&aside, scratch.path(dir)).unwrap();
}

/// What only the writer itself added is no part of what it was given: the rest is exactly that. So nothing changed.
#[test]
fn what_a_unit_adds_to_an_output_that_it_needs_does_not_start_it_again() {
    let acts: [(&str, Act); 7] = [
        ("a file", |scratch| {
            scratch.write("out/plan/w", "w");
            changed(&["out/plan/w"])
        }),
        ("a file in a directory of the output", |scratch| {
            scratch.write("out/plan/sub/w", "w");
            changed(&["out/plan/sub/w"])
        }),
        ("a directory with a file", |scratch| {
            scratch.write("out/plan/new/w", "w");
            changed(&["out/plan/new/", "out/plan/new/w"])
        }),
        ("a link", |scratch| {
            std::os::unix::fs::symlink("a", scratch.path("out/plan/w")).unwrap();
            changed(&["out/plan/w"])
        }),
        ("a file, and takes it away again", |scratch| {
            scratch.write("out/plan/w", "w");
            fs::remove_file(scratch.path("out/plan/w")).unwrap();
            changed(&["out/plan/w"])
        }),
        ("a file, and reads the names of another directory in there", |scratch| {
            scratch.write("out/plan/w", "w");
            listed(&["out/plan/w"], &["out/plan/sub"])
        }),
        ("a file, and another one's file that it never met is there for a while", |scratch| {
            scratch.write("out/plan/w", "w");
            is_there_for_a_while(scratch, "out/plan/x");
            changed(&["out/plan/w"])
        }),
    ];
    let mut wrong = Vec::new();
    for ((what, act), by) in acts.iter().flat_map(|one| [(one, By::Name), (one, By::Path)]) {
        for (number, (ends, left)) in later_runs(by, *act).iter().enumerate() {
            println!("{what}, {by:?}, run {}: {ends:?} {left:?}", number + 2);
            // What nobody calls an output is not in there any more.
            if ends["writer"] != KEPT || matches!(ends["plan"], End::Ran(..)) || *left != ["a", "b", "sub"] {
                wrong.push(format!("{what}, {by:?}, run {}: {ends:?} {left:?}", number + 2));
            }
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// What another one put there, or what the writer did to something that it was given, may be what its result rests on.
#[test]
fn what_else_changes_in_an_output_that_a_unit_needs_starts_it_again() {
    let acts: [(&str, Act); 23] = [
        ("another one's file is there for a while, and it reads the names", |scratch| {
            scratch.write("out/plan/w", "w");
            is_there_for_a_while(scratch, "out/plan/x");
            listed(&["out/plan/w"], &["out/plan"])
        }),
        ("another one's file is there for a while, and nobody knows whose names it reads", |scratch| {
            scratch.write("out/plan/w", "w");
            is_there_for_a_while(scratch, "out/plan/x");
            Says { lists: None, ..changed(&["out/plan/w"]) }
        }),
        ("another one's file is there before it adds its own, and goes when it has ended", |scratch| {
            scratch.write("out/plan/x", "x");
            later();
            scratch.write("out/plan/w", "w");
            let says = changed(&["out/plan/w"]);
            later();
            fs::remove_file(scratch.path("out/plan/x")).unwrap();
            says
        }),
        ("another one's file is there before it adds its own, and nobody knows when it ended", |scratch| {
            scratch.write("out/plan/x", "x");
            later();
            scratch.write("out/plan/w", "w");
            fs::remove_file(scratch.path("out/plan/x")).unwrap();
            Says { ended: None, ..changed(&["out/plan/w"]) }
        }),
        ("another one's file is there for a while, and it reads that", |scratch| {
            scratch.write("out/plan/w", "w");
            let question = file("out/plan/x");
            scratch.write("out/plan/x", "x");
            later();
            let answer = World::new(scratch.path("")).answer(&question).unwrap();
            fs::remove_file(scratch.path("out/plan/x")).unwrap();
            Says { asked: vec![Asked::Got(question, answer)], ..changed(&["out/plan/w"]) }
        }),
        ("another one's file is there for a while, it only lists, and adds nothing", |scratch| {
            is_there_for_a_while(scratch, "out/plan/x");
            listed(&[], &["out/plan"])
        }),
        ("another one's file is there for a while in its new directory, and it reads the names", |scratch| {
            scratch.write("out/plan/new/w", "w");
            is_there_for_a_while(scratch, "out/plan/new/x");
            listed(&["out/plan/new/", "out/plan/new/w"], &["out/plan/new"])
        }),
        ("another one's file is there for a while in its new empty directory, and it reads the names", |scratch| {
            fs::create_dir(scratch.path("out/plan/new")).unwrap();
            is_there_for_a_while(scratch, "out/plan/new/x");
            listed(&["out/plan/new/"], &["out/plan/new"])
        }),
        ("another one has another directory for a while in the place of one to which it adds something", |scratch| {
            scratch.write("out/plan/w", "w");
            swaps(scratch, "out/plan/sub", "out/plan/sub/c");
            scratch.write("out/plan/w2", "w");
            scratch.write("out/plan/sub/w", "w");
            changed(&["out/plan/w", "out/plan/w2", "out/plan/sub/w"])
        }),
        ("another one adds a file", |scratch| {
            scratch.write("out/plan/x", "x");
            changed(&[])
        }),
        ("another one adds a file beside its own", |scratch| {
            scratch.write("out/plan/w", "w");
            scratch.write("out/plan/x", "x");
            changed(&["out/plan/w"])
        }),
        ("another one adds a file in the directory that it made", |scratch| {
            scratch.write("out/plan/new/w", "w");
            scratch.write("out/plan/new/x", "x");
            changed(&["out/plan/new/", "out/plan/new/w"])
        }),
        ("another one changes a file beside its own", |scratch| {
            scratch.write("out/plan/w", "w");
            scratch.write("out/plan/a", "other");
            changed(&["out/plan/w"])
        }),
        ("another one changes a file beside its own, and changes it back", |scratch| {
            scratch.write("out/plan/w", "w");
            scratch.write("out/plan/a", "other");
            later();
            scratch.write("out/plan/a", "a");
            changed(&["out/plan/w"])
        }),
        ("another one changes a file in a directory beside its own, and changes it back", |scratch| {
            scratch.write("out/plan/w", "w");
            scratch.write("out/plan/sub/c", "other");
            later();
            scratch.write("out/plan/sub/c", "sub/c");
            changed(&["out/plan/w"])
        }),
        ("another one adds a file where it did nothing, and takes it away again", |scratch| {
            scratch.write("out/plan/w", "w");
            scratch.write("out/plan/sub/x", "x");
            fs::remove_file(scratch.path("out/plan/sub/x")).unwrap();
            changed(&["out/plan/w"])
        }),
        ("another one has another directory in its place for a while", |scratch| {
            scratch.write("out/plan/w", "w");
            swaps(scratch, "out/plan", "out/plan/a");
            changed(&["out/plan/w"])
        }),
        ("another one has another directory above it in its place for a while", |scratch| {
            scratch.write("out/plan/w", "w");
            swaps(scratch, "out", "out/plan/a");
            changed(&["out/plan/w"])
        }),
        ("it says that it changed all of it, and changed a file back", |scratch| {
            scratch.write("out/plan/a", "other");
            later();
            scratch.write("out/plan/a", "a");
            changed(&["out/plan"])
        }),
        ("it changes a file that it was given", |scratch| {
            scratch.write("out/plan/a", "other");
            changed(&["out/plan/a"])
        }),
        ("it takes a file away that it was given", |scratch| {
            fs::remove_file(scratch.path("out/plan/a")).unwrap();
            changed(&["out/plan/a"])
        }),
        ("it gives a file that it was given another name", |scratch| {
            fs::rename(scratch.path("out/plan/a"), scratch.path("out/plan/w")).unwrap();
            changed(&["out/plan/a", "out/plan/w"])
        }),
        ("it wrote where nobody knows", |scratch| {
            scratch.write("out/plan/w", "w");
            changed(&["/"])
        }),
    ];
    let mut wrong = Vec::new();
    for ((what, act), by) in acts.iter().flat_map(|one| [(one, By::Name), (one, By::Path)]) {
        let runs = later_runs(by, *act);
        println!("{what}, {by:?}: {runs:?}");
        if !matches!(runs[0].0["writer"], End::Ran(..)) {
            wrong.push(format!("{what}, {by:?}: {:?}", runs[0]));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}
