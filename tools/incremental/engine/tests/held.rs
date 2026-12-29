//! Files that somebody really has open for writing. The engine remembers them for the whole process, and with some of them it
//! waits less for the others, so this test has a program of its own.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::world::World;
use std::fs::File;
use std::time::Duration;

/// A file that somebody really has open costs the wait once. Where there are many of them, the others wait only a little.
#[test]
fn files_that_somebody_really_has_open_do_not_hold_up_a_run() {
    let scratch = Scratch::new();
    let names: Vec<String> = (0..12).map(|number| format!("in{number}")).collect();
    let open: Vec<File> = names.iter().map(|name| File::create(scratch.path(name)).unwrap()).collect();
    let world = World::new(scratch.path(""));
    let began = std::time::Instant::now();
    for name in names.iter().chain(&names).chain(&names) {
        world.answer(&file(name));
        world.moved();
    }
    let took = began.elapsed();
    drop(open);
    assert!(took > Duration::from_millis(255), "nothing waited: {took:?}");
    assert!(took < Duration::from_secs(3), "{took:?}");
}
