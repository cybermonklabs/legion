//! The system gives no more threads. It is a program of its own, since it makes each thread of this process by a call of its own.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;
#[path = "../../observer/tests/common/refused_threads.rs"]
#[allow(dead_code)]
mod refused_threads;

use common::*;
use incremental::world::World;
use refused_threads::refused;

/// The look back at all that was asked, on several threads where that is much.
#[test]
fn a_look_back_finds_the_same_where_a_thread_is_refused() {
    let scratch = Scratch::new();
    (0..3000).for_each(|n| scratch.write(&format!("in/{n}"), "one"));
    let mut most = 0;
    for (after, many) in [(0, 0), (0, 1), (1, 1), (2, 1), (0, usize::MAX)] {
        for edited in [None, Some("in/0"), Some("in/1500"), Some("in/2999")] {
            let world = World::new(scratch.path(""));
            world.keep_all();
            (0..3000).for_each(|n| drop(world.answer(&file(&format!("in/{n}")))));
            edited.iter().for_each(|path| scratch.write(path, "another"));
            let (found, was) = refused(after, many, || world.found_another(|_, _| false));
            assert_eq!(found, edited.map(|path| scratch.path(path)), "{was} are refused after {after}");
            most = most.max(was);
            edited.iter().for_each(|path| scratch.write(path, "one"));
        }
    }
    assert!(most > 0, "nothing was refused");
}

/// The engine reads what a host or a plug-in writes on a thread of its own.
#[test]
fn a_host_hears_that_there_is_no_thread_to_read_it() {
    let scratch = Scratch::new();
    let mut engine = scratch.engine_of_host();
    let mut heard = Vec::new();
    let serves = || incremental::host::serve(&mut engine, std::io::Cursor::new("\"done\"\n"), &mut heard);
    let (ended, was) = refused(0, 1, serves);
    let why = ended.unwrap_err().to_string();
    assert!(was == 1 && why.contains("the thread that reads its output"), "{was}: {why}");
}
