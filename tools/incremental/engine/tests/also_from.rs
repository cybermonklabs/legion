//! A store that takes the results of another one too: they serve as its own, and nothing is written there.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{Asked, Asks, Complete, Question, Seen, Used, Why};
use incremental::store::{Maker, Store, Withdrawal};
use incremental::world::World;
use serde_json::json;
use std::collections::BTreeMap;
use std::fs;
use std::path::Path;

/// Each file below a directory with its content.
fn all(dir: &Path) -> BTreeMap<String, Vec<u8>> {
    let mut found = BTreeMap::new();
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            found.extend(all(&path));
        } else {
            found.insert(path.display().to_string(), fs::read(&path).unwrap());
        }
    }
    found
}

/// Settles the unit with a store of its own, to which the main one lends its results where `lends` says so.
fn apart(scratch: &Scratch, plugin: &mut Closures, lends: bool) -> End {
    let mut store = Store::open(&scratch.path("apart")).unwrap();
    if lends {
        store.also_from(&scratch.store_dir()).unwrap();
    }
    plugin.root = Some(scratch.path(""));
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(plugin), Maker::default()).unwrap();
    drive(&mut engine, &[], 1).unwrap().remove("u").unwrap()
}

#[test]
fn results_of_another_store_serve_and_nothing_is_written_there() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(json!(Asks { asks: vec![file("in")], complete: Complete::Yes })),
        _ => yes(asked),
    };
    let run = |name: &str| {
        scratch.write("out", &format!("made of {}", scratch.read("in")));
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    let before = all(&scratch.store_dir());

    assert_eq!(apart(&scratch, &mut plugin, true), KEPT);
    fs::remove_file(scratch.path("out")).unwrap();
    assert_eq!(apart(&scratch, &mut plugin, true), RESTORED, "the content comes from there too");
    assert_eq!(scratch.read("out"), "made of 1");

    scratch.write("in", "2");
    assert!(matches!(apart(&scratch, &mut plugin, true), End::Ran(..)));
    assert_eq!(apart(&scratch, &mut plugin, true), KEPT, "its own newer result serves beside the other's");
    assert_eq!(all(&scratch.store_dir()), before, "the other store is as it was");
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)), "and knows nothing of the run apart");
}

/// What a record of another store says that its unit saw, and which keys it used, are read there too.
#[test]
fn a_result_that_rests_on_what_its_unit_saw_in_part_serves_from_another_store() {
    let scratch = Scratch::new();
    scratch.write("seen", "1");
    let run = |name: &str| {
        scratch.write("out", "1");
        let mut ran = with_path(done(name, Vec::new()), "text", "out");
        ran.used = Some(Used { keys: vec![(vec![1], vec![2])], list: false });
        ran
    };
    let sees = || {
        let mut sees = unit("u");
        sees.sees = Some(vec![Seen::Asked(Question::View("all".to_owned()))]);
        sees.views.insert("all".to_owned(), vec![Seen::Asked(file("seen"))]);
        sees
    };
    let mut plugin = Closures::new(vec![sees()], |_, asked| yes(asked), run);
    // Another key than the run used, and then the one that it used.
    let mut key = 3;
    scratch.drive(&mut plugin);
    let before = all(&scratch.store_dir());
    for (text, end) in [("2", true), ("3", false)] {
        scratch.write("seen", text);
        plugin.differs = Box::new(move |_| Some(vec![(vec![1], vec![key])]));
        let found = apart(&scratch, &mut plugin, true);
        assert_eq!(found == KEPT, end, "{found:?}");
        assert!(end || matches!(&found, End::Ran(Why::Used { key: Some((1, 2)), .. }, _)), "{found:?}");
        fs::remove_dir_all(scratch.path("apart")).unwrap();
        key = 2;
    }
    assert_eq!(all(&scratch.store_dir()), before, "the other store is as it was");
}

/// What a run in this store saw is written here, also where another store has it: that one can be gone the next time.
#[test]
fn a_list_that_another_store_has_is_written_here_for_a_run_of_this_one() {
    let scratch = Scratch::new();
    scratch.write("seen", "1");
    scratch.write("in", "1");
    let run = |name: &str| {
        scratch.write("out", "1");
        let mut ran = with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out");
        ran.used = Some(Used { keys: vec![(vec![1], vec![2])], list: false });
        ran
    };
    let mut sees = unit("u");
    sees.sees = Some(vec![Seen::Asked(file("seen"))]);
    let mut plugin = Closures::new(vec![sees], |_, asked| yes(asked), run);
    plugin.differs = Box::new(|_| Some(Vec::new()));
    scratch.drive(&mut plugin);
    scratch.write("in", "2");
    assert!(matches!(apart(&scratch, &mut plugin, true), End::Ran(..)));
    scratch.write("seen", "2");
    assert_eq!(apart(&scratch, &mut plugin, false), KEPT);
}

#[test]
fn what_was_withdrawn_in_the_other_store_does_not_serve() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out", "1");
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    assert_eq!(apart(&scratch, &mut plugin, true), KEPT, "it serves before that");
    let store = scratch.store();
    let id = store.records("u")[0].first().to_owned();
    store.withdraw(&Withdrawal::Record { id, why: "a test".to_owned() }).unwrap();
    assert!(matches!(apart(&scratch, &mut plugin, true), End::Ran(..)));
}

#[test]
fn another_store_that_is_not_there_yet_has_no_result_and_is_not_made() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out", "1");
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    assert!(matches!(apart(&scratch, &mut plugin, true), End::Ran(..)));
    assert!(!scratch.store_dir().exists());
    assert_eq!(apart(&scratch, &mut plugin, true), KEPT, "its own result serves");
}

#[test]
fn nothing_of_another_store_serves_while_its_withdrawals_are_not_there() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out", "1");
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    fs::remove_dir_all(scratch.store_dir().join("withdrawals")).unwrap();
    assert!(matches!(apart(&scratch, &mut plugin, true), End::Ran(..)));
}

#[test]
fn a_store_of_its_own_alone_has_no_result() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write("out", "1");
        with_path(done(name, Vec::new()), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    assert!(matches!(apart(&scratch, &mut plugin, false), End::Ran(..)));
}

#[test]
fn a_record_that_was_carried_to_another_machine_serves_there() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    let run = |name: &str| {
        scratch.write("out/a/b", &format!("made of {}", scratch.read("in")));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "tree", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let carried = scratch.path("carried");
    let packed = scratch.store().packed_without("u", &[]).unwrap().unwrap();
    for part in ["records", "objects", "withdrawals"] {
        fs::create_dir_all(carried.join(part)).unwrap();
    }
    fs::write(carried.join("records").join(&packed.name), &packed.bytes).unwrap();
    let mut serves = |objects: usize| {
        for object in packed.objects.iter().take(objects) {
            fs::copy(scratch.store_dir().join("objects").join(object), carried.join("objects").join(object)).unwrap();
        }
        fs::remove_dir_all(scratch.path("out")).unwrap();
        let mut store = Store::open(&scratch.path("other")).unwrap();
        store.also_from(&carried).unwrap();
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        drive(&mut engine, &[], 1).unwrap().remove("u").unwrap()
    };
    assert_eq!(packed.objects.len(), 3, "the file and two directories");
    let end = serves(2);
    assert!(matches!(end, End::Ran(..)), "one is missing: {end:?}");
    fs::remove_dir_all(scratch.path("other")).unwrap();
    assert_eq!(serves(3), RESTORED);
    assert_eq!(scratch.read("out/a/b"), "made of 1");
    assert!(scratch.store().packed_without("nobody", &[]).unwrap().is_none());
    // It says what is forbidden, since the one who carries it has to carry that too.
    assert_eq!((&packed.withdrawn, &packed.off), (&None, &None));
    let store = scratch.store();
    let why = |text: &str| Some(text.to_owned());
    store.withdraw(&Withdrawal::Record { id: packed.first.clone(), why: "wrong".to_owned() }).unwrap();
    let packed = scratch.store().packed_without("u", &[]).unwrap().unwrap();
    assert_eq!((packed.withdrawn, packed.off), (why("wrong"), None));
    store.withdraw(&Withdrawal::Off { why: "a doubt".to_owned() }).unwrap();
    let packed = scratch.store().packed_without("u", &[]).unwrap().unwrap();
    assert_eq!((packed.withdrawn, packed.off), (why("wrong"), why("reuse is switched off: a doubt")));
}

/// Settles the unit with the store in `dir`, beside which the results of the store in `other` serve where it is there.
fn settle_beside(scratch: &Scratch, plugin: &mut Closures, dir: &str, other: &str) -> End {
    let mut store = Store::open(&scratch.path(dir)).unwrap();
    store.also_from(&scratch.path(other)).unwrap();
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(plugin), Maker::default()).unwrap();
    drive(&mut engine, &[], 1).unwrap().remove("u").unwrap()
}

/// Without a key of the host, each store hides the values of variables with a key of its own. A record of another store
/// that serves here holds such a value under that store's key: nobody can tell whether the value changed, so the unit runs.
#[test]
fn a_variable_noted_with_the_key_of_another_store_does_not_hold() {
    let scratch = Scratch::new();
    // Cargo sets it for each test, and no system has it: its value is hidden with a key.
    let name = "CARGO_MANIFEST_DIR";
    let run = |unit: &str| {
        scratch.write("out", "made");
        with_path(done(unit, vec![Asked::Alone(Question::Variable(name.to_owned()))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    assert!(matches!(settle_beside(&scratch, &mut plugin, "apart", "main"), End::Ran(..)), "there is no record yet");
    assert_eq!(settle_beside(&scratch, &mut plugin, "apart", "main"), KEPT, "the control: with its own key it holds");

    let end = settle_beside(&scratch, &mut plugin, "main", "apart");
    assert!(matches!(&end, End::Ran(Why::Changed { question: Question::Variable(_), .. }, _)), "{end:?}");
    let key = |dir: &str| fs::read(scratch.path(dir).join("key")).unwrap();
    assert_ne!(key("main"), key("apart"));
}
