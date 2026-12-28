//! A run without the plug-in: where each fact on which a run of the whole project rested has the same answer, every unit is
//! kept, and an output that is missing is put back from the store (`run --if-unchanged`). The facts are what the engine
//! answers itself; an answer of the plug-in counts through what it said that it rests on.

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Answer, Asked, Complete, Ended, Full, Given, Question, Unit, Why};
use incremental::sets::{self, Done, Left, Settings};
use incremental::store::{Maker, Store, Withdrawal};
use incremental::world::{World, digest};
use serde_json::json;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;
use std::process::{Command, Output};

fn maker() -> Maker {
    Maker { plugin: "closures".to_owned(), version: "1".to_owned(), ..Maker::default() }
}

fn settings(pairs: &[(&str, &str)]) -> Settings {
    pairs.iter().map(|(name, value)| ((*name).to_owned(), (*value).to_owned())).collect()
}

/// Settles all units of the project, and keeps what that leaves for a run without the plug-in.
fn run(scratch: &Scratch, plugin: &mut Closures, settings: &Settings) -> (BTreeMap<String, End>, Left) {
    let mut engine = scratch.engine(plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    let left = engine.left(&ends, settings.clone()).unwrap();
    let mut store = engine.into_store();
    store.keep_left(left.clone()).unwrap();
    (ends, left)
}

/// Why no set holds, boxed: it is large.
type Outcome = Result<Done, Box<Why>>;

/// A run without the plug-in, for this maker.
fn unchanged_by(scratch: &Scratch, maker: &Maker, settings: &Settings) -> Outcome {
    let world = World::new(scratch.path(""));
    let mut store = Store::open_without_records(&scratch.store_dir()).unwrap();
    sets::unchanged(&world, &mut store, maker, settings).unwrap().map_err(Box::new)
}

fn unchanged(scratch: &Scratch, settings: &Settings) -> Outcome {
    unchanged_by(scratch, &maker(), settings)
}

fn reasons(left: &Left) -> Vec<String> {
    match left {
        Left::Reasons(reasons) => reasons.clone(),
        _ => Vec::new(),
    }
}

fn is_set(left: &Left) -> bool {
    matches!(left, Left::Set(_))
}

/// The ends of a run without the plug-in, where one holds.
fn ends(done: Outcome) -> BTreeMap<String, End> {
    match done {
        Ok(done) => done.ends,
        Err(why) => panic!("no set holds: {why:?}"),
    }
}

fn is_changed(done: &Outcome, question: &Question) -> bool {
    matches!(done, Err(why) if matches!(&**why, Why::Changed { question: changed, .. } if changed == question))
}

fn full_of(value: serde_json::Value, rests_on: &[Question]) -> Given {
    Given::Full(Full { value: Some(value), rests_on: rests_on.to_vec(), complete: Complete::Yes, ..full() })
}

/// How the plug-in of [`project`] answers.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Way {
    /// Each answer says all that it rests on.
    All,
    /// The code of `a` is given without what it rests on.
    CodeAlone,
    /// "May it be kept" is given without what it rests on.
    MayKeepAlone,
}

/// A project whose plug-in says of each answer all that it rests on: the units rest on `units.txt`, "may it be kept" on
/// `keep.txt`, the known questions of a unit on nothing, and its code on `<unit>.code`. Unit `a` writes `a.out` from `a.in`
/// and looks whether `a.extra` is there; `b` needs `a` and reads `a.out` by its path, and writes `b.out`. Where `b.code` says
/// `fail`, `b` fails; where `incomplete`, its record may miss something.
fn project<'a>(scratch: &'a Scratch, way: &'a Cell<Way>) -> Closures<'a> {
    for (path, text) in [("units.txt", "a b"), ("keep.txt", "yes"), ("a.code", "1"), ("b.code", "1"), ("a.in", "x")] {
        scratch.write(path, text);
    }
    let units = vec![unit("a"), needs("b", &["a"])];
    let listed = json!(units.clone());
    let answer = move |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => full_of(listed.clone(), &[file("units.txt")]),
        Question::MayKeep(_) if way.get() == Way::MayKeepAlone => found("yes"),
        Question::MayKeep(_) => layer(&scratch.read("keep.txt"), &[file("keep.txt")]),
        Question::Asks(unit) => full_of(json!({"asks": [own("code", unit)]}), &[]),
        Question::Own(kind, of) if kind == "code" => {
            let code = scratch.read(&format!("{of}.code"));
            if of == "a" && way.get() == Way::CodeAlone {
                found(&code)
            } else {
                layer(&code, &[file(&format!("{of}.code"))])
            }
        }
        _ => Given::Answer(Answer::Unknown),
    };
    let run = move |name: &str| {
        let code = scratch.read(&format!("{name}.code"));
        let mut asked = vec![got(own("code", name), &code)];
        if name == "a" {
            scratch.write("a.out", &scratch.read("a.in").to_uppercase());
            asked.extend([Asked::Alone(file("a.in")), Asked::Got(file("a.extra"), Answer::Absent)]);
            return with_path(done(name, asked), "out", "a.out");
        }
        scratch.write("b.out", &format!("b of {}", scratch.read("a.out")));
        asked.push(Asked::Alone(file("a.out")));
        let mut ran = with_path(done(name, asked), "out", "b.out");
        match code.as_str() {
            "fail" => (ran.ended, ran.word) = (Ended::Failed, Some("it says fail".to_owned())),
            "incomplete" => ran.complete = Complete::No("it went on from its last run".to_owned()),
            _ => {}
        }
        ran
    };
    Closures::new(units, answer, run)
}

/// Runs the project once, which leaves a set.
fn first_run(scratch: &Scratch, plugin: &mut Closures) {
    let (ends, left) = run(scratch, plugin, &Settings::new());
    assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
    assert!(is_set(&left), "{:?}", reasons(&left));
}

#[test]
fn with_nothing_changed_each_unit_is_kept_without_the_plug_in() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    let asked = plugin.asked.borrow().len();
    assert_eq!(ends(unchanged(&scratch, &Settings::new())), BTreeMap::from([("a".into(), KEPT), ("b".into(), KEPT)]));
    assert_eq!(plugin.asked.borrow().len(), asked, "the plug-in was asked nothing");
    // As often as nothing changes.
    assert_eq!(ends(unchanged(&scratch, &Settings::new())).len(), 2);
}

#[test]
fn an_edit_of_what_an_answer_of_the_plug_in_rests_on_is_a_change() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    scratch.write("a.code", "2");
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &file("a.code")));
    scratch.write("units.txt", "a b c");
    scratch.write("a.code", "1");
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &file("units.txt")));
}

#[test]
fn an_edit_of_a_file_that_a_unit_read_is_a_change_and_so_is_one_that_came() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    scratch.write("a.in", "y");
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &file("a.in")));
    scratch.write("a.in", "x");
    assert_eq!(ends(unchanged(&scratch, &Settings::new())).len(), 2, "an edit undone");
    scratch.write("a.extra", "");
    let done = unchanged(&scratch, &Settings::new());
    let is_absent =
        |why: &Why| matches!(why, Why::Changed { question, then: Answer::Absent, .. } if *question == file("a.extra"));
    assert!(matches!(&done, Err(why) if is_absent(why)), "{done:?}");
}

#[test]
fn an_answer_that_does_not_say_all_that_it_rests_on_leaves_no_set_and_the_run_says_which() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::CodeAlone);
    let mut plugin = project(&scratch, &way);
    let (_, left) = run(&scratch, &mut plugin, &Settings::new());
    let reasons = reasons(&left);
    assert!(reasons.iter().any(|why| why.starts_with("a: ") && why.contains(r#"{"own":["code","a"]}"#)), "{reasons:?}");
    assert!(!reasons.iter().any(|why| why.starts_with("b: ")), "{reasons:?}");
    assert!(unchanged(&scratch, &Settings::new()).is_err());
}

#[test]
fn may_it_be_kept_is_among_the_facts() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    scratch.write("keep.txt", "no");
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &file("keep.txt")));
    // Without what it rests on, no set holds.
    let other = Scratch::new();
    let way = Cell::new(Way::MayKeepAlone);
    let mut plugin = project(&other, &way);
    let (_, left) = run(&other, &mut plugin, &Settings::new());
    let reasons = reasons(&left);
    assert!(reasons.iter().any(|why| why.contains(r#"{"may_keep":"a"}"#)), "{reasons:?}");
    assert!(unchanged(&other, &Settings::new()).is_err());
}

#[test]
fn a_run_in_which_a_unit_failed_keeps_no_set() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    scratch.write("b.code", "fail");
    let (now, left) = run(&scratch, &mut plugin, &Settings::new());
    assert!(matches!(now["b"], End::Failed(..)), "{now:?}");
    assert!(matches!(left, Left::Nothing));
    // No set holds for what the failed run found, and that of the first run holds only where all is as it was then.
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &file("b.code")));
    scratch.write("b.code", "1");
    assert_eq!(ends(unchanged(&scratch, &Settings::new())), BTreeMap::from([("a".into(), KEPT), ("b".into(), KEPT)]));
}

#[test]
fn a_record_that_may_miss_something_leaves_no_set() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    scratch.write("b.code", "incomplete");
    let (ends, left) = run(&scratch, &mut plugin, &Settings::new());
    assert!(ends.values().all(End::is_good), "{ends:?}");
    let reasons = reasons(&left);
    assert!(reasons.iter().any(|why| why.starts_with("b: ") && why.contains("it went on")), "{reasons:?}");
    assert!(unchanged(&scratch, &Settings::new()).is_err());
}

#[test]
fn a_missing_output_is_put_back_and_one_with_other_bytes_is_a_change() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    fs::remove_file(scratch.path("b.out")).unwrap();
    let done = ends(unchanged(&scratch, &Settings::new()));
    assert_eq!(done, BTreeMap::from([("a".into(), KEPT), ("b".into(), RESTORED)]));
    assert_eq!(scratch.read("b.out"), "b of X");
    // Nothing is put over what lies there: the run that comes next decides about it.
    scratch.write("a.out", "edited by hand");
    let done = unchanged(&scratch, &Settings::new());
    assert!(is_changed(&done, &file("a.out")), "{done:?}");
    assert_eq!(scratch.read("a.out"), "edited by hand");
}

/// A unit that adds a line to what it wrote last, which it reads by its path. The output of an older set is put over that
/// of a newer one only where the older set then holds, and nothing is put over bytes that no set has.
#[test]
fn an_output_is_put_over_another_only_where_the_set_holds_and_never_over_bytes_that_no_set_has() {
    let scratch = Scratch::new();
    scratch.write("s.code", "1");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => full_of(json!([unit("s")]), &[]),
        Question::MayKeep(_) => layer("yes", &[]),
        Question::Asks(unit) => full_of(json!({"asks": [own("code", unit)]}), &[]),
        Question::Own(kind, _) if kind == "code" => layer(&scratch.read("s.code"), &[file("s.code")]),
        _ => Given::Answer(Answer::Unknown),
    };
    let run = |name: &str| {
        let code = scratch.read("s.code");
        let before = fs::read(scratch.path("log.txt")).ok();
        let seen = before.as_ref().map_or(Answer::Absent, |bytes| Answer::Found(digest(bytes)));
        let mut after = before.unwrap_or_default();
        after.extend_from_slice(format!("{code}\n").as_bytes());
        fs::write(scratch.path("log.txt"), &after).unwrap();
        let asked = vec![got(own("code", name), &code), Asked::Got(file("log.txt"), seen)];
        with_path(done(name, asked), "out", "log.txt")
    };
    let mut plugin = Closures::new(vec![unit("s")], answer, run);
    for code in ["1", "2"] {
        scratch.write("s.code", code);
        let (ends, left) = run_whole(&scratch, &mut plugin);
        assert!(ends.values().all(End::is_good) && is_set(&left), "{ends:?} {:?}", reasons(&left));
    }
    assert_eq!(scratch.read("log.txt"), "1\n2\n");
    // The code of the first run again: the newer set has another code. The older set's log is put over the newer one, and then
    // the log that the unit read is another one, so all is again as it was.
    scratch.write("s.code", "1");
    let done = unchanged(&scratch, &Settings::new());
    assert!(done.is_err(), "{done:?}");
    assert_eq!(scratch.read("log.txt"), "1\n2\n", "it is as it was");
    assert_eq!(asides(&scratch), Vec::<String>::new());
    // Bytes that no set has: nothing is put over them.
    scratch.write("s.code", "2");
    scratch.write("log.txt", "1\n2\n3\n");
    let done = unchanged(&scratch, &Settings::new());
    assert!(is_changed(&done, &file("log.txt")), "{done:?}");
    assert_eq!(scratch.read("log.txt"), "1\n2\n3\n");
}

/// What the engine left beside an output in the project.
fn asides(scratch: &Scratch) -> Vec<String> {
    names(&scratch.path("")).into_iter().filter(|name| name.contains(".incremental-")).collect()
}

#[test]
fn an_output_is_put_back_only_with_the_bytes_of_its_record() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    let object = scratch.store_dir().join("objects").join(digest(b"b of X"));
    fs::write(&object, "b of Y").unwrap();
    fs::remove_file(scratch.path("b.out")).unwrap();
    assert!(unchanged(&scratch, &Settings::new()).is_err(), "the store does not have it as it was");
    assert!(!scratch.path("b.out").exists(), "nothing else is put there");
    fs::remove_file(&object).unwrap();
    assert!(unchanged(&scratch, &Settings::new()).is_err(), "the store does not have it");
    assert!(!scratch.path("b.out").exists());
}

#[test]
fn where_a_fact_changed_nothing_is_put_back() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    scratch.write("a.in", "y");
    fs::remove_file(scratch.path("b.out")).unwrap();
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &file("a.in")));
    assert!(!scratch.path("b.out").exists(), "the run that comes next makes it");
}

#[test]
fn an_answer_that_a_run_got_otherwise_than_the_plug_in_gives_after_it_leaves_no_set() {
    let scratch = Scratch::new();
    scratch.write("a.code", "1");
    // Nothing is known before the run: what the run got is asked after it.
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => full_of(json!([unit("a")]), &[]),
        Question::MayKeep(_) => layer("yes", &[]),
        Question::Asks(_) => full_of(json!({}), &[]),
        Question::Own(kind, of) if kind == "code" => layer(&scratch.read(&format!("{of}.code")), &[file("a.code")]),
        _ => Given::Answer(Answer::Unknown),
    };
    // It runs with code 2 and leaves code 3.
    let run = |name: &str| {
        scratch.write("a.code", "2");
        scratch.write("a.out", "made with 2");
        scratch.write("a.code", "3");
        with_path(done(name, vec![got(own("code", name), "2")]), "out", "a.out")
    };
    let mut plugin = Closures::new(vec![unit("a")], answer, run);
    let (_, left) = run_whole(&scratch, &mut plugin);
    let reasons = reasons(&left);
    assert!(reasons.iter().any(|why| why.starts_with("a: ") && why.contains(r#"{"own":["code","a"]}"#)), "{reasons:?}");
    assert!(unchanged(&scratch, &Settings::new()).is_err(), "what was made with 2 is not kept with 3");
}

/// Which units there are rests on the directory `locks`, and so does "may it be kept", through another answer. Both are asked
/// before the units run, and each unit then adds its lock there. Where `counts`, that other answer is how many locks there
/// are. Gives what the run leaves, and the questions that were asked after the last unit.
fn with_locks(scratch: &Scratch, counts: bool) -> (Left, Vec<Question>) {
    scratch.write("locks/old", "");
    let locks = [Question::Dir("locks".to_owned())];
    let units = vec![unit("a"), needs("b", &["a"])];
    let listed = json!(units.clone());
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => full_of(listed.clone(), &locks),
        Question::MayKeep(_) => layer("yes", &[own("locks", "all")]),
        Question::Asks(unit) => full_of(json!({"asks": [own("code", unit)]}), &[]),
        Question::Own(kind, _) if kind == "code" => layer("1", &[file("code")]),
        Question::Own(kind, _) if kind == "locks" => {
            let all = fs::read_dir(scratch.path("locks")).unwrap().count();
            layer(&if counts { all.to_string() } else { "locks".to_owned() }, &locks)
        }
        _ => Given::Answer(Answer::Unknown),
    };
    let last = Cell::new(0);
    let asked = std::rc::Rc::new(std::cell::RefCell::new(Vec::new()));
    let run = |name: &str| {
        scratch.write(&format!("locks/{name}"), "");
        let out = format!("{name}.out");
        scratch.write(&out, name);
        last.set(asked.borrow().len());
        with_path(done(name, vec![got(own("code", name), "1")]), "out", &out)
    };
    let answer = |asker: Option<&str>, question: &Question| {
        asked.borrow_mut().push(question.clone());
        answer(asker, question)
    };
    let mut plugin = Closures::new(units, answer, run);
    let (ends, left) = run_whole(scratch, &mut plugin);
    assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
    let after = asked.borrow().iter().skip(last.get()).cloned().collect();
    (left, after)
}

#[test]
fn an_answer_that_rests_on_what_a_unit_changed_is_asked_again_and_the_set_holds() {
    let scratch = Scratch::new();
    let (left, after) = with_locks(&scratch, false);
    assert!(is_set(&left), "{:?}", reasons(&left));
    assert_eq!(ends(unchanged(&scratch, &Settings::new())), BTreeMap::from([("a".into(), KEPT), ("b".into(), KEPT)]));
    assert_eq!(after.len(), 2, "only what rests on the directory itself: {after:?}");
    assert!(after.contains(&Question::Units(None)) && after.contains(&own("locks", "all")), "{after:?}");
    // It still is a fact.
    scratch.write("locks/c", "");
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &Question::Dir("locks".to_owned())));
}

#[test]
fn an_answer_that_a_unit_made_another_one_leaves_no_set() {
    let scratch = Scratch::new();
    let (left, _) = with_locks(&scratch, true);
    let reasons = reasons(&left);
    let why = r#"the answer to {"own":["locks","all"]} changed while the units were settled"#;
    assert!(reasons.iter().any(|one| one.contains(why)), "{reasons:?}");
    assert!(unchanged(&scratch, &Settings::new()).is_err());
}

#[test]
fn what_an_output_that_is_put_back_changes_is_looked_at_anew() {
    let scratch = Scratch::new();
    scratch.write("a.in", "x");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => full_of(json!([unit("a"), needs("b", &["a"])]), &[]),
        Question::MayKeep(_) => layer("yes", &[]),
        Question::Asks(_) => full_of(json!({}), &[]),
        _ => Given::Answer(Answer::Unknown),
    };
    let run = |name: &str| {
        if name == "a" {
            scratch.write("out/a/a.txt", &scratch.read("a.in"));
            return with_path(done(name, vec![Asked::Alone(file("a.in"))]), "out", "out/a/a.txt");
        }
        // It lists what is in the directory of `a`'s output.
        scratch.write("b.txt", "b");
        with_path(done(name, vec![Asked::Alone(Question::Tree("out".to_owned()))]), "out", "b.txt")
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], answer, run);
    let (ends, left) = run_whole(&scratch, &mut plugin);
    assert!(ends.values().all(End::is_good) && is_set(&left), "{ends:?} {:?}", reasons(&left));
    fs::remove_file(scratch.path("out/a/a.txt")).unwrap();
    let done = ends_of(unchanged(&scratch, &Settings::new()));
    assert_eq!(done, BTreeMap::from([("a".into(), RESTORED), ("b".into(), KEPT)]));
    // The same, and someone put another file there: once `a.txt` is back, what `b` listed is still another one. What was put
    // back where nothing lay goes again, with the directory that it made.
    fs::remove_dir_all(scratch.path("out/a")).unwrap();
    scratch.write("out/other.txt", "");
    let done = unchanged(&scratch, &Settings::new());
    assert!(is_changed(&done, &Question::Tree("out".to_owned())), "{done:?}");
    assert!(!scratch.path("out/a").exists(), "what was put back goes again");
}

fn run_whole(scratch: &Scratch, plugin: &mut Closures) -> (BTreeMap<String, End>, Left) {
    run(scratch, plugin, &Settings::new())
}

fn ends_of(done: Outcome) -> BTreeMap<String, End> {
    ends(done)
}

#[test]
fn a_withdrawal_since_the_set_was_made_is_a_change() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    let store = scratch.store();
    store.withdraw(&Withdrawal::Off { why: "a test".to_owned() }).unwrap();
    store.withdraw(&Withdrawal::On).unwrap();
    assert!(unchanged(&scratch, &Settings::new()).is_err());
}

#[test]
fn an_edit_undone_finds_the_set_from_before_it_among_the_last_five() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    first_run(&scratch, &mut plugin);
    scratch.write("a.in", "y");
    first_run(&scratch, &mut plugin);
    scratch.write("a.in", "x");
    let done = ends(unchanged(&scratch, &Settings::new()));
    assert_eq!(done, BTreeMap::from([("a".into(), RESTORED), ("b".into(), RESTORED)]));
    assert_eq!((scratch.read("a.out"), scratch.read("b.out")), ("X".to_owned(), "b of X".to_owned()));
    assert_eq!(asides(&scratch), Vec::<String>::new(), "what lay there goes");
    for text in ["0", "1", "2", "3", "4"] {
        scratch.write("a.in", text);
        first_run(&scratch, &mut plugin);
    }
    scratch.write("a.in", "x");
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &file("a.in")), "five newer sets hold no older one");
    scratch.write("a.in", "0");
    assert_eq!(ends(unchanged(&scratch, &Settings::new())).len(), 2);
}

#[test]
fn other_settings_or_another_version_of_the_plug_in_are_a_change() {
    let scratch = Scratch::new();
    let way = Cell::new(Way::All);
    let mut plugin = project(&scratch, &way);
    let given = settings(&[("fact python", "3.12")]);
    let (_, left) = run(&scratch, &mut plugin, &given);
    assert!(is_set(&left));
    assert_eq!(ends(unchanged(&scratch, &given)).len(), 2);
    assert!(unchanged(&scratch, &settings(&[("fact python", "3.13")])).is_err());
    assert!(unchanged(&scratch, &settings(&[("fact python", "3.12"), ("fact more", "1")])).is_err());
    assert!(unchanged(&scratch, &Settings::new()).is_err());
    let other = Maker { version: "2".to_owned(), ..maker() };
    assert!(unchanged_by(&scratch, &other, &given).is_err());
}

#[test]
fn a_unit_that_makes_others_has_its_line_also_without_the_plug_in() {
    let scratch = Scratch::new();
    scratch.write("list.txt", "one two");
    let maker_unit = Unit { makes: true, ..unit("m") };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => full_of(json!([maker_unit.clone()]), &[]),
        Question::Units(Some(_)) => {
            let made: Vec<Unit> = scratch.read("list.txt").split(' ').map(unit).collect();
            let text = Some(format!("{} units", made.len()));
            Given::Full(Full { text, ..full_of_full(json!(made), &[file("list.txt")]) })
        }
        Question::MayKeep(_) => layer("yes", &[]),
        Question::Asks(_) => full_of(json!({}), &[]),
        _ => Given::Answer(Answer::Unknown),
    };
    let run = |name: &str| done(name, vec![]);
    let mut plugin = Closures::new(vec![maker_unit.clone()], answer, run);
    let (ends, left) = run_whole(&scratch, &mut plugin);
    assert_eq!(ends.len(), 3, "{ends:?}");
    assert!(is_set(&left), "{:?}", reasons(&left));
    let done = unchanged(&scratch, &Settings::new()).unwrap();
    assert_eq!(done.ends.len(), 3);
    assert_eq!(done.lines, vec![("m".to_owned(), "2 units".to_owned())]);
    scratch.write("list.txt", "one two three");
    assert!(is_changed(&unchanged(&scratch, &Settings::new()), &file("list.txt")));
}

fn full_of_full(value: serde_json::Value, rests_on: &[Question]) -> Full {
    Full { value: Some(value), rests_on: rests_on.to_vec(), complete: Complete::Yes, ..full() }
}

// The command line, with the toy plug-in, whose every answer says what it rests on.

fn engine(scratch: &Scratch, args: &[&str], tail: &[&str]) -> Output {
    let mut command = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
    command.args(args).arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path("")).args(tail);
    command.env_remove("INCREMENTAL_PROFILE");
    command.output().unwrap()
}

const TOY: &str = env!("CARGO_BIN_EXE_toy-plugin");

fn text(bytes: &[u8]) -> String {
    String::from_utf8_lossy(bytes).into_owned()
}

#[test]
fn run_if_unchanged_keeps_each_unit_and_starts_no_plug_in() {
    let scratch = Scratch::new();
    scratch.write("lines.txt", "one\ntwo\n");
    let first = engine(&scratch, &["run"], &["--", TOY]);
    assert!(first.status.success(), "{}", text(&first.stderr));
    // No plug-in is named, so none can start.
    let done = engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=1"], &[]);
    assert_eq!(done.status.code(), Some(0), "{}", text(&done.stderr));
    let vouches = "nothing that it used changed; the plug-in vouches that this is all";
    let lines: Vec<String> =
        ["count", "first", "upper"].iter().map(|unit| format!("kept      {unit}: {vouches}")).collect();
    assert_eq!(text(&done.stdout), lines.join("\n") + "\n");
    fs::remove_file(scratch.path("upper.txt")).unwrap();
    let done = engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=1"], &[]);
    assert_eq!(done.status.code(), Some(0), "{}", text(&done.stderr));
    assert!(text(&done.stdout).contains(&format!("restored  upper: {vouches}")), "{}", text(&done.stdout));
    assert_eq!(scratch.read("upper.txt"), "ONE\nTWO\n");
}

/// The same as in a run with the plug-in: a unit kept on a record made with another text for a name given now says it.
#[test]
fn run_if_unchanged_says_where_a_record_was_made() {
    let scratch = Scratch::new();
    scratch.write("lines.txt", "one\n");
    assert!(engine(&scratch, &["run", "--by", "directory=/old"], &["--", TOY]).status.success());
    let unchanged = |by: &str| {
        let done = engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=1", "--by", by], &[]);
        assert_eq!(done.status.code(), Some(0), "{}", text(&done.stderr));
        text(&done.stdout)
    };
    let elsewhere = unchanged("directory=/new");
    assert!(elsewhere.contains("kept      upper: from directory=/old: nothing that it used changed"), "{elsewhere}");
    let here = unchanged("directory=/old");
    assert!(here.contains("kept      upper: nothing that it used changed"), "{here}");
}

#[test]
fn where_no_set_holds_it_says_why_and_nothing_else_and_ends_with_3() {
    let scratch = Scratch::new();
    scratch.write("lines.txt", "one\n");
    let none = engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=1"], &[]);
    assert_eq!(none.status.code(), Some(3), "{}", text(&none.stderr));
    assert!(none.stdout.is_empty() && !none.stderr.is_empty());
    assert!(engine(&scratch, &["run"], &["--", TOY]).status.success());
    scratch.write("lines.txt", "two\n");
    let changed = engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=1"], &[]);
    assert_eq!(changed.status.code(), Some(3), "{}", text(&changed.stderr));
    assert!(changed.stdout.is_empty());
    assert!(text(&changed.stderr).contains("lines.txt"), "{}", text(&changed.stderr));
}

#[test]
fn one_more_fact_or_another_version_is_no_run_without_the_plug_in() {
    let scratch = Scratch::new();
    scratch.write("lines.txt", "one\n");
    assert!(engine(&scratch, &["run", "--fact", "python=3.12"], &["--", TOY]).status.success());
    let same = engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=1", "--fact", "python=3.12"], &[]);
    assert_eq!(same.status.code(), Some(0), "{}", text(&same.stderr));
    let more = ["run", "--if-unchanged", "--maker", "toy=1", "--fact", "python=3.12", "--fact", "colour=1"];
    assert_eq!(engine(&scratch, &more, &[]).status.code(), Some(3));
    let other = engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=2", "--fact", "python=3.12"], &[]);
    assert_eq!(other.status.code(), Some(3));
}

/// Another fact, other variables given, or something else accepted than in the last run: no set holds, and it ends with 3.
#[test]
fn another_fact_give_or_accept_than_in_the_last_run_ends_with_3() {
    let scratch = Scratch::new();
    scratch.write("lines.txt", "one\n");
    let options = ["--fact", "python=3.12", "--give", "HOME", "--accept", "host: uname"];
    assert!(engine(&scratch, &[&["run"][..], &options].concat(), &["--", TOY]).status.success());
    let bare = ["run", "--if-unchanged", "--maker", "toy=1"];
    let same = engine(&scratch, &[&bare[..], &options].concat(), &[]);
    assert_eq!(same.status.code(), Some(0), "{}", text(&same.stderr));
    let others: [[&str; 6]; 3] = [
        ["--fact", "python=3.13", "--give", "HOME", "--accept", "host: uname"],
        ["--fact", "python=3.12", "--give", "USER", "--accept", "host: uname"],
        ["--fact", "python=3.12", "--give", "HOME", "--accept", "host: cpus"],
    ];
    for other in others {
        let done = engine(&scratch, &[&bare[..], &other].concat(), &[]);
        assert_eq!(done.status.code(), Some(3), "{other:?}: {}", text(&done.stderr));
    }
}

#[test]
fn a_variable_that_the_plug_in_gets_is_a_fact() {
    let scratch = Scratch::new();
    scratch.write("lines.txt", "one\n");
    let with = |value: &str, args: &[&str], tail: &[&str]| {
        let mut command = Command::new(env!("CARGO_BIN_EXE_incremental-engine"));
        command.args(args).arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
        command.args(["--give", "COLOUR"]).args(tail).env("COLOUR", value).env_remove("INCREMENTAL_PROFILE");
        command.output().unwrap()
    };
    assert!(with("red", &["run"], &["--", TOY]).status.success());
    let args = ["run", "--if-unchanged", "--maker", "toy=1"];
    assert_eq!(with("red", &args, &[]).status.code(), Some(0));
    assert_eq!(with("blue", &args, &[]).status.code(), Some(3));
}

#[test]
fn run_if_unchanged_is_for_the_whole_project_and_needs_the_maker() {
    let scratch = Scratch::new();
    scratch.write("lines.txt", "one\n");
    assert!(engine(&scratch, &["run"], &["--", TOY]).status.success());
    assert_eq!(engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=1", "upper"], &[]).status.code(), Some(2));
    assert_eq!(engine(&scratch, &["run", "--if-unchanged"], &[]).status.code(), Some(2));
}

/// The edit goes before the forced run, so that no older record holds after it.
#[test]
fn run_force_runs_each_unit_and_the_next_run_keeps_what_it_made() {
    let scratch = Scratch::new();
    let is_each = |done: &Output, how: &str| {
        let said = text(&done.stdout);
        done.status.success() && said.lines().count() == 3 && said.lines().all(|line| line.starts_with(how))
    };
    scratch.write("lines.txt", "one\n");
    assert!(engine(&scratch, &["run"], &["--", TOY]).status.success());
    scratch.write("lines.txt", "two\n");
    for says in ["lines.txt", "it was asked to run"] {
        let status = engine(&scratch, &["status", "--force"], &["--", TOY]);
        assert!(text(&status.stdout).contains(says), "{}{}", text(&status.stdout), text(&status.stderr));
        let done = engine(&scratch, &["run", "--force"], &["--", TOY]);
        assert!(is_each(&done, "ran "), "{}{}", text(&done.stdout), text(&done.stderr));
    }
    let next = engine(&scratch, &["run"], &["--", TOY]);
    assert!(is_each(&next, "kept "), "{}{}", text(&next.stdout), text(&next.stderr));
    let unchanged = engine(&scratch, &["run", "--if-unchanged", "--maker", "toy=1"], &[]);
    assert!(is_each(&unchanged, "kept "), "{}{}", text(&unchanged.stdout), text(&unchanged.stderr));
    let both = engine(&scratch, &["run", "--if-unchanged", "--force", "--maker", "toy=1"], &[]);
    assert_eq!(both.status.code(), Some(2));
}

/// The set of the run before it names what each unit gave then. A forced run of one unit, or one with another setting,
/// leaves no set that would come before that one.
#[test]
fn after_run_force_no_older_set_puts_an_older_result_back() {
    for forced in [&["run", "--force", "--fact", "option=1"][..], &["run", "--force", "upper"]] {
        let scratch = Scratch::new();
        scratch.write("lines.txt", "one\n");
        let bare = ["run", "--if-unchanged", "--maker", "toy=1"];
        assert!(engine(&scratch, &["run"], &["--", TOY]).status.success());
        assert_eq!(engine(&scratch, &bare, &[]).status.code(), Some(0));
        assert!(engine(&scratch, forced, &["--", TOY]).status.success());
        assert_eq!(engine(&scratch, &bare, &[]).status.code(), Some(3), "{forced:?}");
        assert!(engine(&scratch, &["run"], &["--", TOY]).status.success());
        assert_eq!(engine(&scratch, &bare, &[]).status.code(), Some(0), "{forced:?}");
    }
}
