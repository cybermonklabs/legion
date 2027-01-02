//! How long a file that somebody else has open for writing holds up a run. It is by itself, since that is noted for the whole
//! process: from the fourth such file on, each other test would wait only a little.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::message::Answer;
use incremental::world::{World, digest, take_in_stamped};
use std::fs::File;
use std::time::Duration;

/// An answer about a file waits for nobody: it is what the file holds now. For an output, which has to stay as it is, a file
/// that somebody really has open costs the wait once. Where there are many of them, the others wait only a little.
#[test]
fn files_that_somebody_really_has_open_do_not_hold_up_a_run() {
    let scratch = Scratch::new();
    let names: Vec<String> = (0..12).map(|number| format!("in{number}")).collect();
    let open: Vec<File> = names.iter().map(|name| File::create(scratch.path(name)).unwrap()).collect();
    let world = World::new(scratch.path(""));
    let began = std::time::Instant::now();
    for name in names.iter().chain(&names).chain(&names) {
        assert_eq!(world.answer(&file(name)), Some(Answer::Found(digest(b""))));
        world.moved();
    }
    let took = began.elapsed();
    assert_eq!(world.held_open().len(), names.len());
    assert!(took < Duration::from_millis(255), "an answer waited: {took:?}");
    let began = std::time::Instant::now();
    for name in names.iter().chain(&names).chain(&names) {
        let (_, is_written_to, _) =
            take_in_stamped(&scratch.path(name), &scratch.path("copy"), false, &mut |_| {}).unwrap();
        assert!(is_written_to);
    }
    let took = began.elapsed();
    drop(open);
    assert!(took > Duration::from_millis(255), "nothing waited: {took:?}");
    assert!(took < Duration::from_secs(3), "{took:?}");
}
