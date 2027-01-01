//! The kinds of what is wrong with a record ([`incremental::reason`]): a record keeps the kind, and a later run says it.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Complete, Question, Ran, Why};
use incremental::reason::{Excluded, Gap, Missing, NotUsed};
use incremental::world::digest;
use std::fs;

/// Why the unit runs once more whose record misses this. `between` comes after the engine that wrote the record is gone.
fn said_of(missing: &Missing, between: impl FnOnce(&Scratch)) -> Excluded {
    let scratch = Scratch::new();
    let run = |name: &str| Ran { complete: Complete::No(missing.clone()), ..done(name, Vec::new()) };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    between(&scratch);
    match scratch.drive(&mut plugin).remove("u") {
        Some(End::Ran(Why::Excluded(why), _)) => why,
        other => panic!("{missing:?}: {other:?}"),
    }
}

#[test]
fn what_a_record_misses_is_the_same_once_the_store_is_read_again() {
    let (question, text) = (|| Question::Tree("a b".to_owned()), |text: &str| text.to_owned());
    let output = || "o".to_owned();
    for gap in [
        Gap::Changed { question: question(), same: Vec::new() },
        Gap::Changed { question: question(), same: vec![question(), Question::File(text("r/x"))] },
        Gap::Unsure { question: question() },
        Gap::NotAskedAgain { question: question() },
        Gap::NoAnswer { question: question() },
        Gap::NotForeseen { question: question() },
        Gap::NoNeed { question: Question::Output(text("v"), text("o")), unit: text("v") },
        Gap::CutOff,
        Gap::View,
        Gap::OutputOpen { output: output() },
        Gap::OutputGone { output: output() },
        Gap::OutputUnread { output: output() },
        Gap::OutputChanged { output: output() },
        Gap::OutputNotLeft { output: output() },
        Gap::OutputUnsure { output: output() },
        Gap::WroteWhatItRead { path: text("r/x") },
        Gap::Raced { path: text("r/x"), unit: text("v"), others: Vec::new() },
        Gap::Raced { path: text("r/x"), unit: text("v"), others: vec![text("w")] },
        Gap::RanTwice { path: text("r/x") },
        Gap::Said,
        Gap::Unsaid,
        Gap::Other,
    ] {
        let missing = Missing::new(gap.clone(), "words");
        let wanted = Excluded::new(NotUsed::Incomplete(gap), "its record may miss something: words");
        assert_eq!(said_of(&missing, |_| ()), wanted);
    }
}

/// Puts other bytes in the place of these in the one file of records of the store, as another engine would have written it.
fn rewrite(scratch: &Scratch, from: &[u8], to: &[u8]) {
    let dir = scratch.store_dir().join("records");
    let [name] = &names(&dir)[..] else { panic!("one file of records") };
    let bytes = fs::read(dir.join(name)).unwrap();
    let start = bytes.iter().position(|byte| *byte == b'\n').unwrap() + 1;
    let at = bytes.windows(from.len()).position(|there| there == from).expect("the record has it");
    let rest = [&bytes[start..at], to, &bytes[at + from.len()..]].concat();
    let first = String::from_utf8(bytes[..start].to_vec()).unwrap().replace(name, &digest(&rest));
    fs::remove_file(dir.join(name)).unwrap();
    fs::write(dir.join(digest(&rest)), [first.as_bytes(), &rest].concat()).unwrap();
}

/// An engine from before the kinds kept only the words. One after this can know a gap that this one does not.
#[test]
fn a_record_whose_gap_has_no_kind_here_still_says_its_words() {
    let missing = Missing::new(Gap::CutOff, "words");
    let sized = |form: u8, text: &[u8]| [&[form, u8::try_from(text.len()).unwrap()], text].concat();
    let from = sized(2, &serde_json::to_vec(&missing).unwrap());
    let wanted = Excluded::new(NotUsed::Incomplete(Gap::Other), "its record may miss something: words");
    for to in [sized(1, b"words"), sized(2, br#"{"gap":"of a later engine","thing":["a"],"why":"words"}"#)] {
        assert_eq!(said_of(&missing, |scratch| rewrite(scratch, &from, &to)), wanted);
    }
    // The control: the same bytes again leave the kind.
    let same = said_of(&missing, |scratch| rewrite(scratch, &from, &from));
    assert_eq!(same.kind, NotUsed::Incomplete(Gap::CutOff));
}

/// A change of a record from an engine before the files that hold again what they held has none of them, and one from a later
/// engine can say more of a change than this one knows. Each is read as the change that it names, and nothing more.
#[test]
fn a_change_of_another_engine_is_the_change_that_it_names() {
    let question = || Question::File("in".to_owned());
    let missing = Missing::new(Gap::Changed { question: question(), same: vec![question()] }, "words");
    let sized = |text: &[u8]| [&[2, u8::try_from(text.len()).unwrap()], text].concat();
    let from = sized(&serde_json::to_vec(&missing).unwrap());
    let changed = NotUsed::Incomplete(Gap::Changed { question: question(), same: Vec::new() });
    let wanted = Excluded::new(changed, "its record may miss something: words");
    let older = br#"{"gap":"changed","question":{"file":"in"},"why":"words"}"#;
    let later = br#"{"gap":"changed","question":{"file":"in"},"later":[1],"why":"words"}"#;
    for to in [sized(older), sized(later)] {
        assert_eq!(said_of(&missing, |scratch| rewrite(scratch, &from, &to)), wanted);
    }
    // The control: the same bytes again leave the files.
    let same = said_of(&missing, |scratch| rewrite(scratch, &from, &from));
    assert_eq!(same.kind, NotUsed::Incomplete(Gap::clone(&missing.gap)));
}

#[test]
fn a_unit_that_somebody_asked_for_says_so() {
    let scratch = Scratch::new();
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
    runs_then_keeps(&scratch, &mut plugin);
    let mut engine = scratch.engine(&mut plugin);
    engine.force(["u".to_owned()]);
    assert!(ran_without(&drive(&mut engine, &[], 1).unwrap()["u"], "asked", "it was asked to run"));
}
