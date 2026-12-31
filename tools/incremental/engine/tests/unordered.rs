//! A unit that reads where another unit writes, which nothing orders before it. A status says that it waits, since the run
//! decides it before that one writes there, or after, and the run decides it again.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, drive, status};
use incremental::message::{Answer, Asked, Complete, Ended, Full, Given, Question, Ran, Seen, Side, Unit, Used, Why};
use incremental::place::Below;
use incremental::reason::NotUsed;
use serde_json::json;
use std::cell::{Cell, RefCell};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::sync::Mutex;
use std::thread::sleep;
use std::time::Duration;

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

fn made(scratch: &Scratch) -> String {
    fs::read_to_string(scratch.path("made.txt")).unwrap_or_default()
}

/// `make` copies `in` to `made.txt`, but not where `is_slow` says so: then the answers of the test do it, while `make` runs.
/// `use` and `late` say what `made.txt` holds, and their records say of it no more than their param, and where `asks` is
/// false not even that.
fn readers_by_an_answer<'a>(
    scratch: &'a Scratch,
    units: Vec<Unit>,
    (asks, is_slow): (bool, &'a Cell<bool>),
    answer: impl FnMut(Option<&str>, &Question) -> Given + 'a,
) -> Closures<'a> {
    let run = move |name: &str| match name {
        "make" => {
            if !is_slow.get() {
                scratch.write("made.txt", &scratch.read("in"));
            }
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made.txt")
        }
        "use" | "late" => {
            let (text, to) = (made(scratch), format!("{name}.txt"));
            scratch.write(&to, &format!("used {text}"));
            let asked = if asks { vec![got(own("param", ""), &text)] } else { Vec::new() };
            with_path(done(name, asked), "text", &to)
        }
        "looks" => done(name, vec![got(own("other", ""), "the same")]),
        _ => done(name, Vec::new()),
    };
    Closures::new(units, answer, run)
}

/// `use` was kept by an answer that `make` then made another one, and nothing in the store says on what that answer rests.
/// Still it runs in this run, and the next one keeps all.
fn runs_in_that_run(scratch: &Scratch, plugin: &mut Closures) {
    let ends = scratch.drive(plugin);
    assert_eq!(scratch.read("made.txt"), "2");
    assert_eq!(scratch.read("use.txt"), "used 2", "`use` was kept on the old `made.txt`: {ends:?}");
    assert!(matches!(ends["use"], End::Ran(..)), "{ends:?}");
    let next = scratch.drive(plugin);
    assert!(next.values().all(|end| *end == KEPT), "{next:?}");
}

/// `make` writes while the plug-in is asked for `use`. The param rests on `made.txt` and on a second answer: the plug-in reads
/// the file, the engine asks for the second, and `make` writes meanwhile. So the param is that of the file before, and as
/// something changed under it, the engine keeps no layer of it. For `looks`, which it decided before, while `make` ran
/// already, it had looked at the file, and that look serves the decision about `use`.
#[test]
fn a_reader_whose_answer_was_found_while_the_writer_wrote_runs_in_that_run() {
    let scratch = Scratch::new();
    let (is_slow, writes) = (Cell::new(false), Cell::new(true));
    let answer = |_: Option<&str>, asked: &Question| match asked {
        // The runs before did not say on what these rest, so nothing orders the units after `make` from the start.
        Question::Own(kind, _) if kind == "param" && !is_slow.get() => found(&made(&scratch)),
        Question::Own(kind, _) if kind == "other" && !is_slow.get() => found("the same"),
        Question::Own(kind, _) if kind == "param" => layer(&made(&scratch), &[file("made.txt"), own("second", "")]),
        Question::Own(kind, _) if kind == "other" => layer("the same", &[file("made.txt")]),
        Question::Own(..) => {
            if writes.replace(false) {
                scratch.write("made.txt", "2");
                sleep(Duration::from_millis(60));
            }
            layer("the same", &[])
        }
        _ => yes(asked),
    };
    // `use` is decided after `looks`, and does not need it: then it would be decided again with it.
    let mut units = vec![unit("make"), unit("first"), needs("looks", &["first"]), needs("beside", &["first"])];
    units.push(needs("use", &["beside"]));
    let mut plugin = readers_by_an_answer(&scratch, units, (true, &is_slow), answer);
    // So the engine asks while `make` runs.
    (plugin.takes, plugin.slowest) = (2, Some("make".to_owned()));
    scratch.write("in", "1");
    (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
    runs_nothing(&scratch, &mut plugin);
    scratch.write("in", "2");
    is_slow.set(true);
    plugin.asked_by_slowest = None;
    runs_in_that_run(&scratch, &mut plugin);
    let wrote = plugin.asked.borrow().iter().position(|(_, asked)| *asked == own("second", "")).unwrap();
    assert!(plugin.asked_by_slowest.is_some_and(|ended| wrote < ended), "`make` had ended when it wrote");
}

/// `use` and `late` read what `make` writes only by way of a third: their param rests on a second answer, and that one on
/// `made.txt`. Nobody knows that when the run lists its units, and it comes while `make` writes. The run went from the param to
/// all on which it rests once before, and found nothing that a unit makes. After `make` it has to go there again, for both.
#[test]
fn readers_by_way_of_a_third_that_came_only_in_this_run_run_in_it() {
    let scratch = Scratch::new();
    let (is_slow, writes) = (Cell::new(false), Cell::new(true));
    let answer = |_: Option<&str>, asked: &Question| match asked {
        // The runs before did not say on what these rest.
        Question::Own(kind, _) if kind == "param" && !is_slow.get() => found(&made(&scratch)),
        Question::Own(..) if !is_slow.get() => found("the same"),
        Question::Own(kind, _) if kind == "param" => layer(&made(&scratch), &[own("second", "")]),
        Question::Own(kind, _) if kind == "other" => layer("the same", &[file("made.txt")]),
        Question::Own(..) => {
            if writes.replace(false) {
                scratch.write("made.txt", "2");
                sleep(Duration::from_millis(60));
            }
            layer("the same", &[file("made.txt")])
        }
        _ => yes(asked),
    };
    let mut units = vec![unit("make"), unit("first"), needs("looks", &["first"]), needs("beside", &["first"])];
    units.extend([needs("use", &["beside"]), needs("late", &["beside"])]);
    let mut plugin = readers_by_an_answer(&scratch, units, (true, &is_slow), answer);
    (plugin.takes, plugin.slowest) = (2, Some("make".to_owned()));
    scratch.write("in", "1");
    (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
    runs_nothing(&scratch, &mut plugin);
    scratch.write("in", "2");
    is_slow.set(true);
    let ends = scratch.drive(&mut plugin);
    let read = ["use.txt", "late.txt"].map(|at| scratch.read(at));
    assert_eq!(read, ["used 2", "used 2"], "kept on the old `made.txt`: {ends:?}");
    runs_nothing(&scratch, &mut plugin);
}

/// `use` is kept by a layer, which is dropped later in the run: `late` asks for the same param after `make` wrote, and this
/// time the plug-in does not say on what it rests.
#[test]
fn a_reader_whose_layer_went_after_the_writer_wrote_runs_in_that_run() {
    let scratch = Scratch::new();
    let (is_slow, says) = (Cell::new(false), Cell::new(true));
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) if says.get() => layer(&made(&scratch), &[file("made.txt")]),
        Question::Own(..) => found(&made(&scratch)),
        _ => yes(asked),
    };
    let units = vec![unit("first"), needs("use", &["first"]), needs("late", &["use"])];
    let mut plugin = readers_by_an_answer(&scratch, units, (true, &is_slow), answer);
    scratch.write("made.txt", "1");
    scratch.drive(&mut plugin);
    runs_nothing(&scratch, &mut plugin);
    // Nothing says yet where `make` writes, so nothing orders `use` after it.
    scratch.write("in", "2");
    says.set(false);
    plugin.units = vec![unit("first"), needs("use", &["first"]), needs("make", &["first"]), needs("late", &["make"])];
    runs_in_that_run(&scratch, &mut plugin);
}

/// `use` is kept by an answer that names a file on which it rests, and does not say that this is all. After that `make` writes
/// there, for the first time or once more, and says so or only that it wrote there. Nothing orders the two.
#[test]
fn a_reader_whose_answer_names_only_a_part_of_what_it_rests_on_runs_in_that_run() {
    for how in [Says::Grounds, Says::Part] {
        for (made_before, is_output) in [(false, true), (true, true), (false, false), (true, false)] {
            let scratch = Scratch::new();
            let is_slow = Cell::new(false);
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Own(..) => says(how, &made(&scratch), &[file("made.txt")]),
                _ => yes(asked),
            };
            let both = vec![unit("first"), needs("use", &["first"]), needs("make", &["first"])];
            let units = if made_before { both.clone() } else { both[..2].to_vec() };
            let mut plugin = readers_by_an_answer(&scratch, units, (true, &is_slow), answer);
            if !is_output {
                let mut run = plugin.run;
                plugin.run = Box::new(move |name| {
                    let mut ran = run(name);
                    if name == "make" {
                        ran.outputs.clear();
                        ran.touched.push(Below { place: String::new(), path: "made.txt".to_owned() });
                    }
                    ran
                });
            }
            scratch.write("made.txt", "1");
            scratch.write("in", "1");
            (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
            runs_nothing(&scratch, &mut plugin);
            scratch.write("in", "2");
            plugin.units = both;
            println!("{how:?}, made before: {made_before}, an output: {is_output}");
            runs_in_that_run(&scratch, &mut plugin);
        }
    }
}

/// The answer to "may it be kept" rests on `made.txt`. It is never a layer.
#[test]
fn a_reader_that_may_be_kept_only_by_what_the_writer_writes_runs_in_that_run() {
    let scratch = Scratch::new();
    let is_slow = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::MayKeep(name) if name == "use" => layer(&made(&scratch), &[file("made.txt")]),
        _ => yes(asked),
    };
    let units = vec![unit("first"), needs("use", &["first"]), needs("make", &["first"])];
    let mut plugin = readers_by_an_answer(&scratch, units, (false, &is_slow), answer);
    scratch.write("in", "1");
    (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
    runs_nothing(&scratch, &mut plugin);
    scratch.write("in", "2");
    runs_in_that_run(&scratch, &mut plugin);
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
        // The run decides `use` again once `pack` removed the file under it, so it fails either way.
        assert!(matches!(ends["use"], End::Failed(..)), "{ends:?}");
        if writes {
            assert_eq!(said["use"], Now::Waits("pack".to_owned()), "{said:?}");
        } else {
            // The miss that `writes` repairs: the status says that `use` holds, and the run runs it.
            assert!(matches!(said["use"], Now::Holds(_)), "{said:?}");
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
/// it does not wait for it, and the run decides `use` first. Where `pack` then lists no unit that writes there any more, the
/// same run decides `use` again: it runs, and it fails, and `pack`, which needs it, does not keep the end of its run.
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
    assert!(matches!(ends["use"], End::Failed(..)), "{ends:?}");
    assert!(matches!(ends["pack"], End::CannotRun(_)), "{ends:?}");
    let next = scratch.drive(&mut plugin);
    assert!(matches!(next["use"], End::Failed(..)), "{next:?}");
    assert!(matches!(next["pack"], End::CannotRun(_)), "{next:?}");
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

/// `a` and `b` each write into the directory `gen` and list it, so each reads what the other one makes, and neither is ready before the
/// run takes both. It does that once nothing runs, whatever became of `free`, from which neither reads: the status says that both hold
/// where `free` runs. Where `free` writes into that directory too, nobody can say what they find there: both wait, and what is missing
/// there now is no reason to run one.
#[test]
fn two_units_that_read_each_other_hold_in_a_status_where_a_third_one_runs() {
    for is_there in [false, true] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let run = |name: &str| {
            let is_free = name == "free";
            let to = if is_free && !is_there { "free.txt".to_owned() } else { format!("gen/{name}.txt") };
            scratch.write(&to, name);
            let asked = if is_free { file("in") } else { Question::Dir("gen".to_owned()) };
            with_path(done(name, vec![Asked::Alone(asked)]), "text", &to)
        };
        let units = vec![unit("free"), unit("a"), unit("b")];
        let mut plugin = Closures::new(units, |_: Option<&str>, asked: &Question| yes(asked), run);
        let settled = (0..5).any(|_| scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
        assert!(settled, "{is_there}");
        scratch.write("in", "2");
        if is_there {
            fs::remove_file(scratch.path("gen/free.txt")).unwrap();
        }
        let said: BTreeMap<String, Now> = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
        assert!(matches!(said["free"], Now::Runs(_)), "{is_there}: {said:?}");
        for one in ["a", "b"] {
            let is_so = if is_there { matches!(said[one], Now::Waits(_)) } else { matches!(said[one], Now::Holds(_)) };
            assert!(is_so, "{is_there}: {said:?}");
        }
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["free"], End::Ran(..)), "{is_there}: {ends:?}");
        assert_eq!([&ends["a"], &ends["b"]], [&KEPT, &KEPT], "{is_there}: {ends:?}");
    }
}

/// `low` asks for an answer about the names in the directory `gen`. `high`, which needs `low`, gives its file there another name, and
/// `top`, which lists `gen`, writes there after that. So `low` is decided once more for `high`, and not again for `top`, though the answer
/// rests on what `top` changed. The run says that the next one starts `low` only where the answer is another one then: not where `top`
/// writes the same names, and not where it writes others and the answer is the same.
#[test]
fn a_unit_is_for_the_next_run_only_where_an_answer_on_what_another_one_wrote_is_another_one() {
    for (is_other_name, says_names, is_another) in [(false, false, false), (true, false, false), (true, true, true)] {
        let scratch = Scratch::new();
        fs::create_dir(scratch.path("gen")).unwrap();
        scratch.write("in", "1");
        let there = || names(&scratch.path("gen"));
        let text = || {
            let of_gen = if says_names { there().join(" ") } else { (!there().is_empty()).to_string() };
            format!("{} {of_gen}", fs::read_to_string(scratch.path("in")).unwrap())
        };
        let clear = |start: &str, but: &str| {
            let old = there().into_iter().map(|name| format!("gen/{name}"));
            let old = old.filter(|path| path.starts_with(start) && path != but);
            old.for_each(|path| fs::remove_file(scratch.path(&path)).unwrap());
        };
        let name_of_high = Cell::new("high-one");
        let run = |name: &str| match name {
            "low" => {
                scratch.write("low.txt", &text());
                with_path(done(name, vec![got(own("param", "low"), &text())]), "text", "low.txt")
            }
            "high" => {
                let to = format!("gen/{}", name_of_high.get());
                clear("gen/high", &to);
                scratch.write(&to, "high");
                let asked = ["low.txt", "gen/top"].map(|path| Asked::Alone(file(path)));
                with_path(done(name, asked.into()), "text", &to)
            }
            _ => {
                let more =
                    if is_other_name { format!("gen/top-of-{}", name_of_high.get()) } else { "top.txt".to_owned() };
                clear("gen/top-", &more);
                scratch.write("gen/top", "top");
                scratch.write(&more, "top");
                let ran = done(name, vec![Asked::Alone(Question::Dir("gen".to_owned()))]);
                with_path(with_path(ran, "text", "gen/top"), "more", &more)
            }
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => layer(&text(), &[file("in"), Question::Dir("gen".to_owned())]),
            _ => yes(asked),
        };
        let units = vec![unit("low"), needs("high", &["low"]), unit("top")];
        let mut plugin = Closures::new(units, answer, run);
        assert!((0..9).any(|_| scratch.drive(&mut plugin).values().all(|end| *end == KEPT)));
        scratch.write("in", "2");
        name_of_high.set("high-two");
        plugin.started.borrow_mut().clear();
        let mut engine = scratch.engine(&mut plugin);
        let ends = drive(&mut engine, &[], 4).unwrap();
        let later = engine.later().clone();
        drop(engine);
        let what = format!("{is_other_name}, {says_names}: {ends:?}, {later:?}");
        assert_eq!(["low", "high", "top"].map(|one| starts(&plugin, one)), [1; 3], "{what}");
        assert_eq!(later.contains_key("low"), is_another, "{what}");
        plugin.started.borrow_mut().clear();
        let ends = scratch.drive(&mut plugin);
        assert_eq!(starts(&plugin, "low") > 0, is_another, "{what}, and then {ends:?}");
    }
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

/// How the plug-in answers a question of its own.
#[derive(Clone, Copy, Debug)]
enum Says {
    /// With all on which the answer rests.
    Grounds,
    /// With what the answer rests on, and without the word that this is all.
    Part,
    /// With the answer alone.
    Alone,
}

fn says(how: Says, text: &str, rests_on: &[Question]) -> Given {
    match how {
        Says::Grounds => layer(text, rests_on),
        Says::Part => {
            let answer = Some(Answer::Found(text.to_owned()));
            Given::Full(Full { answer, rests_on: rests_on.to_vec(), ..full() })
        }
        Says::Alone => found(text),
    }
}

/// How often this unit was started.
fn starts(plugin: &Closures, one: &str) -> usize {
    plugin.started.borrow().iter().flatten().filter(|unit| unit.unit == one).count()
}

/// Says of this run that it says of `one` alone that the next run starts it, because of its question, and that it does.
fn is_for_the_next_run(
    scratch: &Scratch,
    plugin: &mut Closures,
    one: &str,
    question: &Question,
    later: &BTreeMap<String, Why>,
) {
    assert_eq!(later.keys().collect::<Vec<_>>(), [one]);
    assert!(matches!(&later[one], Why::Changed { question: asked, .. } if asked == question), "{later:?}");
    the_next_run_starts(scratch, plugin, one, &later[one]);
}

/// `lists` takes each table in `data`, and `writes`, which nothing orders after it, writes something there in the same run:
/// a text, or a table. The run of `lists` says itself which tables it took, so nobody asked the plug-in before `writes` ended.
/// Where that is another answer by then, `lists` stays, since it ran and read no output of `writes`: the run says that the
/// next one starts it, and that one does. In the fourth run `lists` was kept until then, so it starts in that run. Where the
/// answer is the same one nobody says anything, whatever `writes` put there.
///
/// In that run `writes` has another name for what it writes. Where it does not take the old file away, that stays, and from nothing
/// it would not be there. The answer rests on the list of the directory, whatever it takes from that, so `lists` runs each time.
/// Where the plug-in does not say on what its answer rests, nobody knows that, and `lists` runs only for another answer.
#[test]
fn a_unit_that_ran_is_for_the_next_run_where_the_answer_of_its_run_is_another_one_by_the_end() {
    for how in [Says::Grounds, Says::Part, Says::Alone] {
        let is_known = !matches!(how, Says::Alone);
        for (kind, cleans, runs) in [
            ("txt", true, [1, 0, 0, 0, 0]),
            ("csv", true, [1, 1, 0, 1, 0]),
            ("txt", false, if is_known { [1, 0, 0, 1, 1] } else { [1, 0, 0, 0, 0] }),
            ("csv", false, if is_known { [1, 1, 0, 1, 1] } else { [1, 1, 0, 1, 0] }),
        ] {
            let scratch = Scratch::new();
            let tables = || {
                let all = names(&scratch.path("data"));
                all.into_iter().filter(|name| name.ends_with(".csv")).collect::<Vec<_>>().join(" ")
            };
            let taken = || own("tables", "data");
            let run = |name: &str| match name {
                "lists" => {
                    scratch.write("lists.txt", &tables());
                    with_path(done(name, vec![got(taken(), &tables())]), "text", "lists.txt")
                }
                "writes" => {
                    let to = format!("data/{}.{kind}", scratch.read("in"));
                    if cleans && scratch.read("in") == "newer" {
                        fs::remove_file(scratch.path(&format!("data/new.{kind}"))).unwrap();
                    }
                    scratch.write(&to, "1");
                    with_path(done(name, vec![Asked::Alone(file("in"))]), "text", &to)
                }
                _ => done(name, Vec::new()),
            };
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Own(..) => says(how, &tables(), &[Question::Dir("data".to_owned())]),
                _ => yes(asked),
            };
            let units = vec![unit("first"), unit("lists"), needs("writes", &["first"])];
            let mut plugin = Closures::new(units, answer, run);
            scratch.write("data/old.csv", "1");
            scratch.write("in", "new");
            let (mut count, mut said) = ([0; 5], None);
            for (turn, ran) in count.iter_mut().enumerate() {
                if turn == 3 {
                    scratch.write("in", "newer");
                }
                plugin.started.borrow_mut().clear();
                let (ends, mut later) = drive_and_later(&scratch, &mut plugin);
                *ran = starts(&plugin, "lists");
                let what = format!("{how:?}, a {kind}, it cleans up: {cleans}, run {turn}: {ends:?}, {later:?}");
                assert!(ends.values().all(End::is_good), "{what}");
                assert!(later.keys().all(|unit| unit == "lists"), "{what}");
                if !cleans && is_known && turn >= 3 {
                    // The next run starts it, whatever it has. This one says so once: where it ran for that, or at its end.
                    let is_left = |why: &Why| matches!(why, Why::Excluded(why) if matches!(&why.kind, NotUsed::LeftBehind { unit, .. } if unit == "writes"));
                    let ran_for_it = matches!(&ends["lists"], End::Ran(why, _) if is_left(why));
                    assert!(ran_for_it != later.get("lists").is_some_and(is_left), "{what}");
                } else {
                    // It has all, or the run says that it does not.
                    assert_eq!(scratch.read("lists.txt") == tables(), later.is_empty(), "{what}");
                    assert_eq!(later.is_empty(), (kind, turn) != ("csv", 0), "{what}");
                }
                if let Some(why) = said.take() {
                    assert!(matches!(&ends["lists"], End::Ran(because, _) if *because == why), "{why:?}: {what}");
                }
                said = later.remove("lists");
            }
            assert_eq!(count, runs, "{how:?}, a {kind}, it cleans up: {cleans}");
        }
    }
}

/// `takes` finds no `made.txt`, writes one and says that it left it so. `writes`, which nothing orders after it, writes
/// another one in the same run, as its output. Where the plug-in says that its answer rests on that file, `takes` runs once
/// more in that run and takes the file that is there. Where it says nothing of that, the next run starts it.
#[test]
fn a_unit_that_left_a_file_which_a_later_one_changed_is_decided_again() {
    for how in [Says::Grounds, Says::Part, Says::Alone] {
        let scratch = Scratch::new();
        let left = || own("left", "made.txt mine");
        let run = |name: &str| match name {
            "takes" => {
                let asked = if scratch.path("made.txt").exists() {
                    Asked::Alone(file("made.txt"))
                } else {
                    scratch.write("made.txt", "mine");
                    got(left(), "as it was left")
                };
                scratch.write("takes.txt", &made(&scratch));
                with_path(done(name, vec![asked]), "text", "takes.txt")
            }
            "writes" => {
                scratch.write("made.txt", "theirs");
                with_path(done(name, Vec::new()), "text", "made.txt")
            }
            _ => done(name, Vec::new()),
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) if made(&scratch) == "mine" => says(how, "as it was left", &[file("made.txt")]),
            Question::Own(..) => says(how, "another one", &[file("made.txt")]),
            _ => yes(asked),
        };
        let units = vec![unit("first"), unit("takes"), needs("writes", &["first"])];
        let mut plugin = Closures::new(units, answer, run);
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        assert_eq!(starts(&plugin, "writes"), 1, "{how:?}: {ends:?}");
        match how {
            Says::Grounds | Says::Part => {
                assert_eq!((starts(&plugin, "takes"), &later), (2, &BTreeMap::new()), "{ends:?}");
                runs_nothing(&scratch, &mut plugin);
            }
            Says::Alone => {
                assert_eq!((starts(&plugin, "takes"), scratch.read("takes.txt")), (1, "mine".to_owned()), "{ends:?}");
                is_for_the_next_run(&scratch, &mut plugin, "takes", &left(), &later);
            }
        }
        assert_eq!(scratch.read("takes.txt"), "theirs", "{how:?}: {ends:?}");
    }
}

/// Which answer of the plug-in it is by which a unit is kept.
#[derive(Clone, Copy, Debug)]
enum By {
    /// One to a question of its own.
    Own,
    /// Whether the unit may be kept: "yes", and "no" once `made.txt` is another one.
    MayKeep,
    /// What the unit asks.
    Asks,
}

/// `use` has a result by an answer of the plug-in that `made.txt` decides, and after that `make`, which nothing orders before
/// it, makes that file another one. The plug-in may say on what the answer rests, or on what among other things, or nothing of
/// it. `use` is kept, or its output is put back. In each case it runs in that run.
#[test]
fn a_unit_that_did_not_run_does_so_in_that_run_where_an_answer_is_another_one_by_the_end() {
    let mut wrong = Vec::new();
    let grounds = [file("made.txt"), Question::Made(()), Question::Output("make".to_owned(), "text".to_owned())];
    let says_so = grounds.iter().flat_map(|one| [(Says::Grounds, Some(one)), (Says::Part, Some(one))]);
    let all: Vec<(Says, Option<&Question>)> = says_so.chain([(Says::Alone, None)]).collect();
    // The result can be an older one than that of the last run of `use`.
    let results = [(false, false), (true, false), (true, true)];
    for by in [By::Own, By::MayKeep, By::Asks] {
        for (how, ground) in all.iter().copied() {
            for (is_put_back, is_older) in results {
                let scratch = Scratch::new();
                let is_slow = Cell::new(false);
                let rests: Vec<Question> = ground.cloned().into_iter().collect();
                let answer = |_: Option<&str>, asked: &Question| match (by, asked) {
                    (By::Own, Question::Own(..)) => says(how, &made(&scratch), &rests),
                    (By::MayKeep, Question::MayKeep(name)) if name == "use" => {
                        says(how, if made(&scratch) == "1" { "yes" } else { "no" }, &rests)
                    }
                    (By::Asks, Question::Asks(name)) if name == "use" => {
                        let asks = json!({"asks": [file(&format!("missing/{}", made(&scratch)))]});
                        let Given::Full(full) = value(asks) else { unreachable!() };
                        Given::Full(match how {
                            Says::Grounds => Full { rests_on: rests.to_vec(), complete: Complete::Yes, ..full },
                            Says::Part => Full { rests_on: rests.to_vec(), ..full },
                            Says::Alone => full,
                        })
                    }
                    _ => yes(asked),
                };
                let units = vec![unit("first"), needs("use", &["first"])];
                let mut plugin = readers_by_an_answer(&scratch, units, (matches!(by, By::Own), &is_slow), answer);
                scratch.write("made.txt", "1");
                scratch.write("in", "2");
                (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
                runs_nothing(&scratch, &mut plugin);
                if is_older {
                    scratch.write("made.txt", "2");
                    scratch.drive(&mut plugin);
                    scratch.write("made.txt", "1");
                }
                plugin.units.push(needs("make", &["first"]));
                if is_put_back {
                    fs::remove_file(scratch.path("use.txt")).unwrap();
                }
                plugin.started.borrow_mut().clear();
                plugin.without_run.borrow_mut().clear();
                let (ends, later) = drive_and_later(&scratch, &mut plugin);
                let what = format!("{by:?}, {how:?} {ground:?}, put back: {is_put_back}, older: {is_older}");
                assert_eq!(scratch.read("made.txt"), "2", "{what}");
                let without = plugin.without_run.borrow().iter().any(|(_, one)| one.unit == "use");
                assert!(without, "{what}: it had a result before `make` wrote, or this shows nothing: {ends:?}");
                // An older result can be one for the new answer: then it is put back, and nothing starts.
                let count = usize::from(!is_older);
                if (scratch.read("use.txt").as_str(), starts(&plugin, "use"), later.len()) != ("used 2", count, 0) {
                    let count = starts(&plugin, "use");
                    wrong.push(format!("{what}: {}, {count} starts, {later:?}", scratch.read("use.txt")));
                    continue;
                }
                runs_nothing(&scratch, &mut plugin);
            }
        }
    }
    assert_eq!(wrong, Vec::<String>::new());
}

/// `use` sees a file in part, or the answer of the plug-in to a question of its own that it reads from that file, and no question
/// of its record names either. `make` writes another line of those that `use` used, after `use` was kept or had run, or one of
/// the file that it did not use. No run ends with the old line in `use.txt` without a word.
#[test]
fn what_a_unit_saw_in_part_is_compared_at_the_end() {
    let mut wrong = Vec::new();
    let lines = own("lines", "");
    let made = file("made.txt");
    let (used, unused) = (("x2\ny1\n", 1), ("x1\ny2\n", 0));
    let cases = [
        (&made, None, vec![used, unused]),
        (&lines, Some(&made), vec![used]),
        (&lines, Some(&Question::Made(())), vec![used]),
    ];
    let cases = cases.iter().flat_map(|case| [(case, false), (case, true)]);
    for ((sees, rests_on, changes), runs_first) in cases {
        for (changed, runs) in changes {
            let scratch = Scratch::new();
            let mut plugin = reader_in_part(&scratch);
            let sees = Some(vec![Seen::Asked((*sees).clone())]);
            plugin.units = vec![unit("first"), Unit { sees, ..needs("use", &["first"]) }];
            let mut run = plugin.run;
            plugin.run = Box::new(move |name| {
                let mut ran = run(name);
                if name == "use" {
                    ran.asked.push(Asked::Alone(file("why")));
                }
                ran
            });
            scratch.write("why", "1");
            plugin.answer = Box::new(|_, asked: &Question| match asked {
                Question::Own(..) => Given::Full(Full {
                    file: Some(scratch.path("made.txt")),
                    rests_on: rests_on.cloned().into_iter().collect(),
                    complete: Complete::Yes,
                    ..full()
                }),
                _ => yes(asked),
            });
            scratch.write("made.txt", "x1\ny1\n");
            scratch.write("in", changed);
            (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
            runs_nothing(&scratch, &mut plugin);
            plugin.units.push(needs("make", &[if runs_first { "use" } else { "first" }]));
            if runs_first {
                scratch.write("why", "2");
            }
            plugin.started.borrow_mut().clear();
            plugin.without_run.borrow_mut().clear();
            let (ends, later) = drive_and_later(&scratch, &mut plugin);
            let count = starts(&plugin, "use");
            let what =
                format!("{rests_on:?}, runs first: {runs_first}, {changed:?}: {count} starts, {later:?}, {ends:?}");
            assert_eq!(scratch.read("made.txt"), *changed, "{what}");
            let was_kept = plugin.without_run.borrow().iter().any(|(_, one)| one.unit == "use" && one.end == KEPT);
            assert_eq!(was_kept, !runs_first, "or this shows nothing: {what}");
            println!("{}: {what}", scratch.read("use.txt"));
            let has_it = scratch.read("use.txt") == format!("used {}", changed.lines().next().unwrap());
            if runs_first && !has_it && later.contains_key("use") {
                assert_eq!(count, 1, "{what}");
            } else if has_it && later.is_empty() && count == runs + usize::from(runs_first) {
                runs_nothing(&scratch, &mut plugin);
            } else {
                wrong.push(format!("{}: {what}", scratch.read("use.txt")));
            }
        }
    }
    assert_eq!(wrong, Vec::<String>::new());
}

/// The plug-in is asked at the end of a run only for what a unit got before another one did something, and only where it did
/// not say on what all that rests. It is asked for each such question once, however many units got the answer, in one request.
/// Where nothing ran it is asked nothing more. The answer is the same here, so nothing starts.
#[test]
fn the_plug_in_is_asked_at_the_end_once_for_each_answer_without_all_its_grounds() {
    for how in [Says::Grounds, Says::Part, Says::Alone] {
        let scratch = Scratch::new();
        let (is_slow, requests) = (Cell::new(false), Cell::new(0));
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => says(how, &made(&scratch), &[file("made.txt")]),
            // It says that this rests on nothing.
            Question::MayKeep(_) => layer("yes", &[]),
            _ => yes(asked),
        };
        let units =
            vec![unit("first"), needs("use", &["first"]), needs("late", &["first"]), needs("other", &["first"])];
        let mut plugin = readers_by_an_answer(&scratch, units, (true, &is_slow), answer);
        let mut run = plugin.run;
        plugin.run = Box::new(move |name| match name {
            "other" => done(name, vec![Asked::Alone(file("in"))]),
            _ => run(name),
        });
        plugin.begin = Some(Box::new(|| requests.set(requests.get() + 1)));
        // So the others are decided while `other` runs.
        (plugin.takes, plugin.slowest) = (2, Some("other".to_owned()));
        scratch.write("made.txt", "1");
        scratch.write("in", "1");
        (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
        let count = |plugin: &mut Closures, starts: &[&str]| {
            requests.set(0);
            plugin.asked.borrow_mut().clear();
            plugin.started.borrow_mut().clear();
            assert!(scratch.drive(plugin).values().all(End::is_good));
            let started: Vec<String> = plugin.started.borrow().iter().flatten().map(|one| one.unit.clone()).collect();
            assert_eq!(started, starts, "{how:?}");
            let asked = plugin.asked.borrow();
            let params = asked.iter().filter(|(_, asked)| *asked == own("param", "")).count();
            let may_keep = asked.iter().filter(|(_, asked)| matches!(asked, Question::MayKeep(_))).count();
            (params, may_keep, requests.get())
        };
        let nothing_ran = count(&mut plugin, &[]);
        scratch.write("in", "2");
        let one_ran = count(&mut plugin, &["other"]);
        let more = usize::from(!matches!(how, Says::Grounds));
        println!("{how:?}: {nothing_ran:?}, {one_ran:?}");
        assert_eq!((nothing_ran.0, nothing_ran.1), (more, 4), "{how:?}: {nothing_ran:?}, {one_ran:?}");
        assert_eq!((one_ran.0, one_ran.1), (2 * more, 4), "{how:?}: {nothing_ran:?}, {one_ran:?}");
    }
}

/// The answer by which `use` is kept rests on a list of outputs, and `other` runs after that. The plug-in is asked for the answer
/// at the end only where the list, or one in it, has an output of a unit that got its end after `use` was decided, or something
/// that can have another answer at each decision. Where all outputs in it are of units that ended before, nobody asks again.
#[test]
fn an_answer_on_a_list_is_asked_for_at_the_end_only_where_an_output_in_it_came_after_the_decision() {
    let text = |unit: &str| Seen::Asked(Question::Output(unit.to_owned(), "text".to_owned()));
    let list = |name: &str| Seen::Asked(Question::View(name.to_owned()));
    let lists = [
        ("of first", vec![text("first")], 0),
        ("of other", vec![text("other")], 1),
        ("of a list of first", vec![list("of first"), text("first")], 0),
        ("of a list of other", vec![list("of first"), list("of other")], 1),
        ("with a file", vec![text("first"), Seen::Asked(file("aside"))], 1),
        ("of two lists of lists", vec![list("of a list of first"), list("of first")], 0),
    ];
    for (ground, _, more) in &lists {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        scratch.write("aside", "1");
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => layer("the same", &[Question::View((*ground).to_owned())]),
            Question::MayKeep(_) => layer("yes", &[]),
            _ => yes(asked),
        };
        let run = |name: &str| {
            let asked = match name {
                "use" => vec![got(own("param", ""), "the same")],
                "other" => vec![Asked::Alone(file("in"))],
                _ => vec![],
            };
            let to = format!("{name}.txt");
            scratch.write(&to, name);
            with_path(done(name, asked), "text", &to)
        };
        let mut user = needs("use", &["first"]);
        user.views = lists.iter().map(|(name, list, _)| ((*name).to_owned(), list.clone())).collect();
        let mut plugin = Closures::new(vec![unit("first"), user, needs("other", &["first"])], answer, run);
        // So `use` is decided while `other` runs.
        (plugin.takes, plugin.slowest) = (2, Some("other".to_owned()));
        (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
        let mut count = |starts: &[&str]| {
            plugin.asked.borrow_mut().clear();
            plugin.started.borrow_mut().clear();
            assert!(scratch.drive(&mut plugin).values().all(End::is_good));
            let started: Vec<String> = plugin.started.borrow().iter().flatten().map(|one| one.unit.clone()).collect();
            assert_eq!(started, starts, "{ground}");
            plugin.asked.borrow().iter().filter(|(_, asked)| *asked == own("param", "")).count()
        };
        let nothing_ran = count(&[]);
        scratch.write("in", "2");
        let one_ran = count(&["other"]);
        println!("{ground}: {nothing_ran} and {one_ran}, wanted {more} more");
        assert_eq!(one_ran - nothing_ran, *more, "{ground}: {nothing_ran}, {one_ran}");
    }
}

/// `use` is kept by an answer that rests on a list, and after that `pack` ends and lists `new`, which gives that list: its first
/// entries, or other ones than it had in an earlier run of the same engine. The plug-in says something else then, so it is asked
/// again in the same run, and `use` runs in it. The next run has nothing to do.
#[test]
fn an_answer_on_a_list_that_gets_entries_after_the_decision_is_asked_for_in_the_same_run() {
    for is_given_before in [false, true] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        // What `pack` lists is asked for once it ended, and only from then on does the plug-in say something else.
        let (packed, listed, started) = (Cell::new(false), Cell::new(false), RefCell::new(BTreeSet::new()));
        let says_now = || if listed.get() { "2" } else { "1" };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => layer(says_now(), &[Question::View("late".to_owned())]),
            Question::MayKeep(_) => layer("yes", &[]),
            Question::Units(Some(_)) => {
                listed.set(packed.get());
                let of_first = Seen::Asked(Question::Output("first".to_owned(), "text".to_owned()));
                let list = if packed.get() { vec![of_first] } else { Vec::new() };
                let new = Unit { views: [("late".to_owned(), list)].into(), ..needs("new", &["pack"]) };
                value(if packed.get() || is_given_before { json!([new]) } else { json!([]) })
            }
            _ => yes(asked),
        };
        let run = |name: &str| {
            started.borrow_mut().insert(name.to_owned());
            let asked = match name {
                "use" => vec![got(own("param", ""), says_now())],
                "pack" => {
                    packed.set(scratch.read("in") == "2");
                    vec![Asked::Alone(file("in"))]
                }
                _ => vec![],
            };
            let to = format!("{name}.txt");
            scratch.write(&to, name);
            with_path(done(name, asked), "text", &to)
        };
        let units = vec![unit("first"), needs("use", &["first"]), Unit { makes: true, ..needs("pack", &["first"]) }];
        let mut plugin = Closures::new(units, answer, run);
        // So `use` is decided while `pack` runs.
        (plugin.takes, plugin.slowest) = (2, Some("pack".to_owned()));
        let all_runs = |run: &mut dyn FnMut() -> BTreeMap<String, End>| {
            let mut starts = |expected: &[&str]| {
                started.borrow_mut().clear();
                assert!(run().values().all(End::is_good));
                assert_eq!(*started.borrow(), expected.iter().map(|name| (*name).to_owned()).collect::<BTreeSet<_>>());
            };
            starts(if is_given_before { &["first", "new", "pack", "use"] } else { &["first", "pack", "use"] });
            starts(&[]);
            scratch.write("in", "2");
            starts(if is_given_before { &["pack", "use"] } else { &["new", "pack", "use"] });
            starts(&[]);
        };
        if is_given_before {
            let mut engine = scratch.engine(&mut plugin);
            all_runs(&mut || drive(&mut engine, &[], 4).unwrap());
        } else {
            all_runs(&mut || scratch.drive(&mut plugin));
        }
    }
}

/// `first`, `old`, `pack`, and `new`, which `pack` makes. `old` gives the name `late` the list `of_old`, where that is one, and `new`
/// gives it `of_new`. Both are asked for whenever the units are.
fn two_that_give_one_name<'a>(
    scratch: &'a Scratch,
    of_old: impl Fn() -> Option<Vec<Seen>> + 'a,
    of_new: impl Fn() -> Vec<Seen> + 'a,
) -> Closures<'a> {
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => {
            let views = of_old().into_iter().map(|list| ("late".to_owned(), list)).collect();
            let pack = Unit { makes: true, ..needs("pack", &["first"]) };
            value(json!([unit("first"), Unit { views, ..unit("old") }, pack]))
        }
        Question::Units(Some(_)) => {
            value(json!([Unit { views: [("late".to_owned(), of_new())].into(), ..needs("new", &["pack"]) }]))
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        let to = format!("{name}.txt");
        scratch.write(&to, name);
        with_path(done(name, vec![]), "text", &to)
    };
    Closures::new(vec![], answer, run)
}

fn of_first() -> Vec<Seen> {
    vec![Seen::Asked(Question::Output("first".to_owned(), "text".to_owned()))]
}

/// `old` gives the name from the start, and `new` once `pack` ended. The same list is no error, and another one is, in each run. In a
/// later run of the same engine `old` gives it no more, and `new` can give what it likes.
#[test]
fn two_units_that_give_one_name_two_lists_are_an_error_also_where_one_is_listed_later() {
    let scratch = Scratch::new();
    let (old, new) = (RefCell::new(Some(Vec::new())), RefCell::new(Vec::new()));
    let mut plugin = two_that_give_one_name(&scratch, || old.borrow().clone(), || new.borrow().clone());
    let mut engine = scratch.engine(&mut plugin);
    let mut run = || drive(&mut engine, &[], 4).map(|ends| ends.values().filter(|end| end.is_good()).count());
    assert_eq!(run().unwrap(), 4, "the same list");
    new.replace(of_first());
    for number in 0..2 {
        let why = run().expect_err("two lists").to_string();
        assert!(why.contains("old and new give two lists the name late"), "{number}: {why}");
    }
    old.replace(None);
    assert_eq!(run().unwrap(), 4, "`old` gives it no more");
    old.replace(Some(of_first()));
    assert_eq!(run().unwrap(), 4, "the same list again");
    old.replace(Some(Vec::new()));
    new.replace(Vec::new());
    assert_eq!(run().unwrap(), 4, "both give the list that they gave before");
}

/// The two give the same list, until the units of the project are asked for again once `pack` ran: `old` gives another one then, and
/// what `pack` makes is as it was.
#[test]
fn a_name_that_gets_another_list_at_the_end_of_the_run_is_an_error_where_another_unit_gives_it() {
    let scratch = Scratch::new();
    let is_listed = Cell::new(false);
    let of_old = || Some(if is_listed.get() { of_first() } else { Vec::new() });
    let of_new = || {
        is_listed.set(true);
        Vec::new()
    };
    let mut plugin = two_that_give_one_name(&scratch, of_old, of_new);
    let why = drive(&mut scratch.engine(&mut plugin), &[], 4).expect_err("two lists").to_string();
    assert!(why.contains("old and new give two lists the name late"), "{why}");
}

/// Answers that rest on the load of the project, of a plug-in that names no program that loads it. They count for one run: its end
/// does not ask for them again after a unit ran, and the next run asks for them anew, so what the plug-in says otherwise there
/// starts the unit.
#[test]
fn an_answer_on_a_load_without_a_program_is_asked_for_once_in_each_run() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let says_now = Cell::new("1");
    let load = || vec![Question::Load("project".to_owned())];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => layer(says_now.get(), &load()),
        Question::MayKeep(_) => layer("yes", &load()),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let asked = match name {
            "use" => vec![got(own("param", ""), says_now.get())],
            "other" => vec![Asked::Alone(file("in"))],
            _ => vec![],
        };
        let to = format!("{name}.txt");
        scratch.write(&to, name);
        with_path(done(name, asked), "text", &to)
    };
    let units = vec![unit("first"), needs("use", &["first"]), needs("other", &["first"])];
    let mut plugin = Closures::new(units, answer, run);
    // So `use` is decided while `other` runs.
    (plugin.takes, plugin.slowest) = (2, Some("other".to_owned()));
    (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
    let mut count = |starts: &[&str]| {
        plugin.asked.borrow_mut().clear();
        plugin.started.borrow_mut().clear();
        assert!(scratch.drive(&mut plugin).values().all(End::is_good));
        let started: Vec<String> = plugin.started.borrow().iter().flatten().map(|one| one.unit.clone()).collect();
        assert_eq!(started, starts);
        let asked = plugin.asked.borrow();
        let is_one = |asked: &Question| matches!(asked, Question::Own(..) | Question::MayKeep(_));
        asked.iter().filter(|(_, asked)| is_one(asked)).count()
    };
    let nothing_ran = count(&[]);
    assert!(nothing_ran > 0, "a new run asks for them");
    scratch.write("in", "2");
    assert_eq!(count(&["other"]), nothing_ran, "the end asks for none of them again");
    says_now.set("2");
    count(&["use"]);
}

/// `make` writes another `made.txt` after `use` was kept, and then it fails, or the run ends with an error there, as it does where
/// a host is interrupted. After a unit that failed the plug-in is asked as after each other one, and `use` runs in that run. An
/// error ends the run at once: the plug-in is asked nothing more, the run says nothing of `use`, and the next one runs it.
#[test]
fn a_run_asks_at_its_end_after_a_unit_that_failed_and_not_after_an_error() {
    for is_error in [false, true] {
        let scratch = Scratch::new();
        let is_slow = Cell::new(false);
        let plugin_of = |units: Vec<Unit>, goes_wrong: bool| {
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Own(..) => found(&made(&scratch)),
                _ => yes(asked),
            };
            let mut plugin = readers_by_an_answer(&scratch, units, (true, &is_slow), answer);
            let mut run = plugin.run;
            plugin.run = Box::new(move |name| match run(name) {
                // The engine asked nobody to run that one.
                ran if name == "make" && goes_wrong && is_error => Ran { unit: "nobody".to_owned(), ..ran },
                ran if name == "make" && goes_wrong => Ran { ended: Ended::Failed, outputs: BTreeMap::new(), ..ran },
                ran => ran,
            });
            plugin
        };
        let mut units = vec![unit("first"), needs("use", &["first"])];
        scratch.write("made.txt", "1");
        scratch.write("in", "2");
        let mut plugin = plugin_of(units.clone(), false);
        (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
        runs_nothing(&scratch, &mut plugin);
        units.push(needs("make", &["first"]));
        let mut plugin = plugin_of(units.clone(), true);
        let ends = drive(&mut scratch.engine(&mut plugin), &[], 4);
        let params = plugin.asked.borrow().iter().filter(|(_, asked)| *asked == own("param", "")).count();
        assert_eq!(scratch.read("made.txt"), "2", "{ends:?}");
        if is_error {
            assert!(ends.is_err(), "{ends:?}");
            assert_eq!((params, starts(&plugin, "use"), scratch.read("use.txt").as_str()), (1, 0, "used 1"));
        } else {
            let ends = ends.unwrap();
            assert!(matches!(ends["make"], End::Failed(..)), "{ends:?}");
            assert_eq!((starts(&plugin, "use"), scratch.read("use.txt").as_str()), (1, "used 2"), "{ends:?}");
        }
        let ends = scratch.drive(&mut plugin_of(units, false));
        assert!(ends.values().all(End::is_good), "{ends:?}");
        assert_eq!(scratch.read("use.txt"), "used 2", "{ends:?}");
    }
}

/// `make` writes another `made.txt` after `use` was kept, and `back` writes the one from before that again. The answer by which
/// `use` was kept is the same by the end, so it does not start.
#[test]
fn a_unit_whose_answer_is_the_same_again_by_the_end_does_not_run() {
    for how in [Says::Grounds, Says::Part, Says::Alone] {
        let scratch = Scratch::new();
        let is_slow = Cell::new(false);
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => says(how, &made(&scratch), &[file("made.txt")]),
            _ => yes(asked),
        };
        let units = vec![unit("first"), needs("use", &["first"])];
        let mut plugin = readers_by_an_answer(&scratch, units, (true, &is_slow), answer);
        let mut run = plugin.run;
        let files = &scratch;
        plugin.run = Box::new(move |name| {
            if name == "back" {
                files.write("made.txt", "1");
            }
            run(name)
        });
        scratch.write("made.txt", "1");
        scratch.write("in", "2");
        (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
        plugin.units.extend([needs("make", &["first"]), needs("back", &["make"])]);
        plugin.started.borrow_mut().clear();
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let count = ["make", "back", "use"].map(|unit| starts(&plugin, unit));
        assert_eq!((count, scratch.read("made.txt").as_str()), ([1, 1, 0], "1"), "{how:?}: {ends:?}");
        assert_eq!(later, BTreeMap::new(), "{how:?}: {ends:?}");
    }
}

/// `one` and `other` each copy the text of the other one with a letter more, and the param of each is that text. So each run of
/// one gives the other another answer, and it never ends by itself. Both were kept until `one` has to run. Then each starts
/// twice at most, and the run says of each that has not what is there in the end that the next run starts it.
#[test]
fn two_units_that_change_each_others_answers_end_and_are_said() {
    for how in [Says::Grounds, Says::Part, Says::Alone] {
        let scratch = Scratch::new();
        let text = |name: &str| fs::read_to_string(scratch.path(&format!("{name}.txt"))).unwrap_or_default();
        let of = |name: &str| if name == "one" { "other" } else { "one" };
        let grows = Cell::new(false);
        let run = |name: &str| {
            if name == "first" {
                return done(name, Vec::new());
            }
            let (read, to) = (text(of(name)), format!("{name}.txt"));
            scratch.write(&to, &if grows.get() { format!("{read}x") } else { "x".to_owned() });
            let param = got(own("param", name), &read);
            let asked = if name == "one" { vec![param, Asked::Alone(file("in"))] } else { vec![param] };
            with_path(done(name, asked), "text", &to)
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(_, name) => says(how, &text(of(name)), &[file(&format!("{}.txt", of(name)))]),
            _ => yes(asked),
        };
        let units = vec![unit("first"), needs("one", &["first"]), needs("other", &["first"])];
        let mut plugin = Closures::new(units, answer, run);
        scratch.write("in", "1");
        (0..3).for_each(|_| drop(scratch.drive(&mut plugin)));
        runs_nothing(&scratch, &mut plugin);
        grows.set(true);
        scratch.write("in", "2");
        plugin.started.borrow_mut().clear();
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let count = ["one", "other"].map(|unit| starts(&plugin, unit));
        let texts = ["one", "other"].map(text);
        println!("{how:?}: {count:?}, {texts:?}, {later:?}");
        assert!(count.iter().all(|count| (1..=2).contains(count)), "{how:?}, {count:?}: {ends:?}");
        for name in ["one", "other"] {
            let has_it = text(name) == format!("{}x", text(of(name)));
            assert_eq!(later.contains_key(name), !has_it, "{how:?}, {name}, {texts:?}: {later:?}");
        }
        assert!(!later.is_empty(), "{how:?}: no order of the two is right");
    }
}

/// `one` rests on `made.txt` and on what `other` makes, and nobody says so; `other` needs `one`. `one` is kept or put back and
/// `other` is kept, and after that `make` writes another `made.txt`. So `one` runs, `other` after it, and by the end
/// `one` has not what is there. It does not start for that again, and the run says that the next one starts it.
#[test]
fn a_unit_that_changes_what_it_rests_on_itself_is_said_however_it_came_to_run() {
    for is_put_back in [false, true] {
        let scratch = Scratch::new();
        let there = |path: &str| fs::read_to_string(scratch.path(path)).unwrap_or_default();
        let first_word = |text: String| text.split(' ').next().unwrap_or_default().to_owned();
        let now = |name: &str| match name {
            "one" => format!("{} {}", there("made.txt"), there("other.txt")),
            _ => first_word(there("one.txt")),
        };
        let run = |name: &str| match name {
            "one" | "other" => {
                let (text, to) = (now(name), format!("{name}.txt"));
                scratch.write(&to, &text);
                with_path(done(name, vec![got(own("param", name), &text)]), "text", &to)
            }
            "make" => {
                scratch.write("made.txt", "2");
                with_path(done(name, Vec::new()), "text", "made.txt")
            }
            _ => done(name, Vec::new()),
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(_, name) => found(&now(name)),
            _ => yes(asked),
        };
        let units = vec![unit("first"), needs("one", &["first"]), needs("other", &["one"])];
        let mut plugin = Closures::new(units, answer, run);
        scratch.write("made.txt", "1");
        (0..4).for_each(|_| drop(scratch.drive(&mut plugin)));
        runs_nothing(&scratch, &mut plugin);
        plugin.units.push(needs("make", &["first"]));
        if is_put_back {
            fs::remove_file(scratch.path("one.txt")).unwrap();
        }
        plugin.started.borrow_mut().clear();
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let count = ["one", "other", "make"].map(|unit| starts(&plugin, unit));
        assert_eq!(
            (count, there("one.txt").as_str(), there("other.txt").as_str()),
            ([1, 1, 1], "2 1", "2"),
            "{ends:?}"
        );
        is_for_the_next_run(&scratch, &mut plugin, "one", &own("param", "one"), &later);
        assert_eq!((there("one.txt").as_str(), there("other.txt").as_str()), ("2 2", "2"), "put back: {is_put_back}");
    }
}

/// `late` runs, and is decided again in that run and kept, since `make` wrote where its answer rests and the answer is the
/// same. After that only one unit does something, `then`, and that makes the answer another one: the plug-in had named only a
/// part of what it rests on. The end of `late` itself was before it was decided again.
#[test]
fn a_unit_that_ran_and_was_kept_after_that_is_asked_for_where_one_other_ran_since() {
    let scratch = Scratch::new();
    let there = |path: &str| fs::read_to_string(scratch.path(path)).unwrap_or_default();
    let run = |name: &str| match name {
        "late" => {
            scratch.write("late.txt", &format!("used {}", there("then.txt")));
            let asked = vec![got(own("param", ""), &there("then.txt")), Asked::Alone(file("in"))];
            with_path(done(name, asked), "text", "late.txt")
        }
        "make" => {
            scratch.write("made.txt", &there("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "made.txt")
        }
        "then" => {
            scratch.write("then.txt", &there("made.txt"));
            with_path(done(name, Vec::new()), "text", "then.txt")
        }
        "slow" => done(name, vec![Asked::Alone(file("in"))]),
        _ => done(name, Vec::new()),
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => says(Says::Part, &there("then.txt"), &[file("made.txt")]),
        Question::MayKeep(name) if name == "then" => found(&there("made.txt")),
        _ => yes(asked),
    };
    let mut units =
        vec![unit("first"), needs("late", &["first"]), needs("slow", &["first"]), needs("then", &["first"])];
    units.push(needs("make", &["slow"]));
    let mut plugin = Closures::new(units, answer, run);
    // So `late` ends and `then` is decided while `slow` runs, and `make` comes after that.
    (plugin.takes, plugin.slowest) = (2, Some("slow".to_owned()));
    scratch.write("in", "1");
    (0..4).for_each(|_| drop(scratch.drive(&mut plugin)));
    runs_nothing(&scratch, &mut plugin);
    scratch.write("in", "2");
    plugin.started.borrow_mut().clear();
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    let count = ["late", "slow", "then", "make"].map(|unit| starts(&plugin, unit));
    assert_eq!(scratch.read("then.txt"), "2", "{ends:?}");
    assert_eq!(scratch.read("late.txt"), "used 2", "{count:?}, {later:?}: {ends:?}");
    assert_eq!((count, later), ([2, 1, 1, 1], BTreeMap::new()), "{ends:?}");
}

/// `asks` says of its run what the plug-in said to it, and `writes` ends after it. Where the plug-in can't say that any more,
/// nobody knows whether it is so: each run says that the next one starts `asks`. Where its run did not know it either, that
/// is no news, and the next run starts it for that.
#[test]
fn a_unit_whose_answer_nobody_knows_at_the_end_is_for_the_next_run() {
    for (then, is_said) in [(Answer::Found("x".to_owned()), true), (Answer::Unknown, false)] {
        let scratch = Scratch::new();
        let run = |name: &str| {
            sleep(Duration::from_millis(if name == "writes" { 60 } else { 0 }));
            done(name, if name == "asks" { vec![Asked::Got(own("k", "v"), then.clone())] } else { Vec::new() })
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => Given::Answer(Answer::Unknown),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(vec![unit("first"), unit("asks"), needs("writes", &["first"])], answer, run);
        for turn in 0..2 {
            plugin.started.borrow_mut().clear();
            let (ends, later) = drive_and_later(&scratch, &mut plugin);
            assert!(ends.values().all(End::is_good), "{ends:?}");
            assert_eq!(starts(&plugin, "asks"), 1, "{then:?}, run {turn}: {ends:?}");
            // In the second run `writes` is kept, so nothing ends after `asks`.
            let is_new = is_said && turn == 0;
            let is_it = matches!(later.get("asks"), Some(Why::Changed { now: Answer::Unknown, .. }));
            assert_eq!((is_it, later.len()), (is_new, usize::from(is_new)), "{then:?}, run {turn}: {later:?}");
        }
    }
}

/// `looks` asks as somebody who sees `made.txt`, which `writes` makes in the same run, and its run says itself what it was
/// told. `other` asks the same as somebody who sees the same all the time, so the engine has the answer for all: that it
/// depends on who asks. That is no answer for `looks`. What its asker is told is another one by the end, so the run says that
/// the next one starts it.
#[test]
fn a_unit_whose_asker_is_told_something_else_by_the_end_is_for_the_next_run() {
    let scratch = Scratch::new();
    let question = own("sees", "it");
    let run = |name: &str| match name {
        "looks" => {
            scratch.write("looks.txt", &made(&scratch));
            with_path(done(name, vec![got(question.clone(), &made(&scratch))]), "text", "looks.txt")
        }
        "other" => done(name, vec![got(question.clone(), "the same")]),
        "writes" => {
            scratch.write("made.txt", "new");
            with_path(done(name, Vec::new()), "text", "made.txt")
        }
        _ => done(name, Vec::new()),
    };
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
        (Question::Own(..), None) => {
            let (answer, rests_on) = (Some(Answer::Found("x".to_owned())), vec![file("rules.txt")]);
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        (Question::Own(..), Some("L")) => found(&made(&scratch)),
        (Question::Own(..), Some(_)) => found("the same"),
        _ => yes(asked),
    };
    let other = Unit { standpoint: Some(own("view", "O")), ..asker("other", "O") };
    let units = vec![unit("first"), asker("looks", "L"), other, needs("writes", &["first"])];
    let mut plugin = Closures::new(units, answer, run);
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!((starts(&plugin, "looks"), starts(&plugin, "other")), (1, 1), "{ends:?}");
    is_for_the_next_run(&scratch, &mut plugin, "looks", &question, &later);
    assert_eq!(scratch.read("looks.txt"), "new");
}

/// `looks` asks as somebody whose standpoint is what `sees/it.txt` holds, and `writes` changes that in the same run. For all
/// together the plug-in says the same before and after, and that it depends on who asks. That spares the asker of `looks` no
/// question, since its standpoint is another one by the end: it is told something else, and the next run starts `looks`.
#[test]
fn an_answer_for_all_spares_nothing_where_the_standpoint_is_another_one_by_the_end() {
    let scratch = Scratch::new();
    // Each in a directory in which `looks` writes nothing, so that the engine can tell that its run changed neither.
    scratch.write("sees/it.txt", "old");
    scratch.write("rules/all.txt", "x");
    let seen = || scratch.read("sees/it.txt");
    let run = |name: &str| match name {
        "looks" => {
            scratch.write("looks.txt", &seen());
            with_path(done(name, vec![got(own("sees", "it"), &seen())]), "text", "looks.txt")
        }
        "writes" => {
            scratch.write("sees/it.txt", "new");
            with_path(done(name, Vec::new()), "text", "sees/it.txt")
        }
        _ => done(name, Vec::new()),
    };
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), _) if kind == "view" => layer(&seen(), &[file("sees/it.txt")]),
        (Question::Own(..), None) => {
            let (answer, rests_on) = (Some(Answer::Found("x".to_owned())), vec![file("rules/all.txt")]);
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        (Question::Own(..), Some(_)) => found(&seen()),
        _ => yes(asked),
    };
    let looks = Unit { standpoint: Some(own("view", "L")), ..asker("looks", "L") };
    let mut plugin = Closures::new(vec![looks, unit("first"), needs("writes", &["first"])], answer, run);
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert_eq!((starts(&plugin, "looks"), starts(&plugin, "writes")), (1, 1), "{ends:?}");
    is_for_the_next_run(&scratch, &mut plugin, "looks", &own("sees", "it"), &later);
    assert_eq!(scratch.read("looks.txt"), "new");
}

/// `lists` runs and takes each table in `data`. After its end `counts` is kept, for which the plug-in says once more which
/// tables there are, and the engine puts the output of `table` back beside them. No unit ends after that. What the plug-in
/// said for `counts` is from before, so it is asked again at the end. The run says that the next one starts `lists`, which ran
/// already, and `counts`, which was kept by the old answer, runs in this one.
#[test]
fn an_answer_from_before_an_output_was_put_back_does_not_serve_at_the_end() {
    let scratch = Scratch::new();
    let tables = || {
        let all = names(&scratch.path("data"));
        all.into_iter().filter(|name| name.ends_with(".csv")).collect::<Vec<_>>().join(" ")
    };
    let taken = || own("tables", "data");
    let run = |name: &str| match name {
        "lists" => {
            scratch.write("lists.txt", &tables());
            with_path(done(name, vec![Asked::Alone(file("why")), got(taken(), &tables())]), "text", "lists.txt")
        }
        "first" => done(name, vec![Asked::Alone(file("why"))]),
        "counts" => done(name, vec![got(taken(), &tables())]),
        _ => {
            scratch.write("data/new.csv", "1");
            with_path(done(name, Vec::new()), "text", "data/new.csv")
        }
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => found(&tables()),
        _ => yes(asked),
    };
    let units = vec![unit("lists"), unit("first"), needs("counts", &["first"]), needs("table", &["first"])];
    let mut plugin = Closures::new(units, answer, run);
    let settle = |plugin: &mut Closures, wanted: &[&str]| {
        let wanted: Vec<String> = wanted.iter().map(|one| (*one).to_owned()).collect();
        drive(&mut scratch.engine(plugin), &wanted, 4).unwrap()
    };
    scratch.write("data/old.csv", "1");
    scratch.write("why", "1");
    settle(&mut plugin, &["table"]);
    fs::remove_file(scratch.path("data/new.csv")).unwrap();
    settle(&mut plugin, &["lists", "counts"]);
    scratch.write("why", "2");
    plugin.started.borrow_mut().clear();
    plugin.without_run.borrow_mut().clear();
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    let was_kept = plugin.without_run.borrow().iter().any(|(_, one)| one.unit == "counts" && one.end == KEPT);
    assert!(was_kept, "it was kept before, or this shows nothing: {ends:?}");
    assert!(ran_for(&ends["counts"], &taken()), "{ends:?}");
    assert_eq!(ends["table"], RESTORED, "{ends:?}");
    assert_eq!(tables(), "new.csv old.csv");
    assert_eq!((starts(&plugin, "lists"), later.len()), (1, 1), "{ends:?}, {later:?}");
    assert!(matches!(&later["lists"], Why::Changed { question, .. } if *question == taken()), "{later:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!((starts(&plugin, "lists"), scratch.read("lists.txt")), (2, tables()), "{ends:?}");
}

/// Two units read each other by an answer that says nothing of what it rests on, and all that they can make is in the store. A run puts
/// back an earlier result of each and starts none, and the answer of one is another one after that. The run says so, and not that this
/// one had run.
#[test]
fn of_a_unit_that_took_an_earlier_result_no_run_says_that_it_had_run() {
    static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    let names = ["left of two", "right of two"].map(str::to_owned);
    let scratch = Scratch::new();
    let other = |name: &str| if name == names[0] { &names[1] } else { &names[0] };
    let sees = |name: &str| fs::read_to_string(scratch.path(other(name))).unwrap_or_default();
    // The right one writes what it sees, and the left one the other of the two, so they never come to rest.
    let makes = |name: &str| if (sees(name) == "1") == (name == names[0]) { "0" } else { "1" };
    let run = |name: &str| {
        let saw = sees(name);
        scratch.write(name, makes(name));
        with_path(done(name, vec![got(own("sees", name), &saw)]), "text", name)
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(_, name) => says(Says::Alone, &sees(name), &[]),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(names.iter().map(|name| unit(name)).collect(), answer, run);
    for value in ["0", "1"] {
        for name in &names {
            scratch.write(other(name), value);
            drive(&mut scratch.engine(&mut plugin), std::slice::from_ref(name), 2).unwrap();
        }
    }
    names.iter().for_each(|name| scratch.write(name, "0"));
    plugin.started.borrow_mut().clear();
    TOLD.lock().unwrap().clear();
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    let started: usize = names.iter().map(|name| starts(&plugin, name)).sum();
    assert!(
        started == 0 && later.len() == 1,
        "both are put back and one is out of date, or this shows nothing: {ends:?} {later:?}"
    );
    let is_of_it = |line: &String| names.iter().any(|name| line.starts_with(&format!("{name}: ")));
    let told: Vec<String> = TOLD.lock().unwrap().iter().filter(|line| is_of_it(line)).cloned().collect();
    let name = later.keys().next().unwrap();
    let asked = format!("{{\"own\":[\"sees\",\"{name}\"]}}");
    let wanted = "changed after its earlier result was taken, and this run does not decide about it again: the next run starts it";
    assert_eq!(told, [format!("{name}: {asked} {wanted}")]);
}
