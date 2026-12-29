//! What a run waits for a file that somebody else has open for writing. It is by itself, since that is noted for the whole
//! process: from the fourth such file on, each other test would wait only a little.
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
