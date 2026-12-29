//! A path that leads to the output of a unit and does not say so: through a link, through several, or through `..`. The rule
//! (contract): where a run ends well, each unit has what it makes of what its paths lead to now.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Ran, Unit};
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::symlink;
use std::thread::sleep;
use std::time::Duration;

/// `m` makes `out/d0/m`, and `r` reads it by this path. `links/d1` leads to `out/d1`, and `..` after it leads up out of that
/// directory: while `out/d1` is not there, the path leads nowhere, and a unit that puts its output into `out/d1` makes it
/// lead to `out/d0/m`.
const UP: &str = "links/d1/../d0/m";

/// What is at a path, or "nothing".
fn at(scratch: &Scratch, path: &str) -> String {
    fs::read_to_string(scratch.path(path)).unwrap_or_else(|_| "nothing".to_owned())
}

/// `m`, `r` after it, which reads [`UP`] and writes what it read to `r_out`, and with `w` a unit after `r` that writes
/// `out/d1/w`. Gives the drives, each with how often `r` ran in it.
struct Up<'s> {
    scratch: &'s Scratch,
    r_out: &'static str,
    runs_of_r: Cell<usize>,
}

impl<'s> Up<'s> {
    fn new(scratch: &'s Scratch, r_out: &'static str) -> Self {
        fs::create_dir_all(scratch.path("links")).unwrap();
        symlink("../out/d1", scratch.path("links/d1")).unwrap();
        scratch.write("in", "m1");
        Self { scratch, r_out, runs_of_r: Cell::new(0) }
    }

    fn run(&self, name: &str) -> Ran {
        let scratch = self.scratch;
        let (asked, to, text) = match name {
            "m" => (file("in"), "out/d0/m", scratch.read("in")),
            "r" => {
                self.runs_of_r.set(self.runs_of_r.get() + 1);
                (file(UP), self.r_out, at(scratch, UP))
            }
            _ => (file("in"), "out/d1/w", "w".to_owned()),
        };
        scratch.write(to, &text);
        with_path(done(name, vec![Asked::Alone(asked)]), "out", to)
    }

    /// Settles these units, and says how `r` ended and how often it ran. In the end `r` has to have what [`UP`] leads to.
    fn drive(&self, with_w: bool) -> (BTreeMap<String, End>, usize) {
        let mut units: Vec<Unit> = vec![unit("m"), needs("r", &["m"])];
        if with_w {
            units.push(needs("w", &["r"]));
        }
        self.runs_of_r.set(0);
        sleep(Duration::from_millis(60));
        let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| self.run(name));
        let ends = self.scratch.drive(&mut plugin);
        let runs = self.runs_of_r.get();
        let (has, leads_to) = (self.scratch.read(self.r_out), at(self.scratch, UP));
        assert_eq!(has, leads_to, "after {runs} runs of r: {ends:?}");
        assert!(runs <= 2, "{runs} runs of r: {ends:?}");
        (ends, runs)
    }

    /// The next drive keeps all.
    fn keeps(&self, with_w: bool) {
        let (ends, _) = self.drive(with_w);
        assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    }
}

/// In a run from nothing `r` reads [`UP`] while `out/d1` is not there, and `w` makes `out/d1` later in the run.
#[test]
fn a_unit_has_what_up_out_of_a_directory_leads_to_that_a_later_unit_made() {
    let scratch = Scratch::new();
    let up = Up::new(&scratch, "r.out");
    up.drive(true);
    up.keeps(true);
}

/// `r` puts its own output into `out/d1`, so it makes the directory that its path goes up out of.
#[test]
fn a_unit_has_what_up_out_of_a_directory_leads_to_that_it_made_itself() {
    let scratch = Scratch::new();
    let up = Up::new(&scratch, "out/d1/r");
    up.drive(false);
    up.keeps(false);
    // And again after the directory is gone: the record says what was there.
    fs::remove_dir_all(scratch.path("out/d1")).unwrap();
    up.drive(false);
    up.keeps(false);
}

/// `r` is kept on "nothing", which was right, and then `w` comes and makes `out/d1`.
#[test]
fn a_unit_that_is_kept_on_nothing_has_what_up_out_of_a_directory_leads_to_once_a_unit_made_it() {
    let scratch = Scratch::new();
    let up = Up::new(&scratch, "r.out");
    let (_, runs) = up.drive(false);
    assert_eq!((runs, scratch.read("r.out")), (1, "nothing".to_owned()));
    up.keeps(false);
    up.drive(true);
    up.keeps(true);
}

/// `out/d1` is gone, so `r` runs and reads nothing. `w` is not run: its output is put back, which makes `out/d1`.
#[test]
fn a_unit_has_what_up_out_of_a_directory_leads_to_where_an_output_put_back_made_it() {
    let scratch = Scratch::new();
    let up = Up::new(&scratch, "r.out");
    up.drive(true);
    up.keeps(true);
    fs::remove_dir_all(scratch.path("out/d1")).unwrap();
    let (ends, _) = up.drive(true);
    assert_eq!(ends["w"], RESTORED, "{ends:?}");
    up.keeps(true);
}

/// The control: where `out/d1` is there from the start, `r` runs once, and nothing runs after it.
#[test]
fn a_unit_runs_once_where_the_directory_that_it_goes_up_out_of_is_there() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out/d1")).unwrap();
    let up = Up::new(&scratch, "r.out");
    let (_, runs) = up.drive(true);
    assert_eq!(runs, 1);
    up.keeps(true);
}
