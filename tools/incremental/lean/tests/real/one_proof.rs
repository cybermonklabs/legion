//! Five modules of test/garden in a row, each importing the one before. `lake build` and `leanplug` build them to the same
//! files. After an edit of a proof in the second, `leanplug` compiles that module alone, and the two again leave the same
//! files.

mod common;

use common::{Lean, files};
use std::collections::BTreeMap;
use std::fs;
use std::path::Path;

const MODULES: [&str; 5] = ["Garden.Basic", "Garden.Num", "Garden.Path.One", "Garden.Path.Two", "Garden.Path.Three"];

/// The proof that changes, in Garden/Num.lean, and what comes in its place.
const PROOF: (&str, &str) = ("unfold double; omega", "show n + n = 2 * n; omega");

fn edit(tree: &Path) {
    let file = tree.join("Garden/Num.lean");
    let text = fs::read_to_string(&file).unwrap();
    assert_eq!(text.matches(PROOF.0).count(), 1, "{text}");
    fs::write(&file, text.replace(PROOF.0, PROOF.1)).unwrap();
}

fn each(is: impl Fn(&str) -> &'static str) -> BTreeMap<String, String> {
    MODULES.iter().map(|module| (module.to_string(), is(module).to_owned())).collect()
}

#[test]
fn an_edited_proof_compiles_its_module_alone_and_both_builds_leave_the_same_files() {
    let lean = Lean::new("one-proof");
    let (lake, plug) = (lean.garden("lake", &MODULES), lean.garden("plug", &MODULES));
    let store = lean.scratch.join("store");

    lean.lake(&lake);
    assert_eq!(lean.leanplug(&plug, &store), each(|_| "ran"));
    let before = files(&lake);
    // Each module has at least its .olean and its .ilean; with fewer the two builds were not compared.
    assert!(before.len() >= 2 * MODULES.len(), "{before:#?}");
    assert_eq!(files(&plug), before);

    edit(&lake);
    edit(&plug);
    lean.lake(&lake);
    assert_eq!(lean.leanplug(&plug, &store), each(|module| if module == "Garden.Num" { "ran" } else { "kept" }));
    let after = files(&lake);
    let num = ".lake/build/lib/lean/Garden/Num.olean";
    assert_ne!(after.get(num), before.get(num), "the edit changed nothing that Lean wrote");
    assert_eq!(files(&plug), after);
}
