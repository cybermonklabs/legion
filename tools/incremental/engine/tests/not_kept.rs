//! What must never be kept, and what must be. Each test names the wrong keep that it would show.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{
    Answer, Asked, Complete, Ended, Full, Given, Output, Part, Question, Ran, Unit, Use, Verdict, Why,
};
use incremental::reason::{Excluded, NotUsed};
use incremental::store::{LOOKED_AT, Store, Withdrawal};
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs::{self, File};
use std::io::Write as _;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::Path;
use std::time::Duration;

#[test]
fn a_new_empty_item_in_a_list_that_a_layer_covers() {
    let scratch = Scratch::new();
    scratch.write("parts/b", "b");
    let question = own("all of", "parts");
    let all = || names(&scratch.path("parts")).join(" ");
    let rests_on = || {
        let files = names(&scratch.path("parts")).into_iter().map(|name| file(&format!("parts/{name}")));
        [Question::Dir("parts".to_owned())].into_iter().chain(files).collect::<Vec<_>>()
    };
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == question { layer(&all(), &rests_on()) } else { yes(asked) }
    };
    let run = |name: &str| done(name, vec![got(question.clone(), &all())]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("parts/a", "");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &question));
}

#[test]
fn an_answer_whose_list_nobody_called_complete() {
    let scratch = Scratch::new();
    scratch.write("parts/b", "b");
    let question = own("all of", "parts");
    let all = || names(&scratch.path("parts")).join(" ");
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked != question {
            return yes(asked);
        }
        let answer = Some(Answer::Found(all()));
        Given::Full(Full { answer, rests_on: vec![file("parts/b")], ..full() })
    };
    let run = |name: &str| done(name, vec![got(question.clone(), &all())]);
    let mut plugin = Closures::new(vec![unit("u"), needs("v", &["u"])], answer, run);
    let mut engine = scratch.engine(&mut plugin);
    drive(&mut engine, &[], 1).unwrap();
    assert_eq!(drive(&mut engine, &[], 1).unwrap()["u"], KEPT);
    scratch.write("parts/a", "");
    assert!(ran_for(&drive(&mut engine, &[], 1).unwrap()["u"], &question));
}

#[test]
fn a_unit_that_the_plugin_forbids_to_keep() {
    let scratch = Scratch::new();
    let may = Cell::new(true);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::MayKeep(_) if !may.get() => Given::Answer(Answer::Unknown),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    may.set(false);
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &Question::MayKeep("u".to_owned())));
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &Question::MayKeep("u".to_owned())));
}

#[test]
fn a_unit_that_the_plugin_forbids_to_keep_when_every_answer_is_a_layer() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    let may = Cell::new(true);
    let question = own("text of", "a");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::MayKeep(_) if !may.get() => layer("no longer", &[]),
        Question::MayKeep(_) => layer("yes", &[file("a")]),
        _ if *asked == question => layer("1", &[file("a")]),
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![got(question.clone(), "1")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    let mut engine = scratch.engine(&mut plugin);
    drive(&mut engine, &[], 1).unwrap();
    assert_eq!(drive(&mut engine, &[], 1).unwrap()["u"], KEPT);
    may.set(false);
    let ends = drive(&mut engine, &[], 1).unwrap();
    assert!(ran_for(&ends["u"], &Question::MayKeep("u".to_owned())), "{ends:?}");
    drop(engine);
    assert_eq!(plugin.times(&question), 1);
}

#[test]
fn a_result_that_was_withdrawn_and_allowed_again_before_it_was_given_out() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    let units = [unit("u")];
    assert!(matches!(engine.hold(&units).unwrap()[..], [Verdict::Keep { .. }]));
    assert!(matches!(engine.give("u").unwrap(), Ok(Verdict::Keep { .. })));
    let other = scratch.store();
    assert_eq!(other.withdraw(&Withdrawal::Off { why: "a doubt".to_owned() }).unwrap(), 1);
    assert_eq!(other.withdraw(&Withdrawal::On).unwrap(), 2);
    assert!(matches!(engine.give("u").unwrap(), Ok(Verdict::Run(Why::Excluded(_)))));
    assert!(matches!(engine.hold(&units).unwrap()[..], [Verdict::Keep { .. }]));
    assert!(matches!(engine.give("u").unwrap(), Ok(Verdict::Keep { .. })));
}

#[test]
fn an_output_that_was_restored_before_its_record_was_withdrawn() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let withdrawn = Cell::new(false);
    let run = |name: &str| {
        if name == "late" && !withdrawn.get() && scratch.read("in") == "2" {
            let store = scratch.store();
            let id = store.records("early")[0].id.clone();
            store.withdraw(&Withdrawal::Record { id, why: "a doubt".to_owned() }).unwrap();
            withdrawn.set(true);
        }
        scratch.write(name, "text");
        let asked = if name == "late" { vec![Asked::Alone(file("in"))] } else { Vec::new() };
        with_path(done(name, asked), "text", name)
    };
    let mut plugin = Closures::new(vec![unit("early"), needs("late", &["early"])], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fs::remove_file(scratch.path("early")).unwrap();
    scratch.write("in", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(withdrawn.get());
    assert!(ran_without(&ends["early"], "withdrawn", "a doubt"), "{ends:?}");
}

/// Each of the two results is good alone, and none says that the other makes something there too.
#[test]
fn two_results_of_which_one_has_its_output_where_the_other_has_one() {
    for (first, second) in [("out", "out"), ("out", "out/b"), ("out/b", "out"), ("out/b", "out/b")] {
        let scratch = Scratch::new();
        let run = |name: &str| {
            // So that the time of the file says that it was written after the unit was decided.
            std::thread::sleep(Duration::from_millis(30));
            scratch.write("out/b", "text");
            with_path(done(name, Vec::new()), "text", if name == "a" { first } else { second })
        };
        let of =
            |names: &[&str]| Closures::new(names.iter().map(|name| unit(name)).collect(), |_, asked| yes(asked), run);
        for name in ["a", "b"] {
            assert!(scratch.drive(&mut of(&[name]))[name].is_good());
            assert_eq!(scratch.drive(&mut of(&[name]))[name], KEPT);
        }
        let ends = scratch.drive(&mut of(&["a", "b"]));
        let (kept, others): (Vec<_>, Vec<_>) = ends.iter().partition(|(_, end)| **end == KEPT);
        assert_eq!(kept.len(), 1, "{ends:?}");
        let is_shared = |why: &Excluded| kind_of(why) == "output/output_shared" && why.why.ends_with("too");
        let too = |end: &End| matches!(end, End::Failed(Why::Excluded(why), _) if is_shared(why));
        assert!(others.iter().all(|(_, end)| too(end)), "{ends:?}");
    }
}

/// Another program withdraws the one result after it was given out and before its last neighbour was. It does so as the
/// plug-in hears that the outputs of the neighbour come back, so that this comes at the same place each time: the objects
/// of a round are compared before any of them goes out, so a read of an object comes before the first one is given.
#[test]
fn a_result_that_is_withdrawn_while_those_after_it_are_given_out() {
    for withdraws in [false, true] {
        let scratch = Scratch::new();
        let run = |name: &str| {
            scratch.write(name, &format!("text of {name}"));
            with_path(done(name, Vec::new()), "text", name)
        };
        let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), run);
        scratch.drive(&mut plugin);
        fs::remove_file(scratch.path("b")).unwrap();
        let store = scratch.store();
        let id = store.records("a")[0].id.clone();
        let withdraw = Withdrawal::Record { id, why: "a doubt".to_owned() };
        let store_dir = scratch.store_dir();
        if withdraws {
            let other = move || {
                Store::open(&store_dir).unwrap().withdraw(&withdraw).unwrap();
            };
            plugin.comes_back = Some(("b".to_owned(), Box::new(other)));
        }
        let mut engine = scratch.engine(&mut plugin);
        engine.hold(&[unit("a"), unit("b")]).unwrap();
        let given = engine.give_all(&[("a", Use::PutBack), ("b", Use::PutBack)], |_| false).unwrap();
        for (name, (given, _)) in ["a", "b"].iter().zip(given) {
            let is_given = matches!(given, Ok(None));
            assert_eq!(is_given, !withdraws, "{name}: {given:?}");
            assert_eq!(engine.outputs(name).is_some(), is_given, "{name}");
        }
        assert_eq!(engine.made().count(), if withdraws { 0 } else { 2 });
    }
}

/// Its stamp changed, whatever its time says, so nobody may answer from the stamp alone.
#[test]
fn an_output_that_got_other_bytes_and_its_old_time_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(name, "text");
        with_path(done(name, Vec::new()), "text", name)
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let at = scratch.path("u");
    let time = fs::metadata(&at).unwrap().modified().unwrap();
    scratch.write("u", "else");
    File::options().write(true).open(&at).unwrap().set_modified(time).unwrap();
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Restored(_)));
    assert_eq!(scratch.read("u"), "text");
}

#[test]
fn an_answer_for_one_asker_that_another_asks() {
    let scratch = Scratch::new();
    scratch.write("list", "1");
    let question = own("instances of", "C");
    let seen_by_b = Cell::new("1");
    let answer = |asker: Option<&str>, asked: &Question| match asker {
        _ if *asked != question => yes(asked),
        None => by_asker(),
        Some("A") => layer("1", &[file("list")]),
        Some(_) => found(seen_by_b.get()),
    };
    let run = |name: &str| {
        let text = if name == "b" { seen_by_b.get() } else { "1" };
        done(name, vec![got(question.clone(), text)])
    };
    let mut plugin = Closures::new(vec![asker("a", "A"), asker("b", "B")], answer, run);
    let mut engine = scratch.engine(&mut plugin);
    drive(&mut engine, &[], 1).unwrap();
    let ends = drive(&mut engine, &[], 1).unwrap();
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    seen_by_b.set("2");
    let ends = drive(&mut engine, &[], 1).unwrap();
    assert_eq!(ends["a"], KEPT);
    assert!(ran_for(&ends["b"], &question), "{ends:?}");
}

#[test]
fn an_answer_that_rests_on_one_that_depends_on_the_asker() {
    let scratch = Scratch::new();
    let (above, below) = (own("above", "q"), own("below", "q"));
    let answer = |asker: Option<&str>, asked: &Question| {
        if *asked == below {
            asker.map_or(by_asker(), |asker| layer(asker, &[]))
        } else if *asked == above {
            layer(asker.unwrap_or("nobody"), std::slice::from_ref(&below))
        } else {
            yes(asked)
        }
    };
    let run = |name: &str| done(name, vec![got(above.clone(), &name.to_uppercase())]);
    let mut plugin = Closures::new(vec![asker("a", "A"), asker("b", "B")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
}

#[test]
fn an_equal_output_when_the_unit_also_asked_something_else_of_its_producer() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let (output, other) = (Question::Output("p".to_owned(), "text".to_owned()), own("size of", "p"));
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == other { found(&scratch.read("in")) } else { yes(asked) }
    };
    let run = |name: &str| match name {
        "p" => {
            scratch.write("out", "the same");
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out")
        }
        "only" => done(name, vec![Asked::Alone(output.clone())]),
        _ => done(name, vec![Asked::Alone(output.clone()), got(other.clone(), &scratch.read("in"))]),
    };
    let units = vec![unit("p"), needs("only", &["p"]), needs("both", &["p"])];
    let mut plugin = Closures::new(units, answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["p"], &file("in")));
    assert_eq!(ends["only"], KEPT);
    assert!(ran_for(&ends["both"], &other), "{ends:?}");
}

#[test]
fn a_unit_that_used_what_an_earlier_one_in_its_process_started() {
    let scratch = Scratch::new();
    scratch.write("server", "1");
    let run = |name: &str| {
        let asked = if name == "alone" { Vec::new() } else { vec![Asked::Alone(file("server"))] };
        done(name, asked)
    };
    let units = vec![asker("starts", "P"), asker("uses", "P"), unit("alone")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("server", "2");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["alone"], KEPT);
    assert!(ran_for(&ends["starts"], &file("server")));
    assert!(ran_for(&ends["uses"], &file("server")), "{ends:?}");
}

#[test]
fn a_unit_whose_process_did_something_before_it_that_changed() {
    let scratch = Scratch::new();
    scratch.write("start-up", "1");
    let units = vec![asker("a", "P"), asker("b", "P")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| done(name, Vec::new()));
    plugin.shared = vec![Asked::Alone(file("start-up"))];
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(plugin.started.borrow().len(), 1, "units with one asker run in one request");
    scratch.write("start-up", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| ran_for(end, &file("start-up"))), "{ends:?}");
}

#[test]
fn a_file_that_was_used_only_in_part_is_kept_when_its_other_parts_change() {
    let scratch = Scratch::new();
    scratch.write("module", "a=1\nb=1\n");
    let part = |name: &str| {
        let text = scratch.read("module");
        text.lines().find_map(|line| line.strip_prefix(name)).unwrap_or_default().to_owned()
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(_, of) => layer(&part(of), &[file("module")]),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        if name != "whole" {
            let asked = vec![got(own("part", name), &part(name))];
            ran.parts = vec![Part {
                files: vec!["module".to_owned()],
                asked,
                start: false,
                after: Vec::new(),
                by: Vec::new(),
                unless: Vec::new(),
            }];
        }
        ran
    };
    let units = vec![asker("a", "P"), asker("b", "P"), asker("whole", "P")];
    let mut plugin = Closures::new(units, answer, run);
    plugin.shared = vec![Asked::Alone(file("module"))];
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("module", "a=1\nb=2\n");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["a"], KEPT);
    assert!(ran_for(&ends["b"], &own("part", "b")), "{ends:?}");
    assert!(ran_for(&ends["whole"], &file("module")), "{ends:?}");
}

/// Test 13 of the contract where nobody watched: a part of the start hides nothing, and neither does one with programs. The
/// same part without these words hides the file.
#[test]
fn a_part_of_the_start_or_of_programs_hides_nothing_where_nobody_watched() {
    let cases = [(false, None, None), (true, None, None), (false, Some("/bin/cat"), None), (false, None, Some("last"))];
    for (start, by, unless) in cases {
        let [by, unless] = [by, unless].map(|one| one.map(str::to_owned).into_iter().collect::<Vec<String>>());
        let counts = start || !by.is_empty() || !unless.is_empty();
        let scratch = Scratch::new();
        scratch.write("module", "a=1\n");
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(..) => found("1"),
            _ => yes(asked),
        };
        let run = |name: &str| {
            let mut ran = done(name, Vec::new());
            let (files, asked) = (vec!["module".to_owned()], vec![got(own("part", name), "1")]);
            ran.parts = vec![Part { files, asked, start, after: Vec::new(), by: by.clone(), unless: unless.clone() }];
            ran
        };
        let mut plugin = Closures::new(vec![asker("a", "P")], answer, run);
        plugin.shared = vec![Asked::Alone(file("module"))];
        runs_then_keeps(&scratch, &mut plugin);
        scratch.write("module", "a=2\n");
        let ends = scratch.drive(&mut plugin);
        assert_eq!(ran_for(&ends["a"], &file("module")), counts, "{ends:?}");
        assert_eq!(ends["a"] == KEPT, !counts, "{ends:?}");
    }
}

#[test]
fn a_unit_that_skipped_itself() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        ran.word = Some("skipped".to_owned());
        ran.complete = Complete::No("it skipped itself".into());
        ran
    };
    let mut plugin = Closures::new(vec![unit("u"), needs("v", &["u"])], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(
        ends.values().all(|end| end.is_good() && ran_without(end, "incomplete/said", "it skipped itself")),
        "{ends:?}"
    );
}

#[test]
fn an_edit_that_was_undone_finds_its_older_record() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "2");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &file("in")));
    scratch.write("in", "1");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

/// The same after more runs of which none may be used than the engine looks at: tests that fail for a day, or that nobody records.
#[test]
fn an_edit_that_was_undone_after_many_runs_that_may_not_be_used() {
    let ends: [fn(Ran) -> Ran; 2] = [
        |ran| Ran { ended: Ended::Failed, ..ran },
        |ran| Ran { complete: Complete::No("nobody recorded it".into()), ..ran },
    ];
    for end in ends {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        let run = |name: &str| {
            let ran = done(name, vec![Asked::Alone(file("in"))]);
            if scratch.read("in") == "2" { end(ran) } else { ran }
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        runs_then_keeps(&scratch, &mut plugin);
        scratch.write("in", "2");
        for _ in 0..LOOKED_AT + 8 {
            let ends = scratch.drive(&mut plugin);
            assert!(!matches!(ends["u"], End::Kept(_)), "{ends:?}");
        }
        scratch.write("in", "1");
        runs_nothing(&scratch, &mut plugin);
    }
}

#[test]
fn an_answer_from_the_decision_before() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    assert!(matches!(engine.hold(&[unit("u")]).unwrap()[..], [Verdict::Keep { .. }]));
    scratch.write("in", "2");
    assert!(matches!(engine.hold(&[unit("u")]).unwrap()[..], [Verdict::Run(Why::Changed { .. })]));
}

#[test]
fn a_unit_that_failed_and_for_which_nothing_changed() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        ran.ended = Ended::Failed;
        ran.word = Some("skipped".to_owned());
        ran
    };
    let mut plugin = Closures::new(vec![unit("u"), needs("v", &["u"])], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    let why = Why::Excluded(Excluded::new(NotUsed::Failed, "it failed"));
    assert_eq!(ends["u"], End::Failed(why, "skipped".to_owned()));
    assert!(matches!(ends["v"], End::CannotRun(_)));
}

/// How often each unit of a plug-in started since the last call.
fn starts(plugin: &Closures) -> Vec<String> {
    let mut names: Vec<String> = plugin.started.borrow_mut().drain(..).flatten().map(|one| one.unit).collect();
    names.sort();
    names
}

/// Runs these units again though they hold, as `run --force` does.
fn drive_forced(scratch: &Scratch, plugin: &mut Closures, units: &[&str]) -> BTreeMap<String, End> {
    let mut engine = scratch.engine(plugin);
    engine.force(units.iter().map(|unit| (*unit).to_owned()));
    drive(&mut engine, &[], 4).unwrap()
}

/// A test that passes and fails with the same content is not kept as passed until a new run says so.
#[test]
fn a_result_after_a_run_with_the_same_content_that_failed() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let fails = Cell::new(false);
    let run = |name: &str| {
        let ended = if fails.get() { Ended::Failed } else { Ended::Done };
        Ran { ended, ..done(name, vec![Asked::Alone(file("in"))]) }
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fails.set(true);
    let ends = drive_forced(&scratch, &mut plugin, &["u"]);
    assert!(matches!(&ends["u"], End::Failed(Why::Excluded(why), _) if why.kind == NotUsed::Asked), "{ends:?}");
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Failed(..)), "it was kept: {ends:?}");
    fails.set(false);
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    runs_nothing(&scratch, &mut plugin);
}

/// The same where nothing of the run that failed may be kept or compared, as where nobody recorded it.
#[test]
fn a_result_after_a_run_that_nobody_recorded_with_the_same_content_that_failed() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let fails = Cell::new(false);
    let run = |name: &str| {
        if fails.get() {
            let complete = Complete::No("nobody recorded it".into());
            Ran { ended: Ended::Failed, complete, ..done(name, Vec::new()) }
        } else {
            done(name, vec![Asked::Alone(file("in"))])
        }
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fails.set(true);
    drive_forced(&scratch, &mut plugin, &["u"]);
    fails.set(false);
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "it was kept: {ends:?}");
    runs_nothing(&scratch, &mut plugin);
}

/// A result that was withdrawn does not come back by a run that passes and that nobody recorded: only by one that is recorded.
#[test]
fn a_withdrawn_result_waits_for_a_run_that_is_recorded() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let (fails, is_recorded) = (Cell::new(false), Cell::new(true));
    let run = |name: &str| {
        let ended = if fails.get() { Ended::Failed } else { Ended::Done };
        let complete = if is_recorded.get() { Complete::Yes } else { Complete::No("nobody recorded it".into()) };
        Ran { ended, complete, ..done(name, vec![Asked::Alone(file("in"))]) }
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fails.set(true);
    is_recorded.set(false);
    drive_forced(&scratch, &mut plugin, &["u"]);
    fails.set(false);
    for _ in 0..3 {
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["u"], End::Ran(..)), "it was kept: {ends:?}");
    }
    is_recorded.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "it was kept: {ends:?}");
    runs_nothing(&scratch, &mut plugin);
}

/// Two runs with the same answers gave different outputs. Where a third one fails, neither of the two is used again.
#[test]
fn each_result_with_the_same_answers_as_a_run_that_failed() {
    let scratch = Scratch::new();
    let gives = Cell::new(Some("one"));
    let run = |name: &str| {
        let ran = done(name, Vec::new());
        match gives.get() {
            Some(text) => Ran { outputs: [("text".to_owned(), Output::Text(text.to_owned()))].into(), ..ran },
            None => Ran { ended: Ended::Failed, ..ran },
        }
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    gives.set(Some("two"));
    drive_forced(&scratch, &mut plugin, &["u"]);
    runs_nothing(&scratch, &mut plugin);
    gives.set(None);
    drive_forced(&scratch, &mut plugin, &["u"]);
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Failed(..)), "it was kept: {ends:?}");
}

/// The unit failed with another content than the one that its record has, so that record says what it said before.
#[test]
fn a_result_stays_where_its_file_changed_while_the_unit_ran_and_failed() {
    let scratch = Scratch::new();
    scratch.write("in", "good");
    let edits = Cell::new(false);
    let run = |name: &str| {
        if edits.get() {
            scratch.write("in", "bad");
        }
        let ended = if scratch.read("in") == "bad" { Ended::Failed } else { Ended::Done };
        Ran { ended, ..done(name, vec![Asked::Alone(file("in"))]) }
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    edits.set(true);
    let ends = drive_forced(&scratch, &mut plugin, &["u"]);
    assert!(matches!(ends["u"], End::Failed(..)), "{ends:?}");
    edits.set(false);
    scratch.write("in", "good");
    runs_nothing(&scratch, &mut plugin);
}

/// A failure with one content says nothing of the result with another one.
#[test]
fn a_result_stays_where_the_unit_failed_after_an_edit() {
    let scratch = Scratch::new();
    scratch.write("in", "good");
    let run = |name: &str| {
        let ended = if scratch.read("in") == "bad" { Ended::Failed } else { Ended::Done };
        Ran { ended, ..done(name, vec![Asked::Alone(file("in"))]) }
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("in", "bad");
    let ends = drive_forced(&scratch, &mut plugin, &["u"]);
    assert!(matches!(ends["u"], End::Failed(..)), "{ends:?}");
    scratch.write("in", "good");
    runs_nothing(&scratch, &mut plugin);
}

/// Only the unit that failed loses its results: not the one that needs it and so never started, and not the one beside it.
#[test]
fn only_the_unit_that_failed_loses_its_result() {
    let scratch = Scratch::new();
    let fails = Cell::new(false);
    let run = |name: &str| {
        let ended = if fails.get() && name == "p" { Ended::Failed } else { Ended::Done };
        Ran { ended, ..done(name, Vec::new()) }
    };
    let units = vec![unit("p"), needs("behind", &["p"]), unit("beside")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fails.set(true);
    let ends = drive_forced(&scratch, &mut plugin, &["p", "behind", "beside"]);
    assert!(matches!(ends["behind"], End::CannotRun(_)) && matches!(ends["beside"], End::Ran(..)), "{ends:?}");
    fails.set(false);
    starts(&plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(End::is_good), "{ends:?}");
    assert_eq!(starts(&plugin), ["p"], "{ends:?}");
}

#[test]
fn an_output_that_was_edited_by_hand() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out/text", "made");
        with_path(done(name, Vec::new()), "all", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("out/text", "MADE");
    scratch.write("out/more", "");
    assert_eq!(scratch.drive(&mut plugin)["u"], RESTORED);
    assert_eq!((scratch.read("out/text").as_str(), names(&scratch.path("out")).len()), ("made", 1));
    for of_the_file in [true, false] {
        fs::remove_dir_all(scratch.path("out")).unwrap();
        for object in fs::read_dir(scratch.store_dir().join("objects")).unwrap() {
            let object = object.unwrap().path();
            match fs::read(&object).unwrap() == b"made" {
                true if of_the_file => fs::write(object, "damaged").unwrap(),
                false if !of_the_file => fs::write(object, "").unwrap(),
                _ => {}
            }
        }
        assert_eq!(scratch.drive(&mut plugin)["u"], End::Ran(Why::OutputLost("all".to_owned()), None));
        assert_eq!(scratch.read("out/text"), "made");
    }
}

/// `d` needs nothing of `c`, and nothing waits for it, so the order can decide it before `c` runs or while it runs. Either
/// way it ends as a unit that ran: its answer rests on what `c` makes, and a unit that was kept on the old one is decided
/// again at `c`'s end. The result is the one of the moment at which the unit was decided, and its record says which.
#[test]
fn an_answer_that_was_given_before_what_the_unit_needs_was_settled() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let question = own("gives", "X");
    let gives = || if scratch.path("c.out").exists() { scratch.read("c.out") } else { String::new() };
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == question { layer(&gives(), &[file("c.out")]) } else { yes(asked) }
    };
    let run = |name: &str| match name {
        "c" => {
            scratch.write("c.out", &scratch.read("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "c.out")
        }
        _ => done(name, vec![got(question.clone(), &gives())]),
    };
    let units = || vec![needs("b", &["c"]), unit("c"), needs("d", &[])];
    let mut plugin = Closures::new(units(), answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["b"], &ends["c"]), (&KEPT, &KEPT), "{ends:?}");
    scratch.write("in", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["c"], &file("in")));
    // `d` needs `c` for nothing. Whether it is decided before `c` ran or while it runs, it runs in this run: its own
    // answer rests on what `c` makes (`Reads::of`), so a keep on the old answer is decided again at `c`'s end.
    assert!(ran_for(&ends["d"], &question), "{ends:?}");
    assert!(ran_for(&ends["b"], &question), "{ends:?}");
    // What ran once with the new answer is kept in the next pass, whatever the order was.
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["b"], &ends["c"], &ends["d"]), (&KEPT, &KEPT, &KEPT), "{ends:?}");
}

#[test]
fn a_file_that_changed_while_the_unit_ran() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let known = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) if known.get() => value(serde_json::json!({"asks": [{"file": "in"}], "complete": true})),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let asked = if known.get() { Vec::new() } else { vec![Asked::Alone(file("in"))] };
        scratch.write("in", "2");
        done(name, asked)
    };
    for first in [false, true] {
        known.set(first);
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        scratch.drive(&mut plugin);
        let ends = scratch.drive(&mut plugin);
        assert!(ran_without(&ends["u"], "incomplete/changed", "changed while it ran"), "{ends:?}");
    }
}

/// A cache that links one object into several places: while the unit runs, its input gets one more name elsewhere. This moves
/// the time of a change of the input, which is no change of it. A file that has a new write time, or that is another one, has
/// changed: its content can have been another one while the unit ran. So has one that has no more names than before: whoever
/// puts another file at the path for a while and then the first one back leaves as many, and who removes a name leaves fewer.
/// A file that somebody may write holds with one name more only for a question about that file: its bytes are read once more
/// and compared with the answer. For a question about its directory it has changed.
#[test]
fn a_file_that_got_or_lost_a_link_while_the_unit_ran() {
    let later = || std::thread::sleep(Duration::from_millis(60));
    let mut wrong = Vec::new();
    for question in [file("dir/in"), Question::Tree("dir".to_owned())] {
        for (what, mode, is_kept) in [
            ("one link more", 0o444, true),
            ("one link less", 0o444, false),
            ("one link less and one more", 0o444, false),
            ("one link more, and somebody may write it", 0o644, matches!(question, Question::File(_))),
            ("one link less, and somebody may write it", 0o644, false),
            ("another write time", 0o444, false),
            ("another file", 0o444, false),
            ("one link alone", 0o444, false),
        ] {
            let scratch = Scratch::new();
            let (at, old) = (scratch.path("dir/in"), scratch.path("old"));
            let set = |path: &Path| fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
            scratch.write("dir/in", "1");
            set(&at);
            if what != "one link alone" {
                fs::hard_link(&at, &old).unwrap();
            }
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Asks(_) => value(serde_json::json!({"asks": [question.clone()], "complete": true})),
                _ => yes(asked),
            };
            let run = |name: &str| {
                later();
                match what {
                    // The mode once more: the time of a change moves, and the file keeps its one link.
                    "one link alone" => set(&at),
                    "another write time" => {
                        fs::set_permissions(&at, fs::Permissions::from_mode(0o644)).unwrap();
                        scratch.write("dir/in", "1");
                        set(&at);
                    }
                    "another file" => {
                        fs::remove_file(&at).unwrap();
                        scratch.write("dir/in", "1");
                        set(&at);
                        fs::hard_link(&at, scratch.path("newer")).unwrap();
                    }
                    _ if what.starts_with("one link less") => fs::remove_file(&old).unwrap(),
                    _ => {}
                }
                // So each of the others has more names than before, and is refused for what it is about.
                if what != "one link alone" && (!what.starts_with("one link less") || what.ends_with("one more")) {
                    fs::hard_link(&at, scratch.path("new")).unwrap();
                }
                later();
                done(name, Vec::new())
            };
            later();
            let mut plugin = Closures::new(vec![unit("u")], answer, run);
            scratch.drive(&mut plugin);
            let complete = scratch.store().records("u")[0].complete.clone();
            let has_changed = matches!(&complete, Complete::No(one) if one.why.contains("changed while it ran"));
            if (complete == Complete::Yes, has_changed) != (is_kept, !is_kept) {
                wrong.push(format!("{question:?} {what}: {complete:?}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

#[test]
fn a_run_that_asked_more_than_was_known_when_that_was_said_to_be_all() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(serde_json::json!({"asks": [], "complete": true})),
        _ => yes(asked),
    };
    let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["u"], "incomplete/not_foreseen", "not known before"), "{ends:?}");
}

#[test]
fn a_unit_whose_known_questions_are_others_now() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    let two = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) if two.get() => value(serde_json::json!({"asks": [{"file": "a"}, {"file": "b"}]})),
        Question::Asks(_) => value(serde_json::json!({"asks": [{"file": "a"}]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    two.set(true);
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &Question::Asks("u".to_owned())));
}

#[test]
fn units_that_a_unit_made() {
    let scratch = Scratch::new();
    scratch.write("list", "x y");
    let made = |asked: &Question| match asked {
        Question::Units(Some(_)) => {
            let units: Vec<Unit> = scratch.read("list").split(' ').map(unit).collect();
            Some(value(serde_json::json!(units)))
        }
        _ => None,
    };
    let units = vec![Unit { makes: true, ..unit("maker") }, needs("all", &["maker"])];
    let run = |name: &str| match name {
        "x" | "y" | "z" => done(name, Vec::new()),
        _ => done(name, vec![Asked::Alone(file("list"))]),
    };
    let mut plugin = Closures::new(units, |_, asked| made(asked).unwrap_or_else(|| yes(asked)), run);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("list", "y z");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends.keys().collect::<Vec<_>>(), ["all", "maker", "y", "z"]);
    assert_eq!((&ends["y"], &ends["z"]), (&KEPT, &End::Ran(Why::NoRecord, None)));
}

#[test]
fn an_answer_for_all_that_rests_on_one_that_depends_on_the_asker_since_today() {
    let scratch = Scratch::new();
    let (above, below) = (own("above", "q"), own("below", "q"));
    let since = Cell::new(false);
    let answer = |asker: Option<&str>, asked: &Question| {
        if *asked == below {
            match asker {
                None => {
                    Given::Full(Full { answer: Some(Answer::Found("1".to_owned())), by_asker: since.get(), ..full() })
                }
                Some(_) => found("2"),
            }
        } else if *asked == above {
            layer(if asker.is_some() { "sees 2" } else { "sees 1" }, std::slice::from_ref(&below))
        } else {
            yes(asked)
        }
    };
    let run = |name: &str| done(name, vec![got(above.clone(), "sees 1")]);
    let mut plugin = Closures::new(vec![asker("u", "A")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    since.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &above), "{ends:?}");
}

#[test]
fn an_answer_whose_file_changed_right_after_the_plugin_read_it() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let question = own("text", "in");
    let edit = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked != question {
            return yes(asked);
        }
        let given = layer(&scratch.read("in"), &[file("in")]);
        if edit.replace(false) {
            scratch.write("in", "2");
        }
        given
    };
    let run = |name: &str| done(name, vec![got(question.clone(), "1")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    edit.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &question), "all is looked at again, because the file changed: {ends:?}");
}

#[test]
fn a_record_that_was_withdrawn_while_the_decision_was_made() {
    let scratch = Scratch::new();
    let withdraw = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| {
        if withdraw.replace(false) {
            let store = scratch.store();
            let id = store.records("u")[0].id.clone();
            store.withdraw(&Withdrawal::Record { id, why: "a doubt".to_owned() }).unwrap();
        }
        yes(asked)
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    withdraw.set(true);
    let mut engine = scratch.engine(&mut plugin);
    let verdicts = engine.hold(&[unit("u")]).unwrap();
    assert!(
        matches!(&verdicts[..], [Verdict::Run(Why::Excluded(why))] if kind_of(why) == "withdrawn" && why.why.contains("a doubt")),
        "{verdicts:?}"
    );
}

#[test]
fn a_record_or_a_layer_of_another_version_of_the_plugin() {
    let scratch = Scratch::new();
    let question = own("text", "in");
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == question { layer("1", &[]) } else { yes(asked) }
    };
    let run = |name: &str| done(name, vec![got(question.clone(), "1")]);
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(plugin.times(&question), 1);
    plugin.version = "2";
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["u"], "version", "closures 1 made it, and this is closures 2"), "{ends:?}");
    assert_eq!(plugin.times(&question), 1, "a new version is not asked what an old one asked");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(plugin.times(&question), 2);
}

#[test]
fn a_file_that_the_kernel_makes_up_is_compared_by_its_content_alone() {
    let steady = file("/proc/sys/net/core/somaxconn");
    let moving = file("/proc/uptime");
    let known = Cell::new(false);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if known.get() => {
            let asks = [if unit == "steady" { &steady } else { &moving }];
            value(serde_json::json!({"asks": asks, "complete": true}))
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        fs::read_to_string("/proc/sys/net/core/somaxconn").unwrap();
        std::thread::sleep(Duration::from_millis(30));
        let asked = if name == "steady" { &steady } else { &moving };
        done(name, if known.get() { Vec::new() } else { vec![Asked::Alone(asked.clone())] })
    };
    for first in [false, true] {
        let scratch = Scratch::new();
        known.set(first);
        let mut plugin = Closures::new(vec![unit("moving"), unit("steady")], answer, run);
        // A file that nobody looked at before the run counts only from the second run on.
        for _ in 0..if first { 1 } else { 2 } {
            scratch.drive(&mut plugin);
        }
        let ends = scratch.drive(&mut plugin);
        assert_eq!(ends["steady"], KEPT, "{ends:?}");
        let is_excluded = |kind| ran_without(&ends["moving"], kind, "changed while");
        assert!(
            ran_for(&ends["moving"], &moving) || is_excluded("incomplete/changed") || is_excluded("moved"),
            "{ends:?}"
        );
    }
}

#[test]
fn a_unit_that_reads_what_another_makes_and_whose_plugin_does_not_say_so() {
    for (asks, output) in [
        (file("made/text"), "made/text"),
        (file("made/text"), "made"),
        (Question::Dir("made".to_owned()), "made/text"),
        (Question::Tree("made".to_owned()), "made/text"),
    ] {
        let scratch = Scratch::new();
        scratch.write("in", "1");
        scratch.write("made/other", "");
        let run = |name: &str| match name {
            "z" => {
                scratch.write("made/text", &scratch.read("in"));
                scratch.write(&format!("made/{}", scratch.read("in")), "");
                with_path(done(name, vec![Asked::Alone(file("in"))]), "text", output)
            }
            _ => done(name, vec![Asked::Alone(asks.clone())]),
        };
        let mut plugin = Closures::new(vec![unit("a"), unit("z")], |_, asked| yes(asked), run);
        scratch.drive(&mut plugin);
        scratch.drive(&mut plugin);
        assert_eq!(scratch.drive(&mut plugin)["a"], KEPT, "{asks:?}");
        scratch.write("in", "2");
        let ends = scratch.drive(&mut plugin);
        assert!(ran_for(&ends["z"], &file("in")) && ran_for(&ends["a"], &asks), "{asks:?}: {ends:?}");
        assert_eq!(scratch.drive(&mut plugin)["a"], KEPT, "{asks:?}");
    }
}

#[test]
fn two_units_that_read_what_the_other_makes_are_still_decided() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        let other = if name == "a" { "b" } else { "a" };
        scratch.write(name, "the same");
        with_path(done(name, vec![Asked::Alone(file(other))]), "text", name)
    };
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), run);
    for _ in 0..3 {
        scratch.drive(&mut plugin);
    }
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

/// `makes` writes `x` in one mode and `y` in another, and `reads` reads `x` without naming `makes`. When a mode comes back, an
/// older record of `makes` holds and brings back its `x`: `reads` has to be decided after that.
#[test]
fn a_unit_that_reads_what_an_older_record_of_another_one_brings_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        if name == "makes" {
            let mode = scratch.read("mode");
            let (path, text) = mode.split_once(' ').unwrap();
            scratch.write(path, text);
            return with_path(done(name, vec![got(own("mode", ""), &mode)]), "text", path);
        }
        scratch.write("seen", &scratch.read("x"));
        with_path(done(name, vec![Asked::Alone(file("x"))]), "text", "seen")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => found(&scratch.read("mode")),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("makes"), unit("reads")], answer, run);
    for mode in ["x one", "x two", "y three", "x one", "x one"] {
        std::thread::sleep(Duration::from_millis(30));
        scratch.write("mode", mode);
        let ends = scratch.drive(&mut plugin);
        assert_eq!(scratch.read("seen"), scratch.read("x"), "{mode}: {ends:?}");
    }
}

/// The same where it is a record of `reads` that is older than the newest ones which says that it reads `x`.
#[test]
fn a_unit_whose_older_record_reads_what_another_one_brings_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        if name == "makes" {
            let mode = scratch.read("mode");
            scratch.write("x", &mode);
            return with_path(done(name, vec![got(own("mode", ""), &mode)]), "text", "x");
        }
        let reads = scratch.read("reads");
        scratch.write("seen", &scratch.read(&reads));
        with_path(done(name, vec![got(own("reads", ""), &reads), Asked::Alone(file(&reads))]), "text", "seen")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, _) => found(&scratch.read(kind)),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("makes"), unit("reads")], answer, run);
    let mut builds = vec![("one", "z".to_owned()), ("two", "x".to_owned())];
    // So many that the record which reads `x` is among the older ones that a decision looks at, and not the newest.
    builds.extend((0..17).map(|other| ("two", format!("z{other}"))));
    builds.extend([("one", "x".to_owned()), ("one", "x".to_owned())]);
    for (mode, reads) in builds {
        std::thread::sleep(Duration::from_millis(30));
        scratch.write("mode", mode);
        scratch.write("reads", &reads);
        if reads != "x" {
            scratch.write(&reads, &format!("{reads} is made by nobody"));
        }
        let ends = scratch.drive(&mut plugin);
        assert_eq!(scratch.read("seen"), scratch.read(&reads), "{mode} {reads}: {ends:?}");
    }
}

/// A plug-in that watches nothing asks after its run whether the unit may use a path, or it is known before. What is so then
/// is not what the unit got, where the right was gone or given meanwhile. A name that comes to a directory is no such change,
/// but only who knew the answer before the run can tell.
#[test]
fn a_right_that_changed_while_the_unit_ran() {
    if unsafe { libc::geteuid() } == 0 {
        println!("not tried: root may use what nobody may");
        return;
    }
    let mode = |at: &Path, bits: u32| fs::set_permissions(at, fs::Permissions::from_mode(bits)).unwrap();
    let later = || std::thread::sleep(Duration::from_millis(60));
    // What happens meanwhile, whether the record may be used where the answer was known before, and where it was not, each
    // for a file and for a directory.
    let table = [
        ("nothing", [true, true], [true, true]),
        ("another name", [true, true], [true, false]),
        ("gone", [false, false], [false, false]),
        ("gone, and another name", [false, false], [false, false]),
        ("gone and back", [false, false], [false, false]),
        // Named limit: the name hides that the right was gone.
        ("gone and back, and another name", [false, true], [false, false]),
    ];
    let mut wrong = Vec::new();
    for (what, known, unknown) in table {
        for (is_known, holds) in [(true, known), (false, unknown)] {
            for (path, holds) in ["dir/in", "dir"].into_iter().zip(holds) {
                let scratch = Scratch::new();
                scratch.write("dir/in", "1");
                let at = scratch.path(path);
                let question = Question::May(path.to_owned(), "read".to_owned());
                let answer = |_: Option<&str>, asked: &Question| match asked {
                    Question::Asks(_) if is_known => {
                        value(serde_json::json!({"asks": [question.clone()], "complete": true}))
                    }
                    _ => yes(asked),
                };
                let run = |name: &str| {
                    later();
                    if what.starts_with("gone") {
                        mode(&at, 0o300);
                    }
                    if what.contains("back") {
                        later();
                        mode(&at, 0o700);
                    }
                    if what.contains("name") {
                        later();
                        scratch.write("dir/new", "");
                    }
                    later();
                    done(name, if is_known { Vec::new() } else { vec![Asked::Alone(question.clone())] })
                };
                later();
                let mut plugin = Closures::new(vec![unit("u")], answer, run);
                scratch.drive(&mut plugin);
                let complete = scratch.store().records("u")[0].complete.clone();
                mode(&at, 0o700);
                if (complete == Complete::Yes) != holds {
                    wrong.push(format!("{path}, {what}, known before: {is_known}: {complete:?}"));
                }
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// A plug-in's answer that rests on whether the unit may write a file (a log that the unit appends to) holds while another
/// process appends to that file as the unit is decided: content that somebody writes changes no right. A mode that changes
/// then is a change, as it is for a directory, and so is a right that is taken and then hidden by content written after it
/// through a file that was open before. Another file put in its place moves the time of the change of that file, as a mode
/// does: the unit runs, also where that file has the same rights.
///
/// The plug-in looks at the right itself, as Pivot's does, and each change comes after its look and before the engine's:
/// the engine looks at what an answer rests on once the answer came. So a right that is taken then, and hidden by a
/// write, is the same answer at the engine's look and at the end of the attempt; its times moved, so the decision gets one
/// more attempt, in which the plug-in sees the right as it is. Each row says how often the plug-in was asked in the
/// decision, and how many looks the engine made.
#[test]
fn a_file_that_another_process_writes_while_the_unit_is_decided() {
    if unsafe { libc::geteuid() } == 0 {
        println!("not tried: root may use what nobody may");
        return;
    }
    let table = [
        ("nothing", true),
        ("written", true),
        ("its mode", false),
        ("its right taken, then written", false),
        ("another file with the same rights in its place", false),
        ("another file that nobody may write in its place", false),
    ];
    let mut wrong = Vec::new();
    for (what, is_kept) in table {
        let scratch = Scratch::new();
        scratch.write("log", "");
        let at = scratch.path("log");
        let question = own("may_write", "log");
        let (deciding, made, asks) = (Cell::new(false), Cell::new(false), Cell::new(0));
        let open = fs::OpenOptions::new().append(true).open(&at).unwrap();
        let stamp = |at: &Path| {
            let there = fs::metadata(at).unwrap();
            (
                there.ino(),
                there.mode() & 0o777,
                (there.ctime(), there.ctime_nsec()) == (there.mtime(), there.mtime_nsec()),
            )
        };
        let before = stamp(&at);
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Own(kind, _) if kind == "may_write" => {
                let may = fs::OpenOptions::new().append(true).open(&at).is_ok();
                if deciding.get() {
                    asks.set(asks.get() + 1);
                    match what {
                        "written" => writeln!(&mut &open, "another").unwrap(),
                        "its mode" => fs::set_permissions(&at, fs::Permissions::from_mode(0o640)).unwrap(),
                        "its right taken, then written" => {
                            fs::set_permissions(&at, fs::Permissions::from_mode(0o444)).unwrap();
                            writeln!(&mut &open, "another").unwrap();
                        }
                        "nothing" => {}
                        _ => {
                            scratch.write("new", "another\n");
                            if what.contains("nobody") {
                                fs::set_permissions(scratch.path("new"), fs::Permissions::from_mode(0o444)).unwrap();
                            }
                            // Later than the content of that file, as when it was made before: in the same tick of the
                            // file system's clock both times can be equal.
                            std::thread::sleep(Duration::from_millis(60));
                            fs::rename(scratch.path("new"), &at).unwrap();
                        }
                    }
                    // The scene is what the row says: the times of the log are equal again where it was written last.
                    let now = stamp(&at);
                    made.set(match what {
                        "written" => now == (before.0, before.1, true),
                        "its mode" => now == (before.0, 0o640, false),
                        "its right taken, then written" => now == (before.0, 0o444, true),
                        "another file with the same rights in its place" => now.0 != before.0 && now.1 == before.1,
                        "another file that nobody may write in its place" => now.0 != before.0 && now.1 == 0o444,
                        _ => now == before,
                    });
                }
                let rests_on = vec![Question::May("log".to_owned(), "write".to_owned())];
                let answer = Some(Answer::Found(if may { "yes" } else { "refused" }.to_owned()));
                Given::Full(Full { answer, rests_on, complete: Complete::Yes, ..full() })
            }
            _ => yes(asked),
        };
        let run = |name: &str| done(name, vec![Asked::Got(question.clone(), Answer::Found("yes".to_owned()))]);
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        before_a_load();
        scratch.drive(&mut plugin);
        before_a_load();
        deciding.set(true);
        let looks = || {
            let line = incremental::profile::line(std::time::Instant::now());
            line["profile"]["classes"]["look"]["calls"].as_u64().unwrap_or(0)
        };
        let was = looks();
        let ends = scratch.drive(&mut plugin);
        let now = looks();
        println!("{what}: asked {} times, {} looks: {:?}", asks.get(), now - was, ends["u"]);
        if !made.get() {
            wrong.push(format!("{what}: the scene was not made: {:?} before, {:?} now", before, stamp(&at)));
        } else if (ends["u"] == KEPT) != is_kept {
            wrong.push(format!("{what}: {:?}", ends["u"]));
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}
