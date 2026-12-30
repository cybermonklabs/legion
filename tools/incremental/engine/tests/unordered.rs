//! What a status says of a unit that reads where another unit writes, which nothing orders before it: it waits, since the
//! run decides it before that one writes there, or after.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, status};
use incremental::message::{Answer, Asked, Ended, Question, Ran, Seen, Side, Unit, Used};
use serde_json::json;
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

/// `pack` makes `pack.x`, whose output is `pack/x.txt`, while `plan` names x. `use` reads `pack/x.txt`, fails without it, and
/// needs nothing. Once `plan` names x no more, a run of `pack` removes that file, as a plug-in removes what a unit that is no
/// more made. With `writes`, the plug-in says so of `pack`. The file is there from the start.
fn maker_and_reader(scratch: &Scratch, writes: bool) -> Closures<'_> {
    maker_needing(scratch, writes, &[])
}

/// The same, where `pack` needs these. Where it needs `r1`, there are `r1` and `r2` too, each of which reads what the other
/// writes.
fn maker_needing<'s>(scratch: &'s Scratch, writes: bool, needs: &[&str]) -> Closures<'s> {
    let names_x = || scratch.read("plan").contains('x');
    let run = move |name: &str| match name {
        "pack" => {
            if !names_x() {
                let _ = fs::remove_file(scratch.path("pack/x.txt"));
            }
            done(name, vec![Asked::Alone(file("plan"))])
        }
        "pack.x" => {
            scratch.write("pack/x.txt", "x");
            with_path(done(name, Vec::new()), "x", "pack/x.txt")
        }
        "r1" | "r2" => {
            let other = file(if name == "r1" { "r2.txt" } else { "r1.txt" });
            scratch.write(&format!("{name}.txt"), name);
            with_path(done(name, vec![Asked::Alone(other)]), "text", &format!("{name}.txt"))
        }
        // Without the file it fails, so that no result of it holds while the file is not there.
        _ if scratch.path("pack/x.txt").exists() => done(name, vec![Asked::Alone(file("pack/x.txt"))]),
        _ => Ran { ended: Ended::Failed, ..done(name, vec![Asked::Got(file("pack/x.txt"), Answer::Absent)]) },
    };
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(_)) => value(json!(if names_x() { vec![unit("pack.x")] } else { Vec::new() })),
        _ => yes(asked),
    };
    scratch.write("pack/x.txt", "x");
    let writes = if writes { vec!["pack/x.txt".into()] } else { Vec::new() };
    let pair = needs.contains(&"r1");
    let needs = needs.iter().map(|need| (*need).to_owned()).collect();
    let mut units = vec![Unit { makes: true, writes, needs, ..unit("pack") }, unit("use")];
    if pair {
        units.extend([unit("r1"), unit("r2")]);
    }
    Closures::new(units, answer, run)
}

#[test]
fn a_unit_that_reads_what_a_maker_removes_waits_for_it_where_the_plug_in_says_so() {
    for writes in [true, false] {
        let scratch = Scratch::new();
        scratch.write("plan", "x");
        let mut plugin = maker_and_reader(&scratch, writes);
        let settled = (0..3).any(|_| scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
        assert!(settled, "writes {writes}");
        scratch.write("plan", "");
        let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
        let ends = scratch.drive(&mut plugin);
        assert!(!scratch.path("pack/x.txt").exists());
        if writes {
            assert_eq!(said["use"], Now::Waits("pack".to_owned()), "{said:?}");
            assert!(matches!(ends["use"], End::Failed(..)), "{ends:?}");
        } else {
            // The wrong keep that `writes` repairs: `use` is kept on a file that the same run removed.
            assert!(matches!(said["use"], Now::Holds(_)), "{said:?}");
            assert_eq!(ends["use"], KEPT, "{ends:?}");
        }
    }
}

/// `use` reads where `pack` may write, and `pack` needs `use`: `use` comes first whatever `pack` writes, so it does not
/// wait for `pack`. Where nothing writes there and another unit runs, the status says that both hold, as the run keeps
/// them; it said before that each waits for the other.
#[test]
fn a_unit_does_not_wait_for_a_writer_that_needs_it_while_another_one_runs() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| match name {
        "free" => done(name, vec![Asked::Alone(file("in"))]),
        "use" => done(name, vec![Asked::Alone(file("pack/x.txt"))]),
        _ => {
            scratch.write("pack/x.txt", "x");
            done(name, Vec::new())
        }
    };
    scratch.write("pack/x.txt", "x");
    let pack = Unit { writes: vec!["pack/x.txt".into()], ..needs("pack", &["use"]) };
    let mut plugin =
        Closures::new(vec![unit("free"), unit("use"), pack], |_: Option<&str>, asked: &Question| yes(asked), run);
    let settled = (0..3).any(|_| scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
    assert!(settled);
    scratch.write("in", "2");
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(matches!(said["free"], Now::Runs(_)), "{said:?}");
    assert!(matches!(said["use"], Now::Holds(_)), "{said:?}");
    assert!(matches!(said["pack"], Now::Holds(_)), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["use"], &ends["pack"]), (&KEPT, &KEPT), "{ends:?}");
}

/// `pack` needs `use`, and `use` reads where the plug-in says that `pack` writes: `use` can never come after `pack`, so
/// it does not wait for it, and the run decides `use` first. The next run runs it, and it fails.
#[test]
fn a_unit_that_reads_where_a_maker_writes_that_needs_it_is_decided_first() {
    let scratch = Scratch::new();
    scratch.write("plan", "x");
    let mut plugin = maker_needing(&scratch, true, &["use"]);
    let settled = (0..3).any(|_| scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
    assert!(settled);
    scratch.write("plan", "");
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert_eq!(said["use"], Now::Waits("pack".to_owned()), "{said:?}");
    assert!(matches!(said["pack"], Now::Runs(_)), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["use"], KEPT, "{ends:?}");
    assert!(matches!(ends["pack"], End::Ran(..)), "{ends:?}");
    let next = scratch.drive(&mut plugin);
    assert!(matches!(next["use"], End::Failed(..)), "{next:?}");
}

/// `pack` needs `r1`, and `r1` and `r2` read each other: nothing is ready, and the run takes those two, as each only turned
/// out to read from the other. `use`, which reads where the plug-in says that `pack` writes, still waits for `pack`.
#[test]
fn where_units_read_each_other_a_unit_still_waits_where_the_plug_in_says_that_a_maker_writes() {
    let scratch = Scratch::new();
    scratch.write("plan", "x");
    let mut plugin = maker_needing(&scratch, true, &["r1"]);
    let settled = (0..4).any(|_| scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
    assert!(settled);
    scratch.write("plan", "");
    let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert_eq!(said["use"], Now::Waits("pack".to_owned()), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!([&ends["r1"], &ends["r2"]], [&KEPT, &KEPT], "{ends:?}");
    assert!(matches!(ends["use"], End::Failed(..)), "{ends:?}");
}
