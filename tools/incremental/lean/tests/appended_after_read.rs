//! The own code of a module reads a whole file while it compiles. After the compile read it, and before the plug-in compares it,
//! somebody appends to the file. The plug-in compares only as many bytes as the compile read, from the start, and takes the content
//! of the record from the same read: the record then says that the compile read what the file holds now, which it did not.
//! The second scene is the other side of it: the code reads only the first bytes of a longer file. The module is kept while
//! nobody touches the file, and compiles again once somebody changes it.
//! The compiler, Lake and the C compiler are a program that stands in for them (`programs/stand_in.rs`), as in `cost.rs`.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

use std::fs;
use std::path::Path;

mod project;

use project::{Project, names};

#[derive(Clone, Copy, Debug, PartialEq)]
enum Change {
    /// Other bytes of the same length: the first bytes differ, so the plug-in sees it. The control of this scene.
    Write,
    /// The bytes that the compile read stay first, and more come after them.
    Append,
}

/// Builds the project, and does `change` once a compile that reads by itself has read and waits at `gate`. Gives the modules that
/// compiled.
fn build(project: &Project, gate: &Path, change: &dyn Fn()) -> Vec<String> {
    std::thread::scope(|scope| {
        let run = scope.spawn(|| project.run().0);
        let mut is_changed = false;
        while !run.is_finished() {
            if gate.exists() {
                if !std::mem::replace(&mut is_changed, true) {
                    change();
                }
                fs::remove_file(gate).unwrap();
            }
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        names(&run.join().unwrap()).into_iter().map(str::to_owned).collect::<Vec<_>>()
    })
}

/// `Use.M0` reads `item` whole while it compiles; once it read it, `change` comes. The next build must not keep `Use.M0` with what
/// `item` holds now, since it read something else.
fn once(change: Change) -> (Vec<String>, String, String) {
    let project = Project::new(&format!("appended-{change:?}"), "-- one\n", 1);
    let item = project.0.join("root/item");
    let gate = project.0.join("gate");
    let source = format!("import Fast\n-- reads item and waits for {}\n", gate.display());
    let build = |change: &dyn Fn()| crate::build(&project, &gate, change);
    fs::write(&item, "1").unwrap();
    project.write("Use.M0", &source);
    std::thread::sleep(std::time::Duration::from_millis(60));
    let first = build(&|| match change {
        Change::Write => fs::write(&item, "2").unwrap(),
        Change::Append => fs::write(&item, "12").unwrap(),
    });
    assert!(first.contains(&"Use.M0".to_owned()), "UNKNOWN, {change:?}: it did not compile: {first:?}");
    let read = fs::read_to_string(gate.with_extension("read")).unwrap();
    assert_eq!(read, "1", "UNKNOWN, {change:?}: the compile read something else");
    let next = build(&|| ());
    let read = fs::read_to_string(gate.with_extension("read")).unwrap();
    (next, read, fs::read_to_string(&item).unwrap())
}

#[test]
fn a_module_compiles_again_where_somebody_appended_to_a_file_after_its_compile_read_it() {
    let (next, read, now) = once(Change::Write);
    println!("test note: Write: next build {next:?}, read {read:?}, item {now:?}");
    assert_eq!(read, now, "UNKNOWN: the control is blind: other bytes of the same length were kept");
    let (next, read, now) = once(Change::Append);
    println!("test note: Append: next build {next:?}, read {read:?}, item {now:?}");
    assert_eq!(read, now, "WRONG KEEP: Use.M0 was kept with item at {now:?}, though its compile read {read:?}");
}

/// `Use.M0` reads only the first byte of `item`, which holds more. Nobody touches `item`: the next build keeps `Use.M0`. Then
/// somebody changes the bytes after the one that it read: the build after that compiles it again, since nobody can know from the
/// record what its code would do with them.
#[test]
fn a_module_that_read_the_start_of_a_longer_file_is_kept_until_somebody_changes_the_file() {
    let project = Project::new("part", "-- one\n", 1);
    let item = project.0.join("root/item");
    let gate = project.0.join("gate");
    let source = format!("import Fast\n-- reads 1 bytes of item and waits for {}\n", gate.display());
    fs::write(&item, "1234").unwrap();
    project.write("Use.M0", &source);
    std::thread::sleep(std::time::Duration::from_millis(60));
    let first = build(&project, &gate, &|| ());
    assert!(first.contains(&"Use.M0".to_owned()), "UNKNOWN: it did not compile: {first:?}");
    let read = fs::read_to_string(gate.with_extension("read")).unwrap();
    assert_eq!(read, "1", "UNKNOWN: the compile read something else");
    let next = build(&project, &gate, &|| ());
    println!("test note: part, nobody touched it: next build {next:?}");
    let is_kept = !next.contains(&"Use.M0".to_owned());
    assert!(is_kept, "NEEDLESS START: Use.M0 compiled again, though nobody touched item: {next:?}");
    std::thread::sleep(std::time::Duration::from_millis(60));
    fs::write(&item, "1999").unwrap();
    let last = build(&project, &gate, &|| ());
    println!("test note: part, the rest changed: next build {last:?}");
    assert!(
        last.contains(&"Use.M0".to_owned()),
        "WRONG KEEP: Use.M0 was kept, though item changed behind the byte that its compile read: {last:?}"
    );
}
