//! A store that takes the results of another one too: they serve as its own, and nothing is written there.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{Answer, Asked, Asks, Complete, Question};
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
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => found("digest"),
        _ => yes(asked),
    };
    let run = |name: &str| {
        scratch.write("out/a/b", &format!("made of {}", scratch.read("in")));
        let told = Asked::Said(own("k", "v"), Answer::Found("digest".to_owned()), "for a reader".to_owned());
        with_path(done(name, vec![Asked::Alone(file("in")), told]), "tree", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    let carried = scratch.path("carried");
    let packed = scratch.store().packed("u").unwrap().unwrap();
    let holds = |bytes: &[u8]| bytes.windows(12).any(|part| part == b"for a reader");
    assert!(all(&scratch.store_dir().join("records")).values().any(|bytes| holds(bytes)));
    assert!(!holds(&packed.bytes));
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
    assert!(scratch.store().packed("nobody").unwrap().is_none());
    // It says what is forbidden, since the one who carries it has to carry that too.
    assert_eq!((&packed.withdrawn, &packed.off), (&None, &None));
    let store = scratch.store();
    let why = |text: &str| Some(text.to_owned());
    store.withdraw(&Withdrawal::Record { id: packed.first.clone(), why: "wrong".to_owned() }).unwrap();
    let packed = scratch.store().packed("u").unwrap().unwrap();
    assert_eq!((packed.withdrawn, packed.off), (why("wrong"), None));
    store.withdraw(&Withdrawal::Off { why: "a doubt".to_owned() }).unwrap();
    let packed = scratch.store().packed("u").unwrap().unwrap();
    assert_eq!((packed.withdrawn, packed.off), (why("wrong"), why("reuse is switched off: a doubt")));
}
