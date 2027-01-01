//! Another program has a file mapped for writing. A run reads the file once when it decides its units, and keeps what it read for
//! the stamp of the file. While a unit that does not read the file runs, the program writes to the file through its map, into a page
//! that was written already, so the stamp stays. After that unit ends, the run decides a unit that needs it and reads the file.
//! What the run read before the first unit ran must not decide the second one.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Question};
use incremental::world::files_read;
use std::cell::Cell;
use std::fs;
use std::path::Path;
use std::thread::sleep;
use std::time::Duration;

/// Longer than a tick of the clock of a file system.
fn later() {
    sleep(Duration::from_millis(60));
}

fn first(path: &Path) -> String {
    char::from(fs::read(path).unwrap()[0]).to_string()
}

fn ran(end: &End) -> bool {
    matches!(end, End::Ran(..))
}

/// `a` reads `own` and makes the same `a_out` each time; `b` needs `a`, reads the first letter of `in` and writes it to `b_out`.
/// Where `armed`, `a` writes `c` into the map of `in` as it runs. Gives false where that moved the time of `in`.
fn scene(scratch: &Scratch) -> bool {
    scratch.write("in", &"a".repeat(PAGE));
    scratch.write("own", "1");
    let (input, a_out, b_out) = (scratch.path("in"), scratch.path("a_out"), scratch.path("b_out"));
    let map = Map::new(&input);
    map.put(b'b');
    later();
    let armed = Cell::new(false);
    let fired = Cell::new(false);
    let moved = Cell::new(false);
    let run = |name: &str| {
        if name == "a" {
            if armed.get() {
                let before = time(&input);
                map.put(b'c');
                fired.set(true);
                moved.set(time(&input) != before);
            }
            fs::write(&a_out, "made").unwrap();
            return with_path(done("a", vec![Asked::Alone(file("own"))]), "text", "a_out");
        }
        fs::write(&b_out, first(&input)).unwrap();
        with_path(done("b", vec![Asked::Alone(file("in"))]), "text", "b_out")
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) if unit == "a" => value(serde_json::json!({"asks": [file("own")]})),
        Question::Asks(_) => value(serde_json::json!({"asks": [file("in")]})),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], answer, run);
    let ends = scratch.drive(&mut plugin);
    assert!(ran(&ends["a"]) && ran(&ends["b"]), "UNKNOWN: the first run did not run both: {ends:?}");
    assert_eq!(scratch.read("b_out"), "b", "UNKNOWN: b read something else");
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["a"], &ends["b"]), (&KEPT, &KEPT), "UNKNOWN: nothing changed, and not all were kept");
    scratch.write("own", "2");
    later();
    armed.set(true);
    files_read();
    let ends = scratch.drive(&mut plugin);
    let reads = files_read().iter().filter(|path| **path == input).count();
    assert!(fired.get(), "UNKNOWN: the hook never fired: a did not run");
    if moved.get() {
        return false;
    }
    let (b, now) = (format!("{:?}", ends["b"]), scratch.read("b_out"));
    println!(
        "test note: a {:?}; b {b}; b_out {now:?}; in begins with {:?}; reads of in {reads}",
        ends["a"],
        first(&input)
    );
    armed.set(false);
    let next = scratch.drive(&mut plugin);
    println!("test note: the run after: a {:?}; b {:?}; b_out {:?}", next["a"], next["b"], scratch.read("b_out"));
    assert!(ran(&ends["a"]), "UNKNOWN: a did not run: {:?}", ends["a"]);
    assert!(
        ran(&ends["b"]) && now == "c",
        "WRONG KEEP: b was kept on what the run read of `in` before a ran; `in` begins with c, b_out is {now:?}: {b}"
    );
    true
}

#[test]
fn a_unit_decided_after_another_ran_sees_a_write_through_a_map_in_between() {
    let shown = (0..10).any(|_| scene(&Scratch::in_memory()));
    assert!(shown, "UNKNOWN: the write moved the time in each of ten scenes, so this shows nothing");
}
