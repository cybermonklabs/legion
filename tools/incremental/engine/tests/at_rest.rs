//! A run comes to rest. A unit that ran starts again in the same run only where an output of another unit that it read is another
//! one now, and once at most, whatever its end was. All else is for the next run.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Answer, Asked, Claim, Ended, Full, Given, Load, Question, Ran, Unit, Use, Why};
use incremental::store::Withdrawal;
use std::cell::{Cell, RefCell};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::os::unix::fs::symlink;
use std::rc::Rc;
use std::sync::Mutex;

/// The notes that the engine said.
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());

/// How often each unit started.
type Starts = RefCell<BTreeMap<String, usize>>;

/// Counts a start. A run in which a unit starts for the twentieth time would never end, and this ends it.
fn count(starts: &Starts, name: &str) {
    let mut starts = starts.borrow_mut();
    *starts.entry(name.to_owned()).or_default() += 1;
    assert!(starts[name] < 20, "this run does not end: {starts:?}");
}

fn are<const N: usize>(starts: &Starts, all: [(&str, usize); N], what: &str) {
    assert_eq!(starts.take(), all.map(|(unit, count)| (unit.to_owned(), count)).into(), "{what}");
}

/// The question whose answer is another one now.
fn question_of(why: &Why) -> Option<&Question> {
    match why {
        Why::Changed { question, .. } | Why::Used { question, .. } => Some(question),
        _ => None,
    }
}

fn failed(name: &str, asked: Vec<Asked>) -> Ran {
    Ran { ended: Ended::Failed, ..done(name, asked) }
}

/// `takes` says itself what its run saw of `shared`, and `writes`, which needs it, writes there and does not say so. So
/// `takes` is decided again and kept: the next run starts it. Those that need it failed, and nothing that they read is another
/// one now, so each starts once in this run, whether the plug-in says on what its answer rests or not.
#[test]
fn units_that_failed_start_once_while_one_before_them_is_decided_again_and_kept() {
    for (rests, number) in [false, true].into_iter().flat_map(|rests| (1..=3).map(move |number| (rests, number))) {
        let scratch = Scratch::new();
        let starts = Starts::default();
        scratch.write("shared", "before");
        let run = |name: &str| {
            count(&starts, name);
            match name {
                "takes" => return done(name, vec![got(own("text", "shared"), &scratch.read("shared"))]),
                "writes" => scratch.write("shared", "after"),
                _ => return failed(name, Vec::new()),
            }
            done(name, Vec::new())
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) if rests => layer(&scratch.read("shared"), &[file("shared")]),
            Question::Own(..) => found(&scratch.read("shared")),
            _ => yes(asked),
        };
        let fail: Vec<String> = (0..number).map(|one| format!("fails {one}")).collect();
        let mut units = vec![unit("takes"), needs("writes", &["takes"])];
        units.extend(fail.iter().map(|name| needs(name, &["takes"])));
        let mut plugin = Closures::new(units, answer, run);
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let what = format!("{number} fail, says on what it rests: {rests}: {ends:?}, {later:?}");
        assert!(starts.take().values().all(|starts| *starts == 1), "{what}");
        assert!(fail.iter().all(|name| matches!(ends[name], End::Failed(..))), "{what}");
        assert!(ends["takes"].is_good() && ends["writes"].is_good(), "{what}");
        assert_eq!(question_of(&later["takes"]), Some(&own("text", "shared")), "{what}");
    }
}

/// `takes` says itself what its run saw of `data`, and `one` and `other`, which need it, write there and fail. So the plug-in
/// answers otherwise by the end, and `takes` and all that needs it are decided again. None of them starts again: the two failed
/// in this run, and nothing that they read is another one. The same where the plug-in has another answer each time.
#[test]
fn units_that_failed_do_not_start_again_where_one_that_they_need_is_decided_again() {
    for is_new_each_time in [false, true] {
        let scratch = Scratch::new();
        let times = RefCell::new(0);
        let seen =
            || if scratch.path("data").exists() { names(&scratch.path("data")).join(" ") } else { String::new() };
        let starts = Starts::default();
        let run = |name: &str| {
            count(&starts, name);
            if name == "takes" {
                return done(name, vec![got(own("tables", "data"), &seen())]);
            }
            scratch.write(&format!("data/{name}"), "1");
            failed(name, Vec::new())
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) if is_new_each_time => {
                *times.borrow_mut() += 1;
                found(&format!("{} {}", seen(), times.borrow()))
            }
            Question::Own(..) => found(&seen()),
            _ => yes(asked),
        };
        let units = vec![unit("takes"), needs("one", &["takes"]), needs("other", &["takes"])];
        let mut plugin = Closures::new(units, answer, run);
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let what = format!("new each time: {is_new_each_time}: {ends:?}, {later:?}");
        are(&starts, [("one", 1), ("other", 1), ("takes", 1)], &what);
        assert!(matches!((&ends["one"], &ends["other"]), (End::Failed(..), End::Failed(..))), "{what}");
        assert!(ends["takes"].is_good() && later.contains_key("takes"), "{what}");
    }
}

/// `copies` looks for the output of `last`, which nothing orders before it, so it starts again once `last` is done, and writes
/// then. `takes` is decided again while it runs, since `reads` wrote in `data`, and so is `reads`, which needs it and stays
/// failed. Once `copies` is done, `made.txt` is an output, for which `reads` had looked, so `reads` starts again and ends well.
/// So does `takes` where it had looked for what `copies` made. Else it is not decided once more: the answer is the same one.
#[test]
fn a_unit_that_stayed_failed_starts_again_where_another_one_makes_what_it_lacked() {
    for is_read in [true, false] {
        let scratch = Scratch::new();
        let starts = Starts::default();
        let there = |path: &str| scratch.path(path).exists();
        let seen = || if there("data") { names(&scratch.path("data")).join(" ") } else { String::new() };
        let run = |name: &str| {
            count(&starts, name);
            match name {
                "takes" => {
                    let copied = is_read.then(|| Asked::Alone(file("out/copies")));
                    done(name, copied.into_iter().chain([got(own("tables", "data"), &seen())]).collect())
                }
                "reads" => {
                    scratch.write("data/reads", "1");
                    let asked = vec![Asked::Alone(file("made.txt"))];
                    if there("made.txt") { done(name, asked) } else { failed(name, asked) }
                }
                "copies" if there("out/last") => {
                    scratch.write("out/copies", "1");
                    scratch.write("made.txt", "1");
                    let ran = with_path(done(name, vec![Asked::Alone(file("out/last"))]), "text", "out/copies");
                    with_path(ran, "made", "made.txt")
                }
                "copies" => done(name, vec![Asked::Alone(file("out/last"))]),
                _ => {
                    scratch.write("out/last", "1");
                    with_path(done(name, Vec::new()), "text", "out/last")
                }
            }
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => found(&seen()),
            _ => yes(asked),
        };
        let units = vec![unit("takes"), unit("copies"), needs("reads", &["takes"]), unit("last")];
        let mut plugin = Closures::new(units, answer, run);
        plugin.claim = Some(Box::new(|_, _| Claim::Mine));
        (plugin.takes, plugin.slowest) = (2, Some("copies".to_owned()));
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let what = format!("read: {is_read}: {ends:?}, {later:?}, {:?}", plugin.claims.borrow());
        are(&starts, [("copies", 2), ("last", 1), ("reads", 2), ("takes", if is_read { 2 } else { 1 })], &what);
        assert_eq!((ends["reads"].is_good(), later.contains_key("takes")), (true, !is_read), "{what}");
        let kept = plugin.claims.borrow().iter().filter(|claim| *claim == "takes Keep Mine").count();
        assert_eq!(kept, 1, "how often `takes` was decided again and kept: {what}");
    }
}

/// As the first of these, with a unit that needs `takes` and is ended because it takes too long. No record says what it read.
#[test]
fn a_unit_that_took_too_long_does_not_start_again_where_one_that_it_needs_is_decided_again() {
    for is_new_each_time in [false, true] {
        let scratch = Scratch::new();
        let starts = Starts::default();
        let seen = || if scratch.path("data").exists() { scratch.read("data") } else { String::new() };
        let run = |name: &str| {
            count(&starts, name);
            if name == "takes" {
                return done(name, vec![got(own("table", "data"), &seen())]);
            }
            let text = if is_new_each_time { starts.borrow()[name].to_string() } else { "same".to_owned() };
            scratch.write("data", &text);
            done(name, Vec::new())
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => found(&seen()),
            _ => yes(asked),
        };
        let units = vec![unit("takes"), Unit { time_ms: Some(20), ..needs("long", &["takes"]) }];
        let mut plugin = Closures::new(units, answer, run);
        plugin.slowest = Some("long".to_owned());
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let what = format!("new each time: {is_new_each_time}: {ends:?}, {later:?}");
        are(&starts, [("long", 1), ("takes", 1)], &what);
        assert!(matches!(&ends["long"], End::Failed(_, why) if why.contains("took longer")), "{what}");
        assert!(ends["takes"].is_good() && later.contains_key("takes"), "{what}");
    }
}

/// `takes` writes itself, in its own run, what the plug-in reads to decide about it: the same text at each start, or another
/// one. Two of the three units that need it fail. Each unit starts once in a run, also in the one after it, where `takes` has
/// to start for what it wrote. The two fail with their own words, and what is good is kept.
#[test]
fn units_that_failed_start_once_where_one_before_them_wrote_what_it_is_asked_about() {
    let partly = |text: &str, on: Question| {
        Given::Full(Full { answer: Some(Answer::Found(text.to_owned())), rests_on: vec![on], ..full() })
    };
    for (is_new_each_time, names) in [false, true].into_iter().flat_map(|new| (0..3).map(move |names| (new, names))) {
        let scratch = Scratch::new();
        let (starts, turn) = (Starts::default(), Cell::new(0));
        scratch.write("params", "1");
        scratch.write("in", "1");
        let run = |name: &str| {
            count(&starts, name);
            match name {
                "takes" => {
                    turn.set(turn.get() + 1);
                    let seen = got(own("params", "takes"), &scratch.read("params"));
                    let writes = if is_new_each_time { 100 + turn.get() } else { 7 };
                    if scratch.read("in") == "2" {
                        scratch.write("params", &writes.to_string());
                    }
                    done(name, vec![seen, Asked::Alone(file("in"))])
                }
                "good" => done(name, Vec::new()),
                _ if scratch.read("in") == "2" => {
                    Ran { word: Some("this one fails".to_owned()), ..failed(name, vec![Asked::Alone(file("in"))]) }
                }
                _ => done(name, vec![Asked::Alone(file("in"))]),
            }
        };
        let answer = |_: Option<&str>, asked: &Question| match (asked, names) {
            (Question::Own(..), 0) => found(&scratch.read("params")),
            (Question::Own(..), 1) => partly(&scratch.read("params"), file("params")),
            (Question::Own(..), _) => layer(&scratch.read("params"), &[file("params")]),
            _ => yes(asked),
        };
        let over = ["one", "other", "good"].map(|name| needs(name, &["takes"]));
        let units = [unit("takes")].into_iter().chain(over).collect();
        let mut plugin = Closures::new(units, answer, run);
        runs_then_keeps(&scratch, &mut plugin);
        scratch.write("in", "2");
        for turn in 0..3 {
            starts.take();
            let ends = scratch.drive(&mut plugin);
            let what =
                format!("new each time: {is_new_each_time}, how it names its ground: {names}, run {turn}: {ends:?}");
            let takes = usize::from(is_new_each_time || turn < 2);
            let count = |unit: &str| starts.borrow().get(unit).copied().unwrap_or_default();
            assert_eq!(["takes", "one", "other", "good"].map(count), [takes, 1, 1, 0], "{what}");
            let fails = |unit: &str| matches!(&ends[unit], End::Failed(_, word) if word == "this one fails");
            assert!(fails("one") && fails("other") && ends["takes"].is_good() && ends["good"] == KEPT, "{what}");
        }
    }
}

/// What was asked for and did not run is no start: where the plug-in says of `takes` that all is to be decided again first, and
/// where it is ended for a unit that takes too long while `takes` runs. Both happen more often than a unit can start. After that
/// `takes` runs, and `after` makes what it had looked for. So it has a second start, as if nothing had been before.
#[test]
fn a_unit_that_was_asked_for_and_did_not_run_has_not_started() {
    for is_ended in [false, true] {
        let scratch = Scratch::new();
        let asked = Cell::new(0);
        let run = |name: &str| {
            if name == "after" {
                scratch.write("in", "1");
                return with_path(done(name, Vec::new()), "text", "in");
            }
            asked.set(asked.get() + usize::from(name == "takes"));
            if name != "takes" || !is_ended && asked.get() < 5 {
                return Ran { ended: Ended::Again, ..done(name, Vec::new()) };
            }
            let there = if scratch.path("in").exists() { scratch.read("in") } else { "none".to_owned() };
            scratch.write("out/takes", &there);
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out/takes")
        };
        let long = ["1", "2", "3", "4"].map(|name| Unit { time_ms: Some(20), ..unit(name) });
        let mut units = vec![unit("takes"), needs("after", &["takes"])];
        units.extend(long.into_iter().filter(|_| is_ended));
        let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
        plugin.endless = ["1", "2", "3", "4"].map(str::to_owned).to_vec();
        (plugin.takes, plugin.slowest) = (2, Some("takes".to_owned()));
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        let what = format!("{is_ended}, asked for {} times: {ends:?}, {later:?}", asked.get());
        assert!(ends["takes"].is_good() && ends["after"].is_good(), "{what}");
        // Two that take too long can be over in the same moment, so `takes` is ended with them twice or three times.
        assert!(if is_ended { asked.get() > 3 } else { asked.get() == 6 }, "{what}");
        assert_eq!(scratch.read("out/takes"), "1", "{what}");
        assert!(later.is_empty(), "{what}");
    }
}

/// While the run goes on, somebody withdraws what `takes` made: once, three times, or each time. Such a start is no fault of the
/// run, which comes to rest with the next one. The same where no result may be used at all: then each pass starts all units. But
/// a run ends also where that goes on without end: `takes` fails, and the run says that it does not come to rest. What needs it
/// cannot run, and what does not is done and kept. The next run, in which nobody withdraws anything, starts what is missing.
/// Where the last start of `takes` had failed by itself, the run says that, and nothing of the number of its starts.
#[test]
fn a_run_ends_in_which_somebody_withdraws_what_a_unit_makes() {
    const ALL: usize = usize::MAX;
    for (most, is_off, fails) in
        [(1, false, 0), (3, false, 0), (3, true, 0), (ALL, false, 0), (ALL, false, 1), (ALL, false, ALL)]
    {
        let scratch = Scratch::new();
        let (starts, most, mut withdrawn) = (Starts::default(), Cell::new(most), BTreeSet::new());
        let run = |name: &str| {
            count(&starts, name);
            if name == "takes" && starts.borrow()[name] <= fails {
                return Ran { word: Some("this one fails".to_owned()), ..failed(name, Vec::new()) };
            }
            let to = format!("out/{name}");
            scratch.write(&to, "1");
            with_path(done(name, Vec::new()), "text", &to)
        };
        if is_off {
            scratch.store().withdraw(&Withdrawal::Off { why: "a test".to_owned() }).unwrap();
        }
        let units = vec![unit("takes"), needs("over", &["takes"]), unit("beside")];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
        plugin.begin = Some(Box::new(|| {
            let store = scratch.store();
            let newest = store.records("takes").first().map(|record| record.first().to_owned());
            if let Some(id) = newest.filter(|id| withdrawn.len() < most.get() && withdrawn.insert(id.clone())) {
                store.withdraw(&Withdrawal::Record { id, why: "a test".to_owned() }).unwrap();
            }
        }));
        let ends = scratch.drive(&mut plugin);
        let what = format!("{} withdrawn, no result may be used: {is_off}, fails: {fails}: {ends:?}", most.get());
        let count = |unit: &str| starts.borrow().get(unit).copied().unwrap_or_default();
        assert_eq!(count("takes"), if most.get() > 3 { 18 } else { most.get() + 1 }, "{what}");
        assert_eq!(count("beside"), if is_off { count("takes") } else { 1 }, "{what}");
        if most.get() <= 3 {
            assert!(ends.values().all(End::is_good), "{what}");
        } else {
            let says = |why: &str| match fails {
                ALL => why.starts_with("this one fails") && !why.contains("come to rest"),
                _ => why.contains("it started 18 times in this run and does not come to rest"),
            };
            assert!(matches!(&ends["takes"], End::Failed(_, why) if says(why)), "{what}");
            assert_eq!(ends["over"], End::CannotRun("it needs takes, which has no result".to_owned()), "{what}");
            assert!(ends["beside"].is_good(), "{what}");
            if fails > 0 {
                continue;
            }
            most.set(0);
            starts.take();
            let ends = scratch.drive(&mut plugin);
            assert!(ends.values().all(End::is_good), "{ends:?}");
            assert_eq!((count("takes"), count("beside")), (1, 0), "{ends:?}");
        }
        if !is_off {
            runs_nothing(&scratch, &mut plugin);
        }
    }
}

/// The plug-in says of `reads`, which ran, that somebody wrote into what it read. Its result is not used: it starts again in that
/// run. Where that one was disturbed too, the run ends with an error that names it, and the next run starts it. What it needs, and
/// what needs it and gets the same of it again, stays as it is. The store has no record of a unit before the plug-in was asked
/// about that run: so none is there where the run is killed before, and none that another run at the same store can take.
#[test]
fn a_unit_that_was_disturbed_starts_again() {
    for disturbs in [0_usize, 1, 2] {
        let scratch = Scratch::new();
        let (starts, left, asked_of) = (Starts::default(), Cell::new(disturbs), Starts::default());
        let run = |name: &str| {
            count(&starts, name);
            let to = format!("out/{name}");
            scratch.write(&to, "1");
            with_path(done(name, Vec::new()), "text", &to)
        };
        let units = vec![unit("below"), needs("reads", &["below"]), needs("over", &["reads"])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
        plugin.disturbed = Some(Box::new(|unit: &str| {
            count(&asked_of, unit);
            let has = scratch.store().records(unit).len();
            assert!(
                has < asked_of.borrow()[unit],
                "{unit} has {has} records before the plug-in was asked about the last"
            );
            let is_one = unit == "reads" && left.get() > 0;
            left.set(left.get() - usize::from(is_one));
            is_one
        }));
        let ends = drive(&mut scratch.engine(&mut plugin), &[], 4);
        let what = format!("disturbed {disturbs} times: {ends:?}");
        match &ends {
            Ok(ends) => assert!(disturbs < 2 && ends.values().all(End::is_good), "{what}"),
            Err(error) => {
                let says = "reads: somebody wrote into what it read, for the second time in this run";
                assert!(disturbs == 2 && error.to_string().contains(says), "{what}");
            }
        }
        are(&starts, [("below", 1), ("over", 1), ("reads", 1 + disturbs.min(1))], &what);
        let ends = scratch.drive(&mut plugin);
        assert!(ends.values().all(End::is_good), "{what}, then {ends:?}");
        if disturbs == 2 {
            are(&starts, [("reads", 1)], &what);
        }
        runs_nothing(&scratch, &mut plugin);
    }
}

/// No result may be used, and each pass of the run brings another one, so in the end no unit of it comes to rest. Of none of them
/// anything is kept, also once results may be used again: the next run starts each once.
#[test]
fn nothing_is_kept_of_a_unit_that_does_not_come_to_rest() {
    let scratch = Scratch::new();
    let (starts, withdrawn, is_off) = (Starts::default(), Cell::new(0), Cell::new(true));
    let store = scratch.store();
    let run = |name: &str| {
        count(&starts, name);
        if is_off.get() {
            withdrawn.set(withdrawn.get() + 1);
            let id = format!("of nobody {}", withdrawn.get());
            store.withdraw(&Withdrawal::Record { id, why: "a test".to_owned() }).unwrap();
        }
        done(name, Vec::new())
    };
    store.withdraw(&Withdrawal::Off { why: "a test".to_owned() }).unwrap();
    let mut plugin = Closures::new(vec![unit("one"), unit("other")], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    let says = |end: &End| matches!(end, End::Failed(_, why) if why.contains("does not come to rest"));
    assert!(ends.values().all(says), "{ends:?}");
    are(&starts, [("one", 18), ("other", 18)], &format!("{ends:?}"));
    is_off.set(false);
    store.withdraw(&Withdrawal::On).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(End::is_good), "{ends:?}");
    are(&starts, [("one", 1), ("other", 1)], &format!("{ends:?}"));
    runs_nothing(&scratch, &mut plugin);
}

/// The result of `a` may be used, and it had its two starts, since nothing orders it and `b`, which makes what it reads. Then it can't
/// be put back: `c` left a link in the place of its output, about which the plug-in says nothing. Something else is withdrawn
/// meanwhile, so all is decided once more. `a` starts a third time, and the run comes to rest with that.
#[test]
fn a_unit_starts_once_more_where_its_result_can_not_be_put_back() {
    for is_withdrawn in [false, true] {
        let scratch = Scratch::new();
        let (starts, store) = (Starts::default(), scratch.store());
        scratch.write("other", "c");
        let run = |name: &str| {
            count(&starts, name);
            let there = |path: &str| if scratch.path(path).exists() { scratch.read(path) } else { "none".to_owned() };
            match name {
                "a" => {
                    let _ = fs::remove_file(scratch.path("out/x"));
                    scratch.write("out/x", &format!("a {}", there("in")));
                    with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out/x")
                }
                "b" => {
                    scratch.write("in", "b");
                    with_path(done(name, Vec::new()), "text", "in")
                }
                _ => {
                    scratch.write("out/c", &format!("c {}", there("out/x")));
                    fs::remove_file(scratch.path("out/x")).unwrap();
                    symlink("../other", scratch.path("out/x")).unwrap();
                    if is_withdrawn && starts.borrow()["a"] == 2 {
                        let id = "of nobody".to_owned();
                        store.withdraw(&Withdrawal::Record { id, why: "a test".to_owned() }).unwrap();
                    }
                    with_path(done(name, vec![Asked::Alone(file("out/x"))]), "text", "out/c")
                }
            }
        };
        let units = vec![unit("a"), unit("b"), needs("c", &["a"])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
        let ends = scratch.drive(&mut plugin);
        let what = format!("withdrawn: {is_withdrawn}: {starts:?}, {ends:?}");
        assert!(ends.values().all(End::is_good), "{what}");
        assert_eq!(starts.borrow()["a"], if is_withdrawn { 3 } else { 2 }, "{what}");
    }
}

/// Each time that `a` is to be kept, somebody withdraws the result of nobody, after that was decided and before it is given out.
/// So `a` runs, each time once more, though its own result may be used. That comes to rest where it happens a few times. Where it
/// goes on, the run ends it as any other unit that does not come to rest, and says no more of it. The next run puts back what an
/// earlier one made, which nobody withdrew.
#[test]
fn a_run_ends_in_which_somebody_withdraws_a_result_before_another_one_is_given_out() {
    for most in [1, 5, 17, usize::MAX] {
        let scratch = Scratch::new();
        let (starts, store) = (Starts::default(), scratch.store());
        let (most_now, withdrawn) = (Cell::new(0), Cell::new(0));
        let run = |name: &str| {
            count(&starts, name);
            let to = format!("out/{name}");
            scratch.write(&to, "1");
            with_path(done(name, Vec::new()), "text", &to)
        };
        let mut plugin = Closures::new(vec![unit("a"), needs("over", &["a"])], |_, asked| yes(asked), run);
        plugin.claim = Some(Box::new(|name, _| {
            if name == "a" && withdrawn.get() < most_now.get() {
                withdrawn.set(withdrawn.get() + 1);
                assert!(withdrawn.get() < 100, "this run does not end");
                let id = format!("of nobody {}", withdrawn.get());
                store.withdraw(&Withdrawal::Record { id, why: "a test".to_owned() }).unwrap();
            }
            Claim::Mine
        }));
        scratch.drive(&mut plugin);
        starts.take();
        most_now.set(most);
        let mut engine = scratch.engine(&mut plugin);
        let ends = drive(&mut engine, &[], 4).unwrap();
        let what = format!("{most} times: {starts:?}, {ends:?}, {:?}", engine.later());
        assert!(engine.later().is_empty(), "{what}");
        drop(engine);
        assert_eq!(starts.borrow()["a"], most.min(18), "{what}");
        if most < 18 {
            assert!(matches!(ends["a"], End::Ran(..)) && ends["over"].is_good(), "{what}");
        } else {
            let is_said = |why: &str| why.contains("it started 18 times in this run and does not come to rest");
            assert!(matches!(&ends["a"], End::Failed(_, why) if is_said(why)), "{what}");
            assert_eq!(ends["over"], End::CannotRun("it needs a, which has no result".to_owned()), "{what}");
            most_now.set(0);
            starts.take();
            let ends = scratch.drive(&mut plugin);
            assert!(ends.values().all(End::is_good), "{ends:?}");
            are(&starts, [], &format!("{ends:?}"));
        }
        most_now.set(0);
        runs_nothing(&scratch, &mut plugin);
    }
}

/// As a text and its table of contents: `text` writes a text with what is in `toc`, and `toc`, which needs `text`, makes that file from
/// the text. That comes to rest in the third round, and then `text` has a result for each state of `toc`. The outputs go, as in a new
/// checkout, and the program for the load of the project does not start. So no older result of `text` may be used, where what it is asked
/// rests on the load. It had its two starts when something is withdrawn and all is decided once more: an older result would fit, and may
/// not be used. `text` does not start a third time for that. It stays as it ended, the run says so, and the next run puts the older one
/// back.
#[test]
fn a_unit_does_not_start_a_third_time_where_an_older_result_rests_on_a_load_that_does_not_hold() {
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    for (holds, rests) in [(true, true), (false, false), (false, true)] {
        let scratch = Scratch::new();
        let (starts, store, is_last) = (Starts::default(), scratch.store(), Cell::new(false));
        let there = |path: &str| if scratch.path(path).exists() { scratch.read(path) } else { "none".to_owned() };
        let most = if holds || !rests { 1 } else { 2 };
        let run = |name: &str| {
            count(&starts, name);
            if name == "toc" {
                scratch.write("toc", if there("out/text") == "with none" { "1" } else { "2" });
                return with_path(done(name, vec![Asked::Alone(file("out/text"))]), "text", "toc");
            }
            if is_last.get() && starts.borrow()["text"] == most {
                let id = "of nobody".to_owned();
                store.withdraw(&Withdrawal::Record { id, why: "a test".to_owned() }).unwrap();
            }
            scratch.write("out/text", &format!("with {}", there("toc")));
            with_path(done(name, vec![got(own("text", "p"), "p"), Asked::Alone(file("toc"))]), "text", "out/text")
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) if rests => layer("p", &[Question::Load("project".to_owned())]),
            Question::Own(..) => found("p"),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(vec![unit("text"), needs("toc", &["text"])], answer, run);
        (0..3).for_each(|_| drop(scratch.drive(&mut plugin)));
        ["toc", "out/text"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
        starts.take();
        is_last.set(true);
        let before = TOLD.lock().unwrap().len();
        let mut engine = scratch.engine(&mut plugin);
        if !holds {
            let load = Load { command: vec!["of-a-test".to_owned()], leaves_out: Vec::new() };
            engine.begin_load(&load, Box::new(|_| Err("a test says so".to_owned()))).unwrap();
        }
        let ends = drive(&mut engine, &[], 4).unwrap();
        drop(engine);
        let what = format!("the load holds: {holds}, text rests on it: {rests}: {starts:?}, {ends:?}");
        assert!(ends.values().all(End::is_good), "{what}");
        assert_eq!(starts.borrow().get("text").copied().unwrap_or_default(), most, "{what}");
        let told = TOLD.lock().unwrap()[before..].to_vec();
        let says = "text: it started 2 times in this run and gets no further start, so its result is out of date: the next run";
        let of_text = told.iter().filter(|line| line.starts_with(says)).count();
        assert_eq!(of_text, usize::from(most == 2), "{what}: {told:?}");
        assert_eq!((there("out/text"), there("toc")), (format!("with {}", 3 - most), "2".to_owned()), "{what}");
        is_last.set(false);
        starts.take();
        let ends = scratch.drive(&mut plugin);
        assert!(starts.borrow().is_empty(), "{what}, {told:?}, and then {starts:?}, {ends:?}");
        assert_eq!(there("out/text"), "with 2", "{what}");
        runs_nothing(&scratch, &mut plugin);
    }
}

/// The units of which the plug-in holds a claim, by what it was asked and told.
fn held(claims: &[String]) -> BTreeSet<&str> {
    let mut held = BTreeSet::new();
    for line in claims {
        let (unit, what) = line.split_once(' ').unwrap();
        match what {
            "let go" => held.remove(unit),
            "starts" => false,
            _ => held.insert(unit),
        };
    }
    held
}

/// Another run was there when `a` was to be put back, so it is decided again under its claim, and by then no result may be used: it
/// has to run, and keeps the claim. But it starts no more in this run: it took too long in it (`took_long`), or it started as often as
/// a unit can. Then its claim is given back at once, before `last`, which needs the other one, starts: else the other run waits for it as
/// long as the units take that are left.
#[test]
fn the_claim_of_a_unit_that_does_not_start_any_more_is_given_back() {
    for took_long in [true, false] {
        let scratch = Scratch::new();
        let (starts, store) = (Starts::default(), scratch.store());
        let (is_on, claims) = (Cell::new(false), Rc::new(RefCell::new(Vec::new())));
        let off = || {
            store.withdraw(&Withdrawal::Off { why: "a test".to_owned() }).unwrap();
        };
        let run = |name: &str| {
            count(&starts, name);
            claims.borrow_mut().push(format!("{name} starts"));
            let is_first = starts.borrow()[name] == 1;
            if is_on.get() && (name == "a" || took_long && is_first) {
                store.withdraw(&Withdrawal::On).unwrap();
            }
            let to = format!("out/{name}");
            scratch.write(&to, "1");
            with_path(done(name, Vec::new()), "text", &to)
        };
        let mut long = unit("a");
        long.time_ms = Some(if took_long { 200 } else { 60_000 });
        let units = vec![long, unit("beside"), needs("last", &["beside"])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
        plugin.claims = claims.clone();
        plugin.claim = Some(Box::new(|name, what| {
            if name != "a" || !is_on.get() {
                return Claim::Mine;
            }
            match what {
                Use::Keep => fs::remove_file(scratch.path("out/a")).unwrap(),
                Use::PutBack => off(),
            }
            Claim::Again
        }));
        scratch.drive(&mut plugin);
        starts.take();
        claims.take();
        is_on.set(true);
        if took_long {
            off();
            plugin.endless = vec!["a".to_owned()];
        }
        let ends = scratch.drive(&mut plugin);
        let claims = claims.take();
        let what = format!("{took_long}: {starts:?}, {ends:?}, {claims:?}");
        let says = if took_long { "it took longer than its" } else { "it started 18 times in this run" };
        assert!(matches!(&ends["a"], End::Failed(_, why) if why.contains(says)), "{what}");
        assert!(claims.iter().any(|line| line == "a PutBack Again"), "{what}");
        assert_eq!(held(&claims), BTreeSet::new(), "{what}");
        let after = claims.iter().rposition(|line| line == "a PutBack Again").unwrap();
        let place = |what: &str| claims[after..].iter().position(|line| line == what);
        let (gone, starts) = (place("a let go").unwrap(), place("last starts"));
        assert!(starts.map_or(took_long, |starts| gone < starts), "{what}");
    }
}
