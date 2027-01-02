//! Which unit gets a place first, of those that have to run: the one with the longest chain of units that wait for it, one
//! behind the other, and of those with chains of one length the one that came first. The closures run a unit at once when it
//! starts, and the engine decides more units only while one runs: where a unit has to be decided while others wait for a
//! place, one unit runs until all else is done.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::drive;
use incremental::message::{Question, Unit};
use serde_json::json;

/// The units that started in each request, in turn.
fn requests(plugin: &Closures) -> Vec<Vec<String>> {
    plugin.started.borrow().iter().map(|units| units.iter().map(|one| one.unit.clone()).collect()).collect()
}

/// Runs all units with this many places, and gives the units in the order in which they started. A maker lists `made`, and
/// `slowest` ends once nothing else is left.
fn started(units: Vec<Unit>, made: &[Unit], places: usize, slowest: Option<&str>) -> Vec<String> {
    let scratch = Scratch::new();
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(_)) => value(json!(made)),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(units, answer, |name| done(name, Vec::new()));
    (plugin.takes, plugin.slowest) = (places, slowest.map(str::to_owned));
    drive(&mut scratch.engine(&mut plugin), &[], places).unwrap();
    requests(&plugin).concat()
}

fn is_before(started: &[String], one: &str, other: &str) -> bool {
    let place = |name: &str| started.iter().position(|unit| unit == name).unwrap();
    place(one) < place(other)
}

/// One place. `lone` is listed first, and nothing waits for it. `middle` waits for `foot`, and `top` for `middle`. Both
/// `lone` and `foot` are ready at the start: `foot` starts first.
#[test]
fn the_foot_of_a_long_chain_starts_before_a_unit_that_was_listed_earlier_and_that_nothing_waits_for() {
    let units = vec![unit("lone"), unit("foot"), needs("middle", &["foot"]), needs("top", &["middle"])];
    let started = started(units, &[], 1, None);
    assert_eq!(started.len(), 4, "{started:?}");
    assert!(is_before(&started, "foot", "lone"), "{started:?}");
}

/// Two places, and `slow` holds one until the end. `maker` lists `foot`, which needs `base`, and `middle` and `top` one
/// behind the other on it. Until then nothing waits for `base`, which waits behind four units that were listed before it
/// and for which nothing waits either. Then it has the longest chain and starts next, and `foot` and `middle` after it.
#[test]
fn a_chain_that_a_maker_lists_in_the_run_starts_before_the_units_that_came_earlier() {
    let lone = ["lone 1", "lone 2", "lone 3", "lone 4"].map(unit);
    let first = [unit("slow"), Unit { makes: true, ..unit("maker") }];
    let units = first.into_iter().chain(lone).chain([unit("base")]).collect();
    let made = [needs("foot", &["base"]), needs("middle", &["foot"]), needs("top", &["middle"])];
    let started = started(units, &made, 2, Some("slow"));
    assert_eq!(started.len(), 10, "{started:?}");
    let before_all = |one| ["lone 1", "lone 2", "lone 3", "lone 4"].iter().all(|lone| is_before(&started, one, lone));
    assert!(before_all("base") && before_all("foot") && before_all("middle"), "{started:?}");
}

/// The units of one asker go together, where one of them has the longest chain, in one request before the rest.
#[test]
fn the_units_of_one_asker_start_together_where_one_of_them_has_the_longest_chain() {
    let scratch = Scratch::new();
    let units = vec![unit("lone"), asker("short", "A"), asker("long", "A"), needs("above", &["long"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| done(name, Vec::new()));
    drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap();
    assert_eq!(requests(&plugin)[0], ["long", "short"], "{:?}", requests(&plugin));
}
