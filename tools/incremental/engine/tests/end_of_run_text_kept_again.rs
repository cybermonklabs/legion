//! At the end of a run the plug-in is asked again for an answer that rests on an output by its name. The question is whether a
//! unit of that output got its end after the decision. But a unit whose output is a text can be kept again in the same run, by an
//! older result with another text, and that is no new end of it: the number of its end stays as it was.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Asked, Kept, Output, Question, Ran};
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;

fn later() {
    std::thread::sleep(std::time::Duration::from_millis(60));
}

/// `first` asks the plug-in for `mode` (a bare answer, asked again at the end of each run) and has the text `t<mode>`. `slow`
/// reads `in`. `use` needs `slow`, and the plug-in answers its `param` with `pt<mode of first>`, which rests on the text of `first`
/// alone, and says so in full. `other` reads `in2` and needs `use` and `first`, so `first` is decided early. Nothing orders `use`
/// after `first`.
///
/// Runs with `mode` 0 and then 1 leave a result of each with each mode. Then a run in which `slow` and `other` run, and somebody
/// writes 0 into `mode` while `other` runs, after `use` was decided by the text `t1`. At the end the plug-in says 0 for `first`,
/// which is decided again and kept by its older result: its text is `t0` now. `use` rests on `t1`. It may not end the run as
/// kept by the result with `pt1`, unless the run says that the next one starts it. And the plug-in hears that `first` is kept by
/// another result: one that keeps what it knows of each result would go on with the older one.
#[test]
fn a_unit_kept_on_a_text_that_is_kept_again_with_another_text_is_not_left_kept() {
    let scratch = Scratch::new();
    // The answer that the plug-in gave last for `mode`: the text that `first` has, as far as the plug-in knows.
    let mode_said = RefCell::new(String::new());
    let armed = Cell::new(false);
    let fired = Cell::new(false);
    let said_later = RefCell::new(Vec::<String>::new());
    let run = |name: &str| -> Ran {
        match name {
            "first" => {
                let mode = scratch.read("mode");
                *mode_said.borrow_mut() = mode.clone();
                let mut ran = done(name, vec![got(own("mode", ""), &mode)]);
                ran.outputs.insert("text".to_owned(), Output::Text(format!("t{mode}")));
                ran
            }
            "slow" => {
                scratch.write("out/slow", &scratch.read("in"));
                with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "out/slow")
            }
            "use" => {
                let param = format!("pt{}", mode_said.borrow());
                scratch.write("out/use", &param);
                with_path(done(name, vec![got(own("param", ""), &param)]), "text", "out/use")
            }
            _ => {
                if armed.replace(false) {
                    // Somebody, after `use` was decided and before the run ends.
                    scratch.write("mode", "0");
                    fired.set(true);
                }
                scratch.write("out/other", &scratch.read("in2"));
                with_path(done(name, vec![Asked::Alone(file("in2"))]), "text", "out/other")
            }
        }
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, _) if kind == "mode" => {
            let mode = scratch.read("mode");
            *mode_said.borrow_mut() = mode.clone();
            found(&mode)
        }
        Question::Own(kind, _) if kind == "param" => {
            layer(&format!("pt{}", mode_said.borrow()), &[Question::Output("first".to_owned(), "text".to_owned())])
        }
        _ => yes(asked),
    };
    let units = vec![unit("first"), unit("slow"), needs("use", &["slow"]), needs("other", &["use", "first"])];
    let mut plugin = Closures::new(units, answer, run);
    plugin.hears_later = Some(Box::new(|units| {
        said_later.borrow_mut().extend(units.iter().map(|one| one.unit.clone()));
        Ok(true)
    }));
    // The text of `first` in each result by which the last run said that nobody had to run it, in turn.
    let heard = RefCell::new(Vec::new());
    let mut go = |writes: &[(&str, &str)]| -> (BTreeMap<String, End>, String) {
        later();
        writes.iter().for_each(|(path, text)| scratch.write(path, text));
        said_later.borrow_mut().clear();
        let mut engine = scratch.engine(&mut plugin);
        let ends = drive(&mut engine, &[], 4).unwrap();
        let text = format!("{:?}", engine.outputs("first"));
        drop(engine);
        let of_first = plugin.without_run.take().into_iter().filter(|(_, one)| one.unit == "first");
        *heard.borrow_mut() =
            of_first.map(|(_, one)| one.record.map(|record| record.outputs["text"].clone())).collect();
        (ends, text)
    };
    let (ends, _) = go(&[("mode", "0"), ("in", "a"), ("in2", "a")]);
    assert!(ends.values().all(End::is_good), "run with mode 0: {ends:?}");
    let (ends, _) = go(&[("mode", "1"), ("in", "b"), ("in2", "b")]);
    assert!(matches!(ends["first"], End::Ran(..)) && matches!(ends["use"], End::Ran(..)), "run with mode 1: {ends:?}");
    let (ends, _) = go(&[]);
    assert!(ends.values().all(|end| *end == KEPT), "a run with nothing changed: {ends:?}");
    armed.set(true);
    let (ends, text) = go(&[("in", "c"), ("in2", "c")]);
    let told = said_later.borrow().clone();
    assert!(fired.get(), "UNKNOWN: `other` did not run, so nobody wrote `mode`: {ends:?}");
    assert!(
        text.contains("\"t0\""),
        "UNKNOWN: `first` was not kept again with its older text: it has {text}; ends {ends:?}"
    );
    assert_eq!(
        *heard.borrow(),
        ["t1", "t0"].map(|text| Some(Kept::Text(text.to_owned()))),
        "the plug-in hears of each result"
    );
    // What the next run, with nothing changed, does with `use`.
    let (next, _) = go(&[]);
    println!("scene run: {ends:?}, first has {text}, told for the next run {told:?}; next run: {next:?}");
    assert!(
        ends["use"] != KEPT || told.contains(&"use".to_owned()),
        "WRONG KEEP: `use` ended the run kept by the result whose `param` is pt1, which rests on the text t1 of `first`, and \
         `first` has t0 by the end of that run; nothing said that the next run starts it. The next run, with nothing changed: \
         {next:?}. Ends: {ends:?}"
    );
}
