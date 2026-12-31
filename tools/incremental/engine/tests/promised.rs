//! Objects that no store holds, but whose bytes the host checked it can bring, as those of another machine's result: a look
//! counts them as there and whole, and says which outputs are not here, and nothing that puts an output back counts them
//! ([`Store::promise`]).
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, drive, status};
use incremental::engine::Engine;
use incremental::message::{Asked, Kept, Why};
use incremental::say;
use incremental::store::{Maker, Store};
use incremental::world::{self, World};
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

/// `make` writes the file `made.txt` and the directory `tree` of two files; `use` reads `made.txt`.
fn maker_and_reader(scratch: &Scratch) -> Closures<'_> {
    let run = |name: &str| match name {
        "make" => {
            scratch.write("made.txt", "made");
            scratch.write("tree/f0.txt", "file 0\n");
            scratch.write("tree/f1.txt", "file 1\n");
            with_path(with_path(done(name, Vec::new()), "text", "made.txt"), "tree", "tree")
        }
        _ => done(name, vec![Asked::Alone(file("made.txt"))]),
    };
    Closures::new(vec![unit("make"), needs("use", &["make"])], |_, asked| yes(asked), run)
}

/// The digests of the bytes of the three files that `make` writes.
fn files() -> Vec<String> {
    ["made", "file 0\n", "file 1\n"].iter().map(|text| world::digest(text.as_bytes())).collect()
}

fn copy_dir(from: &Path, to: &Path) {
    fs::create_dir_all(to).unwrap();
    for entry in fs::read_dir(from).unwrap() {
        let path = entry.unwrap().path();
        let into = to.join(path.file_name().unwrap());
        if path.is_dir() {
            copy_dir(&path, &into);
        } else if path.is_file() {
            fs::copy(&path, &into).unwrap();
        }
    }
}

/// Each file below a directory with its content.
fn all(dir: &Path) -> BTreeMap<PathBuf, Vec<u8>> {
    let mut found = BTreeMap::new();
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            found.extend(all(&path));
        } else {
            found.insert(path.clone(), fs::read(&path).unwrap());
        }
    }
    found
}

/// `make` and `use` ran, and their outputs are gone from the project. Gives a copy of the store as another machine sends it:
/// its records, and the lists of its directories, without the bytes of the files ([`files`]).
fn ran_and_lent(scratch: &Scratch, plugin: &mut Closures) -> PathBuf {
    runs_then_keeps(scratch, plugin);
    fs::remove_file(scratch.path("made.txt")).unwrap();
    fs::remove_dir_all(scratch.path("tree")).unwrap();
    let lent = scratch.store_dir().with_file_name("lent");
    copy_dir(&scratch.store_dir(), &lent);
    for digest in files() {
        fs::remove_file(lent.join("objects").join(&digest)).unwrap();
    }
    lent
}

/// A store of its own that reads `lent` beside it, with these objects promised.
fn beside(scratch: &Scratch, lent: &Path, promised: &[String]) -> Store {
    let apart = scratch.store_dir().with_file_name("apart");
    let _ = fs::remove_dir_all(&apart);
    let mut store = Store::open(&apart).unwrap();
    store.also_from(lent).unwrap();
    store.promise(promised.iter().cloned());
    store
}

fn look(scratch: &Scratch, plugin: &mut Closures, store: Store) -> BTreeMap<String, Now> {
    plugin.root = Some(scratch.path(""));
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(plugin), Maker::default()).unwrap();
    status(&mut engine, &[]).unwrap()
}

fn is_lost(now: &Now) -> bool {
    matches!(now, Now::Runs(Why::OutputLost(_)))
}

#[test]
fn a_look_foresees_a_promised_object_put_back_and_brings_nothing() {
    let scratch = Scratch::new();
    let mut plugin = maker_and_reader(&scratch);
    let lent = ran_and_lent(&scratch, &mut plugin);
    let before = all(&lent);

    let said = look(&scratch, &mut plugin, beside(&scratch, &lent, &[]));
    assert!(is_lost(&said["make"]), "without the promise its files are not there: {said:?}");

    let said = look(&scratch, &mut plugin, beside(&scratch, &lent, &files()));
    let restores = |said: &BTreeMap<String, Now>| match &said["make"] {
        Now::Restores(_, names, elsewhere) => Some((names.clone(), elsewhere.clone())),
        _ => None,
    };
    let both = vec!["text".to_owned(), "tree".to_owned()];
    assert_eq!(restores(&said), Some((both.clone(), both)), "neither is here: {said:?}");
    assert!(matches!(said["use"], Now::Holds(_)), "it reads what would be put back: {said:?}");
    assert!(!scratch.path("made.txt").exists() && !scratch.path("tree").exists(), "the look puts nothing back");
    assert_eq!(all(&lent), before, "the other store is as it was");
    let apart = scratch.store_dir().with_file_name("apart").join("objects");
    assert!(files().iter().all(|digest| !apart.join(digest).exists()), "no object came");
}

#[test]
fn a_promise_of_one_object_does_not_serve_another() {
    let scratch = Scratch::new();
    let mut plugin = maker_and_reader(&scratch);
    let lent = ran_and_lent(&scratch, &mut plugin);
    let all_three = files();
    let other = world::digest(b"other");
    for promised in [
        vec![all_three[0].clone(), all_three[1].clone()],
        vec![all_three[1].clone(), all_three[2].clone()],
        vec![all_three[0].clone(), all_three[1].clone(), other],
    ] {
        let said = look(&scratch, &mut plugin, beside(&scratch, &lent, &promised));
        assert!(is_lost(&said["make"]), "{promised:?}: {said:?}");
    }
}

#[test]
fn a_look_names_only_the_outputs_that_are_not_here() {
    let scratch = Scratch::new();
    let mut plugin = maker_and_reader(&scratch);
    let lent = ran_and_lent(&scratch, &mut plugin);
    // The bytes of `made.txt` came after all; those of the two files of `tree` are only promised.
    fs::write(lent.join("objects").join(&files()[0]), "made").unwrap();
    for promised in [files()[1..].to_vec(), files()] {
        let said = look(&scratch, &mut plugin, beside(&scratch, &lent, &promised));
        let Now::Restores(_, names, elsewhere) = &said["make"] else { panic!("{promised:?}: {said:?}") };
        assert_eq!(names, &["text", "tree"], "{promised:?}");
        assert_eq!(elsewhere, &["tree"], "only the files of `tree` are not here: {promised:?}");
    }
    // All of it is here: nothing is elsewhere, though it is promised.
    for (digest, text) in files().iter().zip(["made", "file 0\n", "file 1\n"]) {
        fs::write(lent.join("objects").join(digest), text).unwrap();
    }
    let said = look(&scratch, &mut plugin, beside(&scratch, &lent, &files()));
    assert!(matches!(&said["make"], Now::Restores(_, _, elsewhere) if elsewhere.is_empty()), "{said:?}");
}

#[test]
fn the_words_say_that_an_output_is_not_here_and_can_be_brought() {
    assert_eq!(say::elsewhere(&[]), None);
    assert_eq!(
        say::elsewhere(&["tree".to_owned()]).as_deref(),
        Some("its output tree is not here: another place holds it, and it can be brought")
    );
    assert_eq!(
        say::elsewhere(&["a".to_owned(), "b".to_owned(), "c".to_owned()]).as_deref(),
        Some("its outputs a, b and c are not here: another place holds them, and they can be brought")
    );
}

#[test]
fn the_list_of_a_directory_is_not_promised_and_a_damaged_one_is_not_used() {
    let scratch = Scratch::new();
    let mut plugin = maker_and_reader(&scratch);
    let lent = ran_and_lent(&scratch, &mut plugin);
    let records = scratch.store().records("make").to_vec();
    let Some(Kept::Path(_, content)) = records.first().and_then(|record| record.outputs.get("tree")).cloned() else {
        panic!("no record of `make` with its directory `tree`")
    };
    let tree = world::kind_of(&content).1.to_owned();
    let object = lent.join("objects").join(&tree);
    let list = fs::read(&object).unwrap();
    assert!(world::read_list(&list).is_some_and(|entries| entries.len() == 2), "the list of `tree`");
    assert!(matches!(&look(&scratch, &mut plugin, beside(&scratch, &lent, &files()))["make"], Now::Restores(..)));

    let mut damaged = list.clone();
    *damaged.last_mut().unwrap() ^= 1;
    fs::write(&object, &damaged).unwrap();
    let mut promised = files();
    promised.push(tree.clone());
    let said = look(&scratch, &mut plugin, beside(&scratch, &lent, &promised));
    assert!(is_lost(&said["make"]), "a damaged list: {said:?}");

    fs::remove_file(&object).unwrap();
    let said = look(&scratch, &mut plugin, beside(&scratch, &lent, &promised));
    assert!(is_lost(&said["make"]), "a list that is not there, though its digest is promised: {said:?}");
}

#[test]
fn a_run_puts_nothing_back_from_a_promise() {
    let scratch = Scratch::new();
    let mut plugin = maker_and_reader(&scratch);
    let lent = ran_and_lent(&scratch, &mut plugin);
    plugin.puts_asked.borrow_mut().clear();
    let store = beside(&scratch, &lent, &files());
    plugin.root = Some(scratch.path(""));
    let ends = {
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        drive(&mut engine, &[], 4).unwrap()
    };
    assert!(matches!(&ends["make"], End::Ran(Why::OutputLost(_), _)), "{ends:?}");
    assert!(plugin.puts_asked.borrow().is_empty(), "nothing was about to be put back: {:?}", plugin.puts_asked);
    assert_eq!(scratch.read("made.txt"), "made", "the run made it");
}
