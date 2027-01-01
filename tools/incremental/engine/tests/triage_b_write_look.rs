//! The engine looks at each place where it puts an output back, so that what somebody else wrote there before its write is not
//! taken for its own. What somebody writes beside the output as the plug-in hears that the outputs come back is not the
//! engine's write.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Asked, Question};
use incremental::world::World;
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;
use std::fs;
use std::thread::sleep;
use std::time::Duration;

fn later() {
    sleep(Duration::from_millis(70));
}

/// A run of a host that asks for the look back, with how often it decided all units once more.
fn rounds(scratch: &Scratch, plugin: &mut Closures) -> (usize, BTreeMap<String, End>) {
    let mut engine = scratch.engine(plugin);
    engine.look_back();
    let ends = drive(&mut engine, &[], 4).unwrap();
    (engine.looked_back(), ends)
}

#[test]
fn triage_b_what_somebody_writes_beside_an_output_as_it_comes_back_is_not_the_engines_write() {
    let mut wrong = Vec::new();
    for case in ["lists is kept", "lists runs"] {
        let scratch = Scratch::new();
        ["a.src", "lists.src"].iter().for_each(|name| scratch.write(name, "0"));
        fs::create_dir_all(scratch.path("out")).unwrap();
        let others = Question::OthersIn("out".into(), vec!["a".into()]);
        let ran = RefCell::new(Vec::new());
        let fired = Cell::new(false);
        let runs = |name: &str| {
            ran.borrow_mut().push(name.to_owned());
            let source = file(&format!("{name}.src"));
            let read = World::new(scratch.path("")).answer(&source).unwrap();
            if name == "lists" {
                let got = World::new(scratch.path("")).answer(&others).unwrap();
                scratch.write("listed", &format!("{got:?}"));
                let asked = vec![Asked::Got(source, read), Asked::Got(others.clone(), got)];
                return with_path(done(name, asked), "text", "listed");
            }
            scratch.write("out/a", &format!("{read:?}"));
            with_path(done(name, vec![Asked::Got(source, read)]), "text", "out/a")
        };
        // `lists` asks what else is in `out` than `a`, and is decided before `a` is put back.
        let units = vec![unit("lists"), needs("a", &["lists"])];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), runs);
        let (_, ends) = rounds(&scratch, &mut plugin);
        assert!(matches!(ends["lists"], End::Ran(..)) && matches!(ends["a"], End::Ran(..)), "{case}: {ends:?}");
        let listed = scratch.read("listed");

        fs::remove_file(scratch.path("out/a")).unwrap();
        if case == "lists runs" {
            scratch.write("lists.src", "1");
        }
        later();
        ran.take();
        let somebody = || {
            scratch.write("out/b", "somebody's");
            fired.set(true);
        };
        plugin.comes_back = Some(("a".to_owned(), Box::new(somebody)));
        let (count, ends) = rounds(&scratch, &mut plugin);
        assert!(fired.get(), "UNKNOWN: {case}: what somebody does as the outputs come back never ran: {ends:?}");
        assert!(matches!(ends["a"], End::Restored(_)), "{case}: {ends:?}");
        let now = World::new(scratch.path("")).answer(&others).unwrap();
        let ran_now = ran.take();
        let decided_on = scratch.read("listed");
        eprintln!(
            "{case}: rounds {count}, ran {ran_now:?}, first {listed}, decided on {decided_on}, now {now:?}, {ends:?}"
        );
        if decided_on != format!("{now:?}") {
            // One more run, in which nothing changes: does it decide `lists` on what is there?
            ran.take();
            let (again, ends) = rounds(&scratch, &mut plugin);
            let then = scratch.read("listed");
            let ran_then = ran.take();
            eprintln!("{case}: the next run: rounds {again}, ran {ran_then:?}, decided on {then}, {ends:?}");
            let lasts = if then == format!("{now:?}") { "the next run decides it again" } else { "for good" };
            wrong.push(format!(
                "WRONG KEEP: {case}: after the run that looked back ({count} rounds) `lists` stands on {decided_on} while what \
                 else is in out is {now:?}: somebody wrote out/b as the outputs came back, and that counted as the engine's \
                 write (ran {ran_now:?}); {lasts}"
            ));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}
