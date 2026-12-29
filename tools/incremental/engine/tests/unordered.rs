//! A unit that reads where another unit writes, which nothing orders before it. A status says that it waits, since the run
//! decides it before that one writes there, or after, and the run decides it again.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{Now, drive, status};
use incremental::message::{Answer, Asked, Question, Ran, Seen, Side, Unit, Used};
use std::collections::BTreeMap;
use std::fs;

/// `make` copies `in` to `made.txt`. `use` needs `first` alone, and its param is what `made.txt` holds, empty where it is
/// not there: the plug-in reads it and says that its answer rests on that file, and the run of `use` asks nothing about it
/// itself.
fn reader_by_its_param(scratch: &Scratch) -> Closures<'_> {
    let param = || own("param", "use");
    let made = || fs::read_to_string(scratch.path("made.txt")).unwrap_or_default();
    let run = move |name: &str| match name {
        "make" => {
            scratch.write("made.txt", &scratch.read("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made.txt")
        }
        "use" => {
            let text = made();
            scratch.write("use.txt", &format!("used {text}"));
            with_path(done(name, vec![got(param(), &text)]), "text", "use.txt")
        }
        _ => done(name, Vec::new()),
    };
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        _ if *asked == param() => layer(&made(), &[file("made.txt")]),
        _ => yes(asked),
    };
    Closures::new(vec![unit("make"), unit("first"), needs("use", &["first"])], answer, run)
}

/// `make` copies `in` to `made.txt`. `use` needs `first` alone, and sees the lines of `made.txt` in part: its run says that it
/// used the line that begins with `x`. No question of its record names that file.
fn reader_in_part(scratch: &Scratch) -> Closures<'_> {
    let lines = |text: &str| text.lines().map(str::to_owned).collect::<Vec<_>>();
    let key = |line: &str| u64::from(line.as_bytes()[0]);
    let run = move |name: &str| match name {
        "make" => {
            scratch.write("made.txt", &scratch.read("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made.txt")
        }
        "use" => {
            let all = lines(&scratch.read("made.txt"));
            let used: String = all.into_iter().filter(|line| line.starts_with('x')).collect();
            scratch.write("use.txt", &format!("used {used}"));
            let used = Some(Used { keys: vec![(vec![1], vec![key("x")])], list: false });
            Ran { used, ..with_path(done(name, Vec::new()), "text", "use.txt") }
        }
        _ => done(name, Vec::new()),
    };
    let sees = Some(vec![Seen::Asked(file("made.txt"))]);
    let units = vec![unit("make"), unit("first"), Unit { sees, ..needs("use", &["first"]) }];
    let mut plugin = Closures::new(units, |_: Option<&str>, asked: &Question| yes(asked), run);
    plugin.differs = Box::new(move |two| {
        let of = |side: &Side| side.file.as_ref().map(|at| lines(&fs::read_to_string(at).unwrap()));
        let (then, now) = (of(&two.then)?, of(&two.now)?);
        let only = |one: &[String], other: &[String]| -> Vec<u64> {
            one.iter().filter(|line| !other.contains(line)).map(|line| key(line)).collect()
        };
        Some(vec![(vec![1], [only(&then, &now), only(&now, &then)].concat())])
    });
    plugin
}

/// Twenty units, each of which looked for a file that is not there, `missing/<unit>.txt`, and `more`.
fn lookers<'s>(more: &[Unit]) -> Closures<'s> {
    let run = |name: &str| done(name, vec![Asked::Got(file(&format!("missing/{name}.txt")), Answer::Absent)]);
    let units = (0..20).map(|number| unit(&format!("r{number}"))).chain(more.iter().cloned()).collect();
    Closures::new(units, |_: Option<&str>, asked: &Question| yes(asked), run)
}

#[test]
fn a_new_unit_makes_nobody_wait_unless_the_plug_in_says_where_it_writes() {
    let scratch = Scratch::new();
    runs_then_keeps(&scratch, &mut lookers(&[]));
    // Nearly every unit looked for something that is not there; a unit without a result could write it, but nobody says
    // so, and the run keeps the others.
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut lookers(&[unit("new")])), &[]).unwrap();
    assert!(matches!(said["new"], Now::Runs(_)), "{said:?}");
    assert_eq!(said.values().filter(|is| matches!(is, Now::Holds(_))).count(), 20, "{said:?}");
    // The plug-in says where the new unit writes: the one that looked there waits for it.
    let new = Unit { writes: vec!["missing/r3.txt".into()], ..unit("new") };
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut lookers(&[new])), &[]).unwrap();
    assert_eq!(said["r3"], Now::Waits("new".to_owned()), "{said:?}");
    assert_eq!(said.values().filter(|is| matches!(is, Now::Holds(_))).count(), 19, "{said:?}");
}

#[test]
fn a_unit_that_reads_where_a_unit_that_runs_writes_waits_for_it() {
    let scratch = Scratch::new();
    let mut plugin = reader_by_its_param(&scratch);
    scratch.write("in", "1");
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(matches!(said["make"], Now::Runs(_)), "{said:?}");
    assert!(matches!(said["first"], Now::Holds(_)), "{said:?}");
    assert_eq!(said["use"], Now::Waits("make".to_owned()), "{said:?}");
    // The run starts `make` as soon as it can and decides `use` after that, so it sees the new `made.txt`; and it orders
    // `use` after `make`, at whose output its own answer rests (`Reads::of`), whichever of the two begins first. So `use`
    // runs in this run, and a run after one that ended well runs nothing.
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["use"], &own("param", "use")), "{ends:?}");
    assert_eq!(scratch.read("use.txt"), "used 2");
    let next = scratch.drive(&mut plugin);
    assert!(next.values().all(|end| *end == KEPT), "{next:?}");
}

/// The same where the reader is decided before the writer begins: `make` waits for `slow`, so `use` is ready while
/// nothing orders the two. It is kept by the first decision, and the run decides it again at `make`'s end, because its
/// answer rests on what `make` writes; so it runs in this run all the same.
///
/// The first run is the one in which nothing is known: no record says yet that `make` writes `made.txt`, so `use` reads
/// an empty file and the run after it reads what `make` wrote. From there the three runs keep all.
#[test]
fn a_reader_that_is_decided_before_the_writer_begins_runs_in_that_run() {
    let scratch = Scratch::new();
    let mut plugin = reader_by_its_param(&scratch);
    plugin.units = vec![unit("first"), needs("use", &["first"]), unit("slow"), needs("make", &["slow"])];
    scratch.write("in", "1");
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let kept = scratch.drive(&mut plugin);
    assert!(kept.values().all(|end| *end == KEPT), "{kept:?}");
    assert_eq!(scratch.read("use.txt"), "used 1");
    scratch.write("in", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["use"], &own("param", "use")), "{ends:?}");
    assert_eq!(scratch.read("use.txt"), "used 2");
    let next = scratch.drive(&mut plugin);
    assert!(next.values().all(|end| *end == KEPT), "{next:?}");
}

#[test]
fn a_unit_that_sees_in_part_what_a_unit_that_runs_writes_waits_for_it() {
    let scratch = Scratch::new();
    let mut plugin = reader_in_part(&scratch);
    scratch.write("in", "x 1\ny 1\n");
    scratch.write("made.txt", "x 1\ny 1\n");
    runs_then_keeps(&scratch, &mut plugin);
    // Nothing runs, so nobody writes there.
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(said.values().all(|is| matches!(is, Now::Holds(_))), "{said:?}");
    for (text, used) in [("x 1\ny 2\n", "used x 1"), ("x 2\ny 2\n", "used x 2")] {
        scratch.write("in", text);
        let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
        assert!(matches!(said["make"], Now::Runs(_)), "{said:?}");
        assert!(matches!(said["first"], Now::Holds(_)), "{said:?}");
        // Nobody knows before `make` ran whether it changes the line that `use` used.
        assert_eq!(said["use"], Now::Waits("make".to_owned()), "{said:?}");
        scratch.drive(&mut plugin);
        scratch.drive(&mut plugin);
        assert_eq!(scratch.read("use.txt"), used);
    }
}

#[test]
fn where_nothing_runs_a_reader_holds() {
    let scratch = Scratch::new();
    let mut plugin = reader_by_its_param(&scratch);
    scratch.write("in", "1");
    runs_then_keeps(&scratch, &mut plugin);
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(said.values().all(|is| matches!(is, Now::Holds(_))), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// The plug-in reads for `use` the output that `which` names, `out/a` and then `out/b`, and says so. `use` needs `a` alone. In
/// the run in which `which` names `b` for the first time, `b` waits for `slow` and writes last, after `use` was kept on what
/// `b` had made before. `use` did nothing until then, and has what `b` made all the same. It is so too where `also` got the
/// new answer to the same question before the run asks about `use` again.
#[test]
fn a_unit_is_decided_again_where_its_answer_came_to_rest_on_the_output_of_a_later_one() {
    for others in [&[][..], &["also"]] {
        let scratch = Scratch::new();
        for (file, text) in [("which", "a"), ("in", "same"), ("fixed", "same")] {
            scratch.write(file, text);
        }
        let param = || own("param", "use");
        let from = || format!("out/{}", scratch.read("which"));
        let run = |name: &str| {
            let (asked, text) = match name {
                "a" => (Asked::Alone(file("fixed")), scratch.read("fixed")),
                "slow" | "b" => (Asked::Alone(file("in")), scratch.read("in")),
                _ => (got(param(), &scratch.read(&from())), scratch.read(&from())),
            };
            let to = format!("out/{name}");
            scratch.write(&to, &text);
            with_path(done(name, vec![asked]), "text", &to)
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            _ if *asked == param() => layer(&scratch.read(&from()), &[file("which"), file(&from())]),
            _ => yes(asked),
        };
        let mut units = vec![unit("a"), unit("slow"), needs("b", &["slow"]), needs("use", &["a"])];
        units.extend(others.iter().map(|other| needs(other, &["b"])));
        let mut plugin = Closures::new(units, answer, run);
        scratch.drive(&mut plugin);
        let kept = scratch.drive(&mut plugin);
        assert!(kept.values().all(|end| *end == KEPT), "{kept:?}");
        scratch.write("which", "b");
        scratch.write("in", "other");
        (plugin.takes, plugin.slowest) = (4, Some("slow".to_owned()));
        plugin.without_run.borrow_mut().clear();
        let ends = drive(&mut scratch.engine(&mut plugin), &[], 4).unwrap();
        let was_kept = plugin.without_run.borrow().iter().any(|(_, one)| one.unit == "use" && one.end == KEPT);
        assert!(was_kept, "it was kept while `slow` ran, or this shows nothing: {ends:?}");
        assert_eq!(scratch.read("out/use"), "other", "beside {others:?}: {ends:?}");
    }
}
