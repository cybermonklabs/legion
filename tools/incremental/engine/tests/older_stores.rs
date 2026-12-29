//! Stores that older versions of this engine left: `stores/<number>` has the records and the objects that the engine whose
//! records had that number wrote, for one unit that copies `in.txt`. That engine kept the unit by them.
#![allow(missing_docs)]

mod common;

use common::*;
use std::fs;
use std::path::Path;

const OLDER: [&str; 3] = ["5", "6", "7"];

/// Puts what an older version left into the store of this project. Gives the names of its files of records.
fn put(scratch: &Scratch, number: &str) -> Vec<String> {
    let from = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/stores").join(number);
    drop(scratch.store());
    for part in ["records", "objects"] {
        for name in names(&from.join(part)) {
            fs::copy(from.join(part).join(&name), scratch.store_dir().join(part).join(&name)).unwrap();
        }
    }
    names(&from.join("records"))
}

/// Runs the one unit, and gives what is said of it.
fn run(scratch: &Scratch) -> String {
    let mut engine = engine_program();
    engine.arg("run").arg("--store").arg(scratch.store_dir()).arg("--root").arg(scratch.path(""));
    engine.args(["--watch", "--", env!("CARGO_BIN_EXE_marked-plugin"), "all=copy:in.txt"]);
    let ran = engine.output().unwrap();
    let said = [ran.stdout, ran.stderr].map(|said| String::from_utf8_lossy(&said).into_owned()).concat();
    assert!(ran.status.success(), "{said}");
    said
}

#[test]
fn a_record_of_an_older_version_is_not_read_and_the_next_run_makes_its_own() {
    for number in OLDER {
        let scratch = Scratch::new();
        scratch.write("in.txt", "one");
        let older = put(&scratch, number);
        assert_eq!(older.len(), 1, "{number}");
        let store = scratch.store();
        assert!(store.records("all").is_empty(), "{number}: a record of it is used");
        let refused: Vec<String> = store.refused.iter().map(ToString::to_string).collect();
        assert!(matches!(&refused[..], [one] if one.contains("its first line is not")), "{number}: {refused:?}");
        drop(store);
        let said = run(&scratch);
        assert!(said.contains("all: it has no record"), "{number}: {said}");
        assert_eq!(scratch.read("in.txt.made"), "ONE");
        // The control: what this version wrote beside it is read, and holds.
        assert_eq!(scratch.store().records("all").len(), 1, "{number}");
        let said = run(&scratch);
        assert!(said.contains("kept"), "{number}: {said}");
    }
}

/// Nobody knows what such a file names, so a collection removes nothing before somebody says that it may go.
#[test]
fn a_collection_throws_the_records_of_an_older_version_away_where_it_may() {
    for number in OLDER {
        let scratch = Scratch::new();
        scratch.write("in.txt", "one");
        let older = put(&scratch, number);
        run(&scratch);
        let collect = |more: &[&str]| {
            let mut engine = engine_program();
            engine.arg("collect").arg("--store").arg(scratch.store_dir()).args(more).output().unwrap().status.success()
        };
        let has_older = || names(&scratch.store_dir().join("records")).iter().any(|name| older.contains(name));
        assert!(!collect(&[]) && has_older(), "{number}");
        assert!(collect(&["--drop-refused"]) && !has_older(), "{number}");
        assert!(scratch.store().refused.is_empty(), "{number}");
        assert!(run(&scratch).contains("kept"), "{number}: the record of this version went too");
    }
}
