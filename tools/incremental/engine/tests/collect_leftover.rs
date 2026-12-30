//! What a collection does to the files that another result of a unit left, for units with `older` 0.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::message::{Asked, Question};
use std::fs;
use std::time::Duration;

const DAY: u64 = 24 * 60 * 60;

/// `make` writes `out/NAME`, where NAME is the text of `which`, and nothing else is in `out` after its run. `count` reads which
/// files are there. The result with `b` is the older one, and it lies on the disk when the collection comes.
fn left_after(newest: Option<usize>) -> (Vec<String>, String, String) {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    let there = || {
        let mut all: Vec<String> = fs::read_dir(scratch.path("out"))
            .unwrap()
            .map(|entry| entry.unwrap().file_name().to_string_lossy().into_owned())
            .collect();
        all.sort();
        all
    };
    let run = |name: &str| match name {
        "make" => {
            let which = scratch.read("which");
            there().iter().for_each(|other| fs::remove_file(scratch.path(&format!("out/{other}"))).unwrap());
            scratch.write(&format!("out/{which}"), &format!("made for {which}"));
            with_path(done(name, vec![Asked::Alone(Question::File("which".to_owned()))]), &which, &format!("out/{which}"))
        }
        _ => {
            scratch.write("said", &there().join(" "));
            with_path(done(name, vec![Asked::Alone(Question::Dir("out".to_owned()))]), "said", "said")
        }
    };
    let mut plugin = Closures::new(vec![unit("make"), needs("count", &["make"])], |_, asked| yes(asked), run);
    for which in ["b", "a", "b"] {
        scratch.write("which", which);
        scratch.drive(&mut plugin);
        assert_eq!(there(), [which], "one result leaves one file");
    }
    if let Some(newest) = newest {
        let gone = scratch.store().collect(Duration::from_secs(30 * DAY), newest).unwrap();
        println!("newest {newest}: {} files of records went", gone.records);
    }
    scratch.write("which", "a");
    let ends = scratch.drive(&mut plugin);
    (there(), scratch.read("said"), format!("{:?} / {:?}", ends["make"], ends["count"]))
}

#[test]
fn what_is_left() {
    for newest in [None, Some(2), Some(1)] {
        let (there, said, ends) = left_after(newest);
        println!("collect {newest:?}: out has {there:?}, count said {said:?}, ends {ends}; a fresh run leaves [\"a\"]");
    }
}
