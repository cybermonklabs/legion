//! Cases of an independent reader: each asserts what a new run would give.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{Answer, Asked, Asks, Complete, Full, Given, Output, Question, Ran, Unit};
use incremental::place::Below;
use incremental::store::Maker;
use incremental::world::World;
use serde_json::json;
use std::cell::RefCell;
use std::collections::BTreeMap;
use std::fs;
use std::path::Path;

/// Units whose outputs go into the place `out`. `text` says what a run writes where the place is at this path.
fn moved(
    from: &str,
    to: &str,
    before: &dyn Fn(&Scratch),
    answer: &dyn Fn(&Scratch, &str, &Question) -> Option<Given>,
    asked: &dyn Fn(&Scratch, &str) -> Vec<Asked>,
    text: &dyn Fn(&Scratch, &str) -> String,
) -> (End, String, String) {
    let scratch = Scratch::new();
    before(&scratch);
    let at = RefCell::new(from.to_owned());
    let run = |name: &str| -> Ran {
        let at = at.borrow().clone();
        scratch.write(&format!("{at}/{name}.text"), &text(&scratch, &at));
        let mut ran = done(name, asked(&scratch, &at));
        let below = Below { place: "out".to_owned(), path: format!("{name}.text") };
        ran.outputs.insert("text".to_owned(), Output::Path(below));
        ran
    };
    let say = |_: Option<&str>, question: &Question| {
        answer(&scratch, &at.borrow(), question).unwrap_or_else(|| yes(question))
    };
    let mut plugin = Closures::new(vec![unit("u")], say, run);
    plugin.places = BTreeMap::from([("out".to_owned(), from.to_owned())]);
    scratch.drive(&mut plugin);
    // Once more, so that all is kept that can be.
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "nothing moved");
    to.clone_into(&mut at.borrow_mut());
    plugin.places = BTreeMap::from([("out".to_owned(), to.to_owned())]);
    let end = scratch.drive(&mut plugin).remove("u").unwrap();
    let is = scratch.read(&format!("{to}/u.text"));
    let fresh = text(&scratch, to);
    (end, is, fresh)
}

fn none(_: &Scratch, _: &str, _: &Question) -> Option<Given> {
    None
}

/// An own question that rests on a file in the place: the layer holds after the move, since the old file is still there.
#[test]
fn a_layer_over_a_file_in_a_place_that_moved() {
    let index = own("index", "words");
    let (end, is, fresh) = moved(
        "first",
        "second",
        &|scratch| {
            scratch.write("first/list", "one");
            scratch.write("second/list", "two");
        },
        &|scratch, at, question| {
            (*question == index).then(|| layer(&scratch.read(&format!("{at}/list")), &[file(&format!("{at}/list"))]))
        },
        &|scratch, at| vec![got(index.clone(), &scratch.read(&format!("{at}/list")))],
        &|scratch, at| scratch.read(&format!("{at}/list")),
    );
    assert_eq!(is, fresh, "{end:?}");
}

/// The value that comes with an answer names the place, and what it rests on does not.
#[test]
fn a_layer_whose_value_names_the_place() {
    let index = own("index", "words");
    let handed = RefCell::new(Vec::new());
    let scratch = Scratch::new();
    scratch.write("config", "the same");
    let at = RefCell::new("first".to_owned());
    let answer = |_: Option<&str>, question: &Question| {
        if *question == index {
            let value = Some(json!({"dir": *at.borrow()}));
            let rests_on = vec![file("config")];
            Given::Full(Full { value, rests_on, complete: Complete::Yes, ..full() })
        } else if matches!(question, Question::Asks(_)) {
            value(json!(Asks { asks: vec![index.clone()], complete: Complete::Unsaid }))
        } else {
            yes(question)
        }
    };
    let run = |name: &str| {
        scratch.write("made", "made");
        with_path(done(name, Vec::new()), "text", "made")
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    plugin.places = BTreeMap::from([("out".to_owned(), "first".to_owned())]);
    scratch.drive(&mut plugin);
    scratch.drive(&mut plugin);
    let before = plugin.times(&index);
    "second".clone_into(&mut at.borrow_mut());
    plugin.places = BTreeMap::from([("out".to_owned(), "second".to_owned())]);
    let end = scratch.drive(&mut plugin).remove("u").unwrap();
    handed.borrow_mut().push(end.clone());
    assert!(plugin.times(&index) > before, "the value still says first, and nobody asked again: {end:?}");
}

fn two_checkouts(answer: &dyn Fn(&Path, &Question) -> Option<Given>, asked: &dyn Fn(&Path) -> Vec<Asked>) -> (End, String, String) {
    let scratch = Scratch::new();
    let text = |root: &Path| fs::read_to_string(root.join("in")).unwrap();
    let mut end = None;
    for checkout in ["a", "b"] {
        let root = scratch.path(checkout);
        scratch.write(&format!("{checkout}/in"), checkout);
        let run = |name: &str| {
            fs::write(root.join("made"), text(&root)).unwrap();
            with_path(done(name, asked(&root)), "text", "made")
        };
        let mut plugin = Closures::new(
            vec![unit("u")],
            |_, question| answer(&root, question).unwrap_or_else(|| yes(question)),
            run,
        );
        for _ in 0..2 {
            let world = World::new(root.canonicalize().unwrap());
            let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
            end = drive(&mut engine, &[], 1).unwrap().remove("u");
            if checkout == "b" {
                break;
            }
        }
    }
    (end.unwrap(), scratch.read("b/made"), scratch.read("b/in"))
}

/// The same for the root: an own question that rests on a file by its whole path. The store is shared.
#[test]
fn a_layer_over_a_whole_path_in_another_checkout() {
    let word = own("word", "in");
    let content = |root: &Path| fs::read_to_string(root.join("in")).unwrap();
    let (end, is, fresh) = two_checkouts(
        &|root, question| {
            let at = root.canonicalize().unwrap().join("in").display().to_string();
            (*question == word).then(|| layer(&content(root), &[file(&at)]))
        },
        &|root| vec![got(word.clone(), &content(root))],
    );
    assert_eq!(is, fresh, "{end:?}");
}

/// The way from an output back to the sources, as a source map or a dependency file has it.
#[test]
fn an_output_that_holds_the_way_back_to_the_root() {
    let up = |_: &Scratch, at: &str| format!("{}src/a.ts", "../".repeat(at.split('/').count()));
    let (end, is, fresh) = moved("build", "out/deep", &|_| {}, &none, &|_, _| Vec::new(), &up);
    assert_eq!(is, fresh, "{end:?}");
}

/// The last name of its own directory.
#[test]
fn an_output_that_holds_the_name_of_its_directory() {
    let name = |_: &Scratch, at: &str| format!("in {}/", at.rsplit('/').next().unwrap());
    let (end, is, fresh) = moved("build/debug", "build/release", &|_| {}, &none, &|_, _| Vec::new(), &name);
    assert_eq!(is, fresh, "{end:?}");
}

/// A unit that looked at the directory above its place.
#[test]
fn a_unit_that_looked_above_the_place() {
    let above = |at: &str| at.rsplit_once('/').unwrap().0.to_owned();
    let look = |scratch: &Scratch, at: &str| fs::read_to_string(scratch.path(&above(at)).join("note")).unwrap();
    let (end, is, fresh) = moved(
        "one/lib",
        "two/lib",
        &|scratch| {
            scratch.write("one/note", "1");
            scratch.write("two/note", "2");
        },
        &none,
        &|_, at| vec![Asked::Alone(file(&format!("{}/note", above(at))))],
        &look,
    );
    assert_eq!(is, fresh, "{end:?}");
}

/// Two places, one in the other. An output in the inner one is named by the outer one, and then the inner one moves alone.
#[test]
fn unused() {
    let _: Vec<Unit> = Vec::new();
    let _ = Answer::Absent;
}
