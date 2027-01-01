//! Two runs in one project at the same time. The plug-in says which units another run works on, and here the closures play
//! that run: what they do in `claim` or `run` happens between a decision of the engine and what it does with it.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::Error;
use incremental::drive::{End, drive};
use incremental::message::{Answer, Asked, Claim, Ended, Given, Own, Question, Ran, Use, Why};
use serde_json::json;
use std::cell::{Cell, RefCell};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::time::{Duration, Instant, SystemTime};

/// `a` copies `in.a` to `out.a`, and `b` copies `in.b` with what `a` made.
fn asks(_: Option<&str>, asked: &Question) -> Given {
    match asked {
        Question::Asks(name) if name == "b" => {
            value(json!({"asks": [file("in.b"), {"output": ["a", "text"]}], "complete": true}))
        }
        Question::Asks(name) => value(json!({"asks": [file(&format!("in.{name}"))], "complete": true})),
        _ => yes(asked),
    }
}

fn makes(scratch: &Scratch, name: &str) -> Ran {
    let own = file(&format!("in.{name}"));
    if name == "b" {
        scratch.write("out.b", &format!("{} {}", scratch.read("in.b"), scratch.read("out.a")));
        let of_a = Question::Output("a".to_owned(), "text".to_owned());
        return with_path(done("b", vec![Asked::Alone(own), Asked::Alone(of_a)]), "text", "out.b");
    }
    scratch.write(&format!("out.{name}"), &scratch.read(&format!("in.{name}")));
    with_path(done(name, vec![Asked::Alone(own)]), "text", &format!("out.{name}"))
}

fn again(unit: &str) -> Ran {
    Ran { ended: Ended::Again, ..done(unit, Vec::new()) }
}

fn project() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("in.a", "a1");
    scratch.write("in.b", "b1");
    scratch
}

/// What a whole other run does meanwhile, with its own engine on the same store.
fn other_run(scratch: &Scratch) -> BTreeMap<String, End> {
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], asks, |name| makes(scratch, name));
    scratch.drive(&mut plugin)
}

fn ran(ends: &BTreeMap<String, End>) -> Vec<&str> {
    ends.iter().filter(|(_, end)| matches!(end, End::Ran(..))).map(|(unit, _)| unit.as_str()).collect()
}

/// The second run decided that each unit has to run, and the first one made them all before it could start. It takes the
/// records that came since, and runs nothing.
#[test]
fn a_unit_that_another_run_made_meanwhile_is_kept() {
    let scratch = project();
    let (is_first, runs) = (Cell::new(true), RefCell::new(Vec::new()));
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], asks, |name| {
        if is_first.replace(false) {
            other_run(&scratch);
            return again(name);
        }
        runs.borrow_mut().push(name.to_owned());
        makes(&scratch, name)
    });
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends, BTreeMap::from([("a".to_owned(), KEPT), ("b".to_owned(), KEPT)]));
    drop(plugin);
    assert_eq!(runs.into_inner(), Vec::<String>::new());
}

/// Nobody made the unit, but somebody edited its input while it waited. It runs, and its record has the new content.
#[test]
fn a_unit_that_waited_runs_with_an_input_that_was_edited_meanwhile() {
    let scratch = project();
    let count = Cell::new(0);
    let mut plugin = Closures::new(vec![unit("a")], asks, |name| {
        count.set(count.get() + 1);
        if count.get() == 1 {
            scratch.write("in.a", "edited");
            return again(name);
        }
        makes(&scratch, name)
    });
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ran(&ends), ["a"]);
    assert_eq!((count.get(), scratch.read("out.a").as_str()), (2, "edited"));
    let mut plugin =
        Closures::new(vec![unit("a")], asks, |name| panic!("{name} ran again: its record is not complete"));
    assert_eq!(scratch.drive(&mut plugin)["a"], KEPT);
}

/// A unit that would be kept is claimed, and is not given out by what was seen before the claim.
#[test]
fn a_unit_that_would_be_kept_is_decided_again_where_another_run_was_there() {
    let scratch = project();
    other_run(&scratch);
    let is_first = Cell::new(true);
    let mut plugin = Closures::new(vec![unit("a")], asks, |name| makes(&scratch, name));
    plugin.claim = Some(Box::new(|_, _| {
        if is_first.replace(false) {
            scratch.write("in.a", "a2");
            return Claim::Again;
        }
        Claim::Mine
    }));
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["a"], &file("in.a")), "{ends:?}");
    assert_eq!(scratch.read("out.a"), "a2");
}

/// The dangerous one: `a` was kept before another run made it anew, and only `b` is asked again. What was found for `a` no
/// longer counts, although nobody asked about `a` again: both are decided anew.
#[test]
fn a_unit_that_was_kept_before_another_run_made_it_anew_is_decided_again_with_the_one_behind_it() {
    let scratch = project();
    other_run(&scratch);
    let is_first = Cell::new(true);
    let said = RefCell::new(Vec::new());
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], asks, |name| {
        panic!("{name} ran, and the other run made it")
    });
    plugin.claim = Some(Box::new(|name, what| {
        said.borrow_mut().push(format!("{name} {what:?}"));
        if name == "b" && is_first.replace(false) {
            scratch.write("in.a", "a2");
            assert_eq!(ran(&other_run(&scratch)), ["a", "b"]);
            return Claim::Again;
        }
        Claim::Mine
    }));
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends, BTreeMap::from([("a".to_owned(), KEPT), ("b".to_owned(), KEPT)]));
    drop(plugin);
    assert_eq!(said.into_inner(), ["a Keep", "b Keep", "a Keep", "b Keep"], "`a` was not decided a second time");
    assert_eq!(scratch.read("out.b"), "b1 a2");
}

/// The other run made `a` anew in a way that this one does not know, and this one would put its own result over that. So its
/// plug-in lists `a` no more. What lies there stays, `b` runs with it, and `a` keeps the end that it had. A wanted unit that
/// the plug-in does not say this of has to be there.
#[test]
fn a_unit_that_is_left_to_another_run_keeps_its_end() {
    for leaves in [true, false] {
        let scratch = project();
        let (is_first, is_left, runs) = (Cell::new(true), Cell::new(false), RefCell::new(Vec::new()));
        let answer = |asker: Option<&str>, asked: &Question| match asked {
            Question::Units(None) if is_left.get() => value(json!([unit("b")])),
            Question::Asks(name) if name == "b" => {
                value(json!({"asks": [file("in.b"), file("out.a")], "complete": true}))
            }
            _ => asks(asker, asked),
        };
        let run = |name: &str| {
            if name == "a" {
                return makes(&scratch, name);
            }
            if is_first.replace(false) {
                scratch.write("out.a", "of another run");
                is_left.set(true);
                return again(name);
            }
            runs.borrow_mut().push(scratch.read("out.a"));
            scratch.write("out.b", "b");
            let read = [file("in.b"), file("out.a")].map(Asked::Alone).to_vec();
            with_path(done(name, read), "text", "out.b")
        };
        let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], answer, run);
        plugin.leaves = if leaves { vec!["a"] } else { Vec::new() };
        let ends = drive(&mut scratch.engine(&mut plugin), &["a".to_owned(), "b".to_owned()], 1);
        drop(plugin);
        assert_eq!(
            (runs.into_inner(), scratch.read("out.a").as_str()),
            (vec!["of another run".to_owned()], "of another run")
        );
        match ends {
            Ok(ends) => assert!(leaves && ran(&ends) == ["a", "b"], "{ends:?}"),
            Err(error) => assert!(!leaves && error.to_string() == "there is no unit a", "{error}"),
        }
    }
}

/// The same where the units are asked for again in the pass that settled `a`, because something ran in it.
#[test]
fn a_unit_that_is_left_to_another_run_in_the_pass_that_ran_it_keeps_its_end() {
    for leaves in [true, false] {
        let scratch = project();
        let is_left = Cell::new(false);
        let answer = |asker: Option<&str>, asked: &Question| match asked {
            Question::Units(None) if is_left.get() => value(json!([unit("b")])),
            _ => asks(asker, asked),
        };
        let run = |name: &str| {
            if name == "b" {
                scratch.write("out.a", "of another run");
                is_left.set(true);
            }
            makes(&scratch, name)
        };
        let mut plugin = Closures::new(vec![unit("a"), unit("b")], answer, run);
        plugin.leaves = if leaves { vec!["a"] } else { Vec::new() };
        let ends = drive(&mut scratch.engine(&mut plugin), &["a".to_owned(), "b".to_owned()], 1);
        drop(plugin);
        assert_eq!(scratch.read("out.a"), "of another run");
        match ends {
            Ok(ends) => assert!(leaves && ran(&ends) == ["a", "b"], "{ends:?}"),
            Err(error) => assert!(!leaves && error.to_string() == "there is no unit a", "{error}"),
        }
    }
}

/// The same where the other run only made `a` anew, and was killed before `b`: `b` runs with what `a` is now.
#[test]
fn a_unit_behind_one_that_another_run_made_anew_runs() {
    let scratch = project();
    other_run(&scratch);
    let is_first = Cell::new(true);
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], asks, |name| {
        assert_eq!(name, "b");
        makes(&scratch, name)
    });
    plugin.claim = Some(Box::new(|name, _| {
        if name == "b" && is_first.replace(false) {
            scratch.write("in.a", "a2");
            let mut other = Closures::new(vec![unit("a")], asks, |name| makes(&scratch, name));
            assert_eq!(ran(&scratch.drive(&mut other)), ["a"]);
            return Claim::Again;
        }
        Claim::Mine
    }));
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["a"], ran(&ends)), (&KEPT, vec!["b"]));
    assert_eq!(scratch.read("out.b"), "b1 a2");
}

/// A unit that another run holds is asked for again after a while. The others go on, and one that needs it waits.
#[test]
fn a_unit_that_another_run_holds_waits_and_the_others_go_on() {
    let scratch = project();
    scratch.write("in.c", "c1");
    other_run(&scratch);
    let (asked, order) = (Cell::new(0), RefCell::new(Vec::new()));
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"]), unit("c")], asks, |name| {
        order.borrow_mut().push(format!("{name} ran"));
        makes(&scratch, name)
    });
    plugin.claim = Some(Box::new(|name, _| {
        if name == "a" {
            asked.set(asked.get() + 1);
            if asked.get() <= 2 {
                return Claim::Busy;
            }
            scratch.write("in.a", "a2");
            return Claim::Mine;
        }
        order.borrow_mut().push(format!("{name} claimed"));
        Claim::Mine
    }));
    let began = Instant::now();
    let ends = scratch.drive(&mut plugin);
    assert!(began.elapsed() >= Duration::from_millis(900), "it asked again at once: {:?}", began.elapsed());
    assert_eq!(ran(&ends), ["a", "b", "c"], "`a` waited, so what was seen before that does not count: {ends:?}");
    assert_eq!(asked.get(), 3);
    drop(plugin);
    assert_eq!(order.into_inner(), ["c ran", "a ran", "b ran"]);
}

/// A unit is let go once its record is written, and not before: who finds it free has to find its record too.
#[test]
fn a_unit_that_ran_is_let_go_after_its_record_is_written() {
    let scratch = project();
    let mut plugin = Closures::new(vec![unit("a")], asks, |name| makes(&scratch, name));
    plugin.claim = Some(Box::new(|_, _| Claim::Mine));
    let mut engine = scratch.engine(&mut plugin);
    engine.hold(&[unit("a")]).unwrap();
    engine.start(vec![("a".to_owned(), Why::NoRecord)]).unwrap();
    while engine.event(None).unwrap().is_some() {}
    assert!(scratch.store().records("a").is_empty(), "the record is written later, with others");
    drop(engine);
    assert_eq!(plugin.claims.take(), Vec::<String>::new(), "it was let go before its record was written");
    fs::remove_file(scratch.path("out.a")).unwrap();
    let mut engine = scratch.engine(&mut plugin);
    engine.hold(&[unit("a")]).unwrap();
    engine.start(vec![("a".to_owned(), Why::NoRecord)]).unwrap();
    while engine.event(None).unwrap().is_some() {}
    engine.flush().unwrap();
    assert_eq!(scratch.store().records("a").len(), 1);
    drop(engine);
    assert_eq!(plugin.claims.take(), ["a let go"]);
}

/// Records wait for others, to be written together. Another run that waits for what a unit made waits for its record too, so
/// where one is at work each is written before the engine waits for the next end.
#[test]
fn what_a_unit_made_is_free_for_another_run_before_the_next_one_ends() {
    let says: [fn(&str) -> Option<Ran>; 2] = [|_| None, |name| (name == "a").then(|| again(name))];
    for (is_beside, says) in says.into_iter().enumerate() {
        let scratch = project();
        scratch.write("in.c", "c1");
        let (mut is_first, mut written) = (true, None);
        let units = vec![unit("a"), needs("b", &["a"]), needs("c", &["b"])];
        let mut plugin = Closures::new(units, asks, |name| {
            if std::mem::take(&mut is_first)
                && let Some(said) = says(name)
            {
                return said;
            }
            if name == "c" {
                written = Some(scratch.store().records("a").len());
            }
            makes(&scratch, name)
        });
        assert_eq!(ran(&scratch.drive(&mut plugin)), ["a", "b", "c"]);
        drop(plugin);
        assert_eq!(written, Some(is_beside));
    }
}

/// The same where the engine heard of the other run when it asked for a unit that it would keep.
#[test]
fn a_claim_that_another_run_held_back_says_that_it_is_at_work() {
    for (claim, records) in [(Claim::Mine, 0), (Claim::Again, 1), (Claim::Busy, 1)] {
        let scratch = project();
        for (name, content) in [("in.c", "c1"), ("in.d", "d1")] {
            scratch.write(name, content);
        }
        assert_eq!(scratch.drive(&mut Closures::new(vec![unit("d")], asks, |name| makes(&scratch, name))).len(), 1);
        let (mut is_first, mut written) = (true, None);
        let units = vec![unit("d"), unit("a"), needs("b", &["a"]), needs("c", &["b"])];
        let mut plugin = Closures::new(units, asks, |name| {
            if name == "c" {
                written = Some(scratch.store().records("a").len());
            }
            makes(&scratch, name)
        });
        plugin.claim = Some(Box::new(|_, _| if std::mem::take(&mut is_first) { claim } else { Claim::Mine }));
        assert_eq!(ran(&scratch.drive(&mut plugin)), ["a", "b", "c"], "{claim:?}");
        drop(plugin);
        assert_eq!(written, Some(records), "{claim:?}");
    }
}

/// To put an output back asks for more than to keep it. A unit that is kept under the less and then has to be put back gives
/// that back first, so that two runs never wait for each other.
#[test]
fn a_unit_that_has_to_be_put_back_after_all_is_let_go_before_it_is_claimed_for_that() {
    let scratch = project();
    other_run(&scratch);
    let is_first = Cell::new(true);
    let mut plugin = Closures::new(vec![unit("a")], asks, |name| panic!("{name} ran"));
    plugin.claim = Some(Box::new(|_, _| {
        if is_first.replace(false) {
            fs::remove_file(scratch.path("out.a")).unwrap();
            return Claim::Again;
        }
        Claim::Mine
    }));
    assert_eq!(scratch.drive(&mut plugin)["a"], RESTORED);
    assert_eq!(plugin.claims.take(), ["a Keep Again", "a let go", "a PutBack Mine", "a let go"]);
}

/// What the load of the host had read is another one after the wait, and no unit of this run made it: the host has to load
/// the project again. Where this run was alone, the same edit counts in the next one, as it did.
#[test]
fn what_the_load_had_read_and_changed_during_a_wait_ends_the_run() {
    for is_beside in [true, false] {
        let scratch = project();
        scratch.write("params", "1");
        other_run(&scratch);
        before_a_load();
        let since = (Instant::now(), SystemTime::now());
        let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], asks, |name| panic!("{name} ran"));
        plugin.loaded = Some((since.0, since.1, vec![file("params")]));
        plugin.claim = Some(Box::new(|name, _| {
            if name == "b" && scratch.read("params") == "1" {
                scratch.write("params", "2");
                return if is_beside { Claim::Again } else { Claim::Mine };
            }
            Claim::Mine
        }));
        let ends: Result<_, Error> = drive(&mut scratch.engine(&mut plugin), &[], 1);
        if is_beside {
            let error = ends.expect_err("it went on with what the load had read");
            let early = error.early().unwrap_or_else(|| panic!("{error}"));
            assert_eq!((&early.unit, early.read.as_str()), (&None, "params"));
        } else {
            assert_eq!(ends.unwrap()["b"], KEPT);
        }
    }
}

/// The same where the unit that waited has to run: it does not run with what the load had read before.
#[test]
fn a_unit_does_not_run_with_what_the_load_had_read_before_a_wait() {
    let scratch = project();
    scratch.write("params", "1");
    before_a_load();
    let since = (Instant::now(), SystemTime::now());
    let count = Cell::new(0);
    let mut plugin = Closures::new(vec![unit("a")], asks, |name| {
        count.set(count.get() + 1);
        assert_eq!(count.get(), 1, "{name} ran with the old one");
        scratch.write("params", "2");
        again(name)
    });
    plugin.loaded = Some((since.0, since.1, vec![file("params")]));
    let ends: Result<_, Error> = drive(&mut scratch.engine(&mut plugin), &[], 1);
    assert!(ends.expect_err("it went on with what the load had read").early().is_some());
}

/// An engine that begins leaves the half of a living one alone, and removes that of a dead one.
#[test]
fn a_half_of_a_living_engine_stays() {
    let scratch = project();
    let store = scratch.store();
    let half = scratch.path(".out.incremental-1");
    // Each engine names it so.
    let note = store.halves().join(incremental::world::digest(half.to_str().unwrap().as_bytes()));
    fs::write(&half, "half").unwrap();
    fs::write(&note, half.to_str().unwrap()).unwrap();
    let living = fs::File::open(&note).unwrap();
    living.lock().unwrap();
    store.clean(&scratch.path("")).unwrap();
    assert!(half.exists(), "it removed what another engine is writing");
    drop(living);
    store.clean(&scratch.path("")).unwrap();
    assert!(!half.exists() && !note.exists());
}

/// Answers of the plug-in are asked anew too, and not only the looks of the engine.
#[test]
fn what_the_plug_in_said_before_is_asked_again() {
    let scratch = project();
    let said = Cell::new("1");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(json!({"asks": [own("value", "")], "complete": true})),
        Question::Own(..) => found(said.get()),
        _ => yes(asked),
    };
    let run = |name: &str| {
        scratch.write("out.a", said.get());
        let got = Asked::Got(own("value", ""), Answer::Found(said.get().to_owned()));
        with_path(done(name, vec![got]), "text", "out.a")
    };
    scratch.drive(&mut Closures::new(vec![unit("a")], answer, run));
    let mut plugin = Closures::new(vec![unit("a")], answer, run);
    plugin.claim = Some(Box::new(|_, _| match said.replace("2") {
        "1" => Claim::Again,
        _ => Claim::Mine,
    }));
    assert!(ran_for(&scratch.drive(&mut plugin)["a"], &own("value", "")));
    assert_eq!(scratch.read("out.a"), "2");
}

/// Before units are decided again, everything is looked at anew. Those that came back together are decided together, so what
/// all of them ask is asked once more, and not once more for each.
#[test]
fn units_that_come_back_together_are_decided_again_together() {
    let times = |names: &[&str]| {
        let scratch = project();
        let (times, mut before_the_first_run) = (Cell::new(0), None);
        let mut came_back = Vec::new();
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => value(json!({"asks": [own("value", "")], "complete": true})),
            Question::Own(..) => {
                times.set(times.get() + 1);
                found("1")
            }
            _ => yes(asked),
        };
        let mut plugin = Closures::new(names.iter().map(|name| unit(name)).collect(), answer, |name| {
            if !came_back.contains(&name.to_owned()) {
                came_back.push(name.to_owned());
                return again(name);
            }
            before_the_first_run.get_or_insert(times.get());
            scratch.write(&format!("out.{name}"), "1");
            let got = Asked::Got(own("value", ""), Answer::Found("1".to_owned()));
            with_path(done(name, vec![got]), "text", &format!("out.{name}"))
        });
        plugin.takes = names.len();
        assert_eq!(ran(&scratch.drive(&mut plugin)), names);
        drop(plugin);
        before_the_first_run
    };
    assert_eq!(times(&["a"]), Some(2));
    assert_eq!(times(&["a", "b", "c", "d"]), Some(2));
}

/// `b` runs while `a` and `d` are put back, one of them before `c` is given out. So what was seen of `c` before counts no more.
/// Another run made `c` anew after it was claimed to be kept, so nothing is put there before it is claimed for that.
#[test]
fn nothing_is_put_over_a_unit_that_was_claimed_only_to_be_kept() {
    let scratch = Scratch::new();
    let names = ["a", "b", "c", "d", "x"];
    names.iter().for_each(|name| scratch.write(&format!("in.{name}"), &format!("{name}1")));
    let units = || vec![unit("x"), unit("b"), needs("a", &["x"]), needs("c", &["x"]), needs("d", &["x"])];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(name) => value(json!({"asks": [file(&format!("in.{name}"))], "complete": true})),
        _ => yes(asked),
    };
    let make = |name: &str| {
        scratch.write(&format!("out.{name}"), &scratch.read(&format!("in.{name}")));
        with_path(done(name, vec![Asked::Alone(file(&format!("in.{name}")))]), "text", &format!("out.{name}"))
    };
    scratch.drive(&mut Closures::new(units(), answer, make));
    ["out.a", "out.d"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
    ["b", "x"].iter().for_each(|name| scratch.write(&format!("in.{name}"), "2"));
    let seen = RefCell::new(Vec::new());
    let mut plugin = Closures::new(units(), answer, make);
    plugin.takes = 2;
    plugin.slowest = Some("b".to_owned());
    plugin.claim = Some(Box::new(|name, what| {
        if name == "c" {
            if what == Use::Keep {
                scratch.write("out.c", "of another run");
            }
            seen.borrow_mut().push((what, scratch.read("out.c")));
        }
        Claim::Mine
    }));
    let ends = scratch.drive(&mut plugin);
    drop(plugin);
    assert_eq!(seen.into_inner(), [Use::Keep, Use::PutBack].map(|what| (what, "of another run".to_owned())));
    assert_eq!((ran(&ends), &ends["a"], &ends["c"]), (vec!["b", "x"], &RESTORED, &RESTORED));
    assert_eq!(scratch.read("out.c"), "c1");
}

/// A unit comes back as it was about to run, and has a result now. The plug-in held it to run, and is asked before anything is
/// put back: it may be a host that takes over what lies there, or it holds more for that.
#[test]
fn a_unit_that_came_back_as_it_was_about_to_run_is_claimed_before_it_is_put_back() {
    let scratch = project();
    other_run(&scratch);
    scratch.write("in.a", "a2");
    scratch.write("out.a", "by hand");
    let seen = RefCell::new(Vec::new());
    let mut plugin = Closures::new(vec![unit("a")], asks, |name| {
        scratch.write("in.a", "a1");
        again(name)
    });
    plugin.claim = Some(Box::new(|_, what| {
        seen.borrow_mut().push((what, scratch.read("out.a")));
        Claim::Mine
    }));
    let ends = scratch.drive(&mut plugin);
    drop(plugin);
    assert_eq!(seen.into_inner(), [(Use::PutBack, "by hand".to_owned())]);
    assert_eq!((&ends["a"], scratch.read("out.a").as_str()), (&RESTORED, "a1"));
}

/// `a` and `b` disturbed each other in an earlier run, so they run one after the other. Another run has them the other way
/// round. Whoever is claimed then starts next, or gives its claim back: else each run would wait for the other for ever.
#[test]
fn a_unit_that_is_claimed_waits_for_no_unit_that_can_wait_for_another_run() {
    let scratch = Scratch::new();
    let input = |name: &str| file(&format!("in.{name}"));
    ["a", "b"].iter().for_each(|name| scratch.write(&format!("in.{name}"), "1"));
    let make = |name: &str| {
        let both = vec!["r/x".to_owned()];
        let own = Own { changed: both.clone(), seen: both, ..Own::default() };
        scratch.write(&format!("out.{name}"), &scratch.read(&format!("in.{name}")));
        let ran = with_path(done(name, vec![Asked::Alone(input(name))]), "text", &format!("out.{name}"));
        Ran { own: Some(Box::new(own)), ..ran }
    };
    let answer = |_: Option<&str>, asked: &Question| yes(asked);
    let mut first = Closures::new(vec![unit("a"), unit("b")], answer, make);
    first.takes = 2;
    scratch.drive(&mut first);
    let calls = RefCell::new(Vec::new());
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], answer, |name| {
        let is_first = !calls.borrow().contains(&name.to_owned());
        calls.borrow_mut().push(name.to_owned());
        if is_first { again(name) } else { make(name) }
    });
    plugin.takes = 2;
    scratch.drive(&mut plugin);
    drop(plugin);
    let calls = calls.into_inner();
    assert!(!calls.is_empty(), "nothing raced");
    assert!(calls.chunks(2).all(|two| two.len() == 2 && two[0] == two[1]), "one waited with its claim: {calls:?}");
}

#[test]
fn use_and_claim_are_words_for_a_host() {
    let words = json!([Use::Keep, Use::PutBack, Claim::Mine, Claim::Again, Claim::Busy, Ended::Again]);
    assert_eq!(words, json!(["keep", "put_back", "mine", "again", "busy", "again"]));
}

/// `a` and `b` come back together, and the records that another run made meanwhile say that the two raced. So they run one after
/// the other, and the second one is let go before the first one starts: a third run can wait for it.
#[test]
fn a_unit_that_is_claimed_waits_for_none_that_came_back_with_it() {
    let scratch = Scratch::new();
    ["a", "b"].iter().for_each(|name| scratch.write(&format!("in.{name}"), "1"));
    let make = |name: &str| {
        let both = vec!["r/x".to_owned()];
        let own = Own { changed: both.clone(), seen: both, ..Own::default() };
        scratch.write(&format!("out.{name}"), &scratch.read(&format!("in.{name}")));
        let asked = vec![Asked::Alone(file(&format!("in.{name}")))];
        Ran { own: Some(Box::new(own)), ..with_path(done(name, asked), "text", &format!("out.{name}")) }
    };
    let answer = |_: Option<&str>, asked: &Question| yes(asked);
    let calls = RefCell::new(Vec::new());
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], answer, |name| {
        let is_first = !calls.borrow().contains(&name.to_owned());
        calls.borrow_mut().push(name.to_owned());
        if calls.borrow().len() == 1 {
            let mut other = Closures::new(vec![unit("a"), unit("b")], answer, make);
            other.takes = 2;
            scratch.drive(&mut other);
        }
        if is_first { again(name) } else { make(name) }
    });
    plugin.takes = 2;
    plugin.claim = Some(Box::new(|_, _| Claim::Mine));
    scratch.drive(&mut plugin);
    let claims = plugin.claims.take();
    drop(plugin);
    let calls = calls.into_inner();
    assert_eq!(calls[..2].iter().collect::<BTreeSet<_>>().len(), 2, "they did not come back together: {calls:?}");
    let [first, second] = [&calls[2], &calls[3]];
    assert_ne!(first, second);
    assert_eq!(claims[..2], [format!("{second} let go"), format!("{first} let go")], "{claims:?}");
}
