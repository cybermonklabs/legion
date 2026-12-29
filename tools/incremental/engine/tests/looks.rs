//! How often the engine looks at the project and works something out, and what a look that is used again must not hide.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Answer, Asked, Complete, Full, Given, Question, Unit, Verdict, Why};
use serde_json::json;
use std::cell::Cell;
use std::thread::sleep;
use std::time::Duration;

/// Long enough that what was written before has an older time than what comes now.
fn later() {
    sleep(Duration::from_millis(60));
}

const FILES: usize = 40;
const UNITS: usize = 8;

/// Units one behind the other, each of which reads the same files.
fn chain(scratch: &Scratch) -> Vec<Unit> {
    for file in 0..FILES {
        scratch.write(&format!("lib/{file}.py"), "same");
    }
    let name = |place: usize| format!("u{place}");
    let one = |place: usize| match place {
        0 => unit(&name(0)),
        _ => needs(&name(place), &[&name(place - 1)]),
    };
    (0..UNITS).map(one).collect()
}

fn reads_all(scratch: &Scratch, name: &str) -> incremental::message::Ran {
    let out = format!("out/{name}");
    scratch.write(&out, name);
    let asked = (0..FILES).map(|file| Asked::Alone(common::file(&format!("lib/{file}.py"))));
    with_path(done(name, asked.collect()), "text", &out)
}

/// With nothing changed, an answer that the engine found for one turn serves the later ones: what it does again is only to
/// see that the outputs of a unit are in their places. (Pivot's 32 stages asked for the answers about 8,320 paths 245,791
/// times in 15 turns, which took 390 ms.)
#[test]
fn an_answer_about_a_file_is_worked_out_once_however_many_turns_need_it() {
    let scratch = Scratch::new();
    let units = chain(&scratch);
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    assert_eq!(engine.looked_again(), 0, "a path was looked at again");
    let again = engine.answered_again();
    assert!(again <= 2 * UNITS, "{again} answers were asked for again, for {FILES} files and {UNITS} outputs");
}

/// While a unit runs, the units that need nothing of it are decided in turns too. No unit ends between those turns, so a look
/// of one of them serves the next.
#[test]
fn while_a_unit_runs_a_path_is_looked_at_once_until_a_unit_ends() {
    let scratch = Scratch::new();
    let mut units = chain(&scratch);
    units.push(unit("w"));
    let mut plugin = Closures::new(units.clone(), |_, asked| yes(asked), |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    engine.share_looks();
    engine.hold(&[unit("w")]).unwrap();
    engine.start(vec![("w".to_owned(), Why::NoRecord)]).unwrap();
    let before = engine.looked_again();
    for one in &units[..UNITS] {
        let verdicts = engine.hold(std::slice::from_ref(one)).unwrap();
        assert!(matches!(verdicts[..], [Verdict::Keep { .. }]), "{verdicts:?}");
        engine.settle(&one.unit);
    }
    // The files once more after `w` started, and not once more for each unit.
    let again = engine.looked_again() - before;
    assert!(again <= FILES, "{again} looks at {FILES} files that were looked at before");
}

/// Every file that a result names is looked at before the first decision. A unit that runs after that can write any of them,
/// also one of which it says nothing.
#[test]
fn a_file_that_a_unit_writes_after_all_files_were_looked_at() {
    for written in ["out/b", "shared"] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        scratch.write("shared", "old");
        let writes = Cell::new(false);
        let run = |name: &str| {
            if name == "b" {
                scratch.write("out/b", "text");
                return with_path(done(name, vec![Asked::Alone(file("shared"))]), "text", "out/b");
            }
            if writes.get() {
                scratch.write(written, "another text");
            }
            done(name, vec![Asked::Alone(file("in"))])
        };
        let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], |_, asked| yes(asked), run);
        scratch.drive(&mut plugin);
        later();
        assert!(scratch.drive(&mut plugin).values().all(|end| *end == KEPT));
        writes.set(true);
        scratch.write("in", "2");
        later();
        let ends = scratch.drive(&mut plugin);
        assert!(ran_for(&ends["a"], &file("in")), "{ends:?}");
        match written {
            "shared" => assert!(ran_for(&ends["b"], &file("shared")), "{ends:?}"),
            _ => assert!(matches!(ends["b"], End::Restored(_)), "{ends:?}"),
        }
        assert_eq!(scratch.read("out/b"), "text");
    }
}

/// Which units a unit makes can be a layer over a file. `m` is decided after `in` was looked at for `a`, and `in` is edited
/// between the two. The plug-in then lists the units by the new file. That list must not be kept with the old content: once
/// `in` has its old content again, the units are those of the old one.
#[test]
fn the_units_that_a_unit_makes_are_not_kept_with_a_look_from_before_an_edit() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let (edits, is_layer) = (Cell::new(false), Cell::new(false));
    let made = |text: &str| json!([unit(&format!("x{text}"))]);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::MayKeep(name) if name == "m" && edits.replace(false) => {
            scratch.write("in", "2");
            later();
            yes(asked)
        }
        Question::Units(Some(_)) if is_layer.get() => Given::Full(Full {
            value: Some(made(&scratch.read("in"))),
            rests_on: vec![file("in")],
            complete: Complete::Yes,
            ..full()
        }),
        Question::Units(Some(_)) => value(made(&scratch.read("in"))),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let out = format!("{name}.out");
        scratch.write(&out, name);
        let asked = if name == "a" { vec![Asked::Alone(file("in"))] } else { Vec::new() };
        with_path(done(name, asked), "text", &out)
    };
    let units = vec![unit("a"), Unit { makes: true, ..needs("m", &["a"]) }];
    let mut plugin = Closures::new(units, answer, run);
    // Both `x1` and `x2` have a record, so nothing runs later and the units are not listed a second time.
    for text in ["2", "1", "1"] {
        scratch.write("in", text);
        scratch.drive(&mut plugin);
    }
    later();
    edits.set(true);
    is_layer.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(!edits.get() && ends.values().all(|end| *end == KEPT), "{ends:?}");
    scratch.write("in", "1");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.contains_key("x1") && !ends.contains_key("x2"), "`in` is 1, and the units are {ends:?}");
}

/// The answer for all goes into a record when it is written, which can be after another unit was decided. `k` is decided
/// after `u` ran, and the engine looks at `who` for it. `who` is edited after that look and before the plug-in gives the
/// answer for all, which is then of the new `who`, while `u` ran with the old one. The two do not belong together: with
/// both in one record the asker would never be asked again, and `u` would be kept with what it made from the old `who`.
#[test]
fn the_answer_for_all_is_not_kept_with_a_look_from_before_an_edit() {
    let scratch = Scratch::new();
    scratch.write("who", "x");
    scratch.write("src", "1");
    let edits = Cell::new(false);
    let answer = |asker: Option<&str>, asked: &Question| match (asked, asker) {
        (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
        (Question::Own(..), None) => {
            if edits.replace(false) {
                scratch.write("who", "y");
                later();
            }
            let answer = Some(Answer::Found(scratch.read("who")));
            let rests_on = vec![file("who")];
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        (Question::Own(..), Some(_)) => found(&scratch.read("who")),
        _ => yes(asked),
    };
    let runs_u = Cell::new(0);
    let run = |name: &str| {
        if name == "k" {
            scratch.write("k.out", "k");
            return with_path(done(name, vec![Asked::Alone(file("who"))]), "text", "k.out");
        }
        runs_u.set(runs_u.get() + 1);
        // The edit comes in the second run of `u`, when the record of `k` holds.
        edits.set(runs_u.get() == 2);
        let (who, src) = (scratch.read("who"), scratch.read("src"));
        scratch.write("u.out", &format!("{who}{src}"));
        // Each run asks something that nobody asked before, so no layer has its answer for all.
        with_path(done(name, vec![got(own("who gives", &src), &who), Asked::Alone(file("src"))]), "text", "u.out")
    };
    let u = Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") };
    let mut plugin = Closures::new(vec![u, needs("k", &["u"])], answer, run);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    later();
    scratch.write("src", "2");
    later();
    let ends = scratch.drive(&mut plugin);
    assert!(!edits.get() && matches!(ends["u"], End::Ran(..)) && ends["k"] == KEPT, "{ends:?}");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("u.out"), "y2", "{ends:?}");
}

/// Whose output a unit turned out to read is worked out once for each question, and not once more for each unit that makes
/// others or for a second listing.
#[test]
fn whose_output_a_question_falls_on_is_worked_out_once() {
    let scratch = Scratch::new();
    let mut units = chain(&scratch);
    for (place, unit) in units.iter_mut().enumerate() {
        unit.makes = place % 2 == 0;
    }
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(of)) => value(json!([unit(&format!("of {of}"))])),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(units, answer, |name| reads_all(&scratch, name));
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.len() == UNITS + UNITS / 2 && ends.values().all(|end| *end == KEPT), "{ends:?}");
    assert_eq!(engine.compared(), FILES);
}

/// What [`incremental::reads::Reads`] keeps from one listing to the next gives what a comparison of each path with each
/// output gives, also where a later listing brings outputs at other paths.
#[test]
fn what_was_worked_out_of_whose_output_is_read_is_as_if_each_path_were_compared_anew() {
    let scratch = Scratch::new();
    let outputs = [("a", "out/a"), ("b", "out/dir/b"), ("c", "c"), ("d", "out/dir"), ("e", "x/y/z/e"), ("f", "outer")];
    let dir = |path: &str| Question::Dir(path.to_owned());
    let asked = vec![
        file("out/a"),
        file("out/a/in/it"),
        file("out/dir/b"),
        file("out/dir/other"),
        file("./c"),
        file("out/../c"),
        file("outer/part"),
        file("ou"),
        Question::Link("x/y".to_owned()),
        dir("out"),
        dir("out/dir"),
        dir("x"),
        dir(""),
        dir("nothing"),
        Question::Tree("x/y".to_owned()),
        Question::DirWithout("out".to_owned(), vec!["a".to_owned()]),
        Question::OthersIn("out/dir".to_owned(), vec!["b".to_owned()]),
        file(&scratch.path("out/a").display().to_string()),
        own("kind", "of"),
    ];
    let mut plugin = Closures::new(
        outputs.iter().map(|(name, _)| unit(name)).chain((0..asked.len()).map(|n| unit(&format!("r{n}")))).collect(),
        |_, asked| yes(asked),
        |name| match name.strip_prefix('r') {
            Some(number) => {
                let question = asked[number.parse::<usize>().unwrap()].clone();
                let asked =
                    if matches!(question, Question::Own(..)) { got(question, "") } else { Asked::Alone(question) };
                done(name, vec![asked])
            }
            None => {
                let out = outputs.iter().find(|(one, _)| *one == name).unwrap().1;
                if name == "d" {
                    std::fs::create_dir_all(scratch.path(out)).unwrap()
                } else {
                    scratch.write(out, name)
                }
                with_path(done(name, Vec::new()), "text", out)
            }
        },
    );
    // Two units that make the same path cannot both have a result in one run, and here `d` is above `b`.
    for wanted in outputs.iter().map(|(name, _)| (*name).to_owned()).chain((0..asked.len()).map(|n| format!("r{n}"))) {
        drive(&mut scratch.engine(&mut plugin), &[wanted], 1).unwrap();
    }
    let readers: Vec<Unit> = (0..asked.len()).map(|n| unit(&format!("r{n}"))).collect();
    let want = |makers: &[(&str, &str)]| {
        let mut want = std::collections::BTreeMap::new();
        for (number, question) in asked.iter().enumerate() {
            let (path, below) = match question {
                Question::File(path) | Question::Link(path) => (path, false),
                Question::Dir(path)
                | Question::DirWithout(path, _)
                | Question::OthersIn(path, _)
                | Question::Tree(path) => (path, true),
                _ => continue,
            };
            let path = scratch.path("").join(path);
            let falls = |out: &std::path::Path| path.starts_with(out) || below && out.starts_with(&path);
            let of = makers.iter().filter(|(_, out)| falls(&scratch.path(out))).map(|(name, _)| (*name).to_owned());
            let of: std::collections::BTreeSet<String> = of.collect();
            if !of.is_empty() {
                want.insert(format!("r{number}"), of);
            }
        }
        want
    };
    let mut engine = scratch.engine(&mut plugin);
    for count in [2, 3, 6, 6] {
        let makers = outputs[..count].iter().map(|(name, _)| *name);
        assert_eq!(engine.reads(&readers, makers), want(&outputs[..count]), "with {count} outputs");
    }
    assert!(want(&outputs).len() > 10, "{:?}", want(&outputs));
}
