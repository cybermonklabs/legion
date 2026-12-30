//! Which units take turns in a run, so that one starts only when the other one has ended.
//!
//! Where two units run at the same time and one changes what the other one looks at, the record of the other one is not used, and
//! it runs again. Side by side the two can meet there in each run, and no run would be the last one. So one of them starts only
//! when the other one has ended, where the caller asked for that ([`crate::Engine::take_turns`]). Else each such run starts them
//! again. This saves runs, and says nothing of what a record is worth. So it may cost one slow run, and it never keeps a run from
//! its end:
//!
//! - **It begins with the third start in a row.** The first run of a project makes what all look at, and most units rest after the
//!   second one, side by side. So a unit waits only where its last start was already one because of a unit beside it.
//! - **It waits at the place where the two met, and for all from which it reads.** Of many units that all look at what the others
//!   make, each meets those that run beside it, and in the next run it would meet others.
//! - **It is tried once for a unit and a place.** Where the two ran one after the other and the unit runs again all the same,
//!   because of the same place, waiting brings nothing there: each of them leaves something else, as in a database that they
//!   share. Then the unit waits for nobody there, until it was kept once or runs for another reason.
//! - **It ends for all.** One that runs much longer than the last time may itself wait for one that is held back
//!   ([`lets_go_after`]). From then on nobody waits any more in this run, so a chain of such units costs that time once.
//! - **It has a price** ([`Price`]). Many units that met at one place run one by one. Once that made the run as much longer as it
//!   takes without it, and by more than [`LONGER`], the rest runs at once, and its turn comes in the next runs.

use crate::message::{Question, Why};
use crate::reason::{Gap, NotUsed};
use crate::world::path_of;
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::time::{Duration, Instant};

/// What the runs before saw of units that raced.
#[derive(Clone, Debug, Default, PartialEq, serde::Serialize, serde::Deserialize)]
pub struct Tried {
    /// The places at which waiting brought nothing, for each unit, each with whether the unit was let go there while the other one
    /// ran on. The two may wait for each other then, so another reason to run changes nothing.
    at: BTreeMap<String, BTreeMap<String, bool>>,
    /// The units that started last because of one that had run beside them. Most rest after that start, so nobody waits for it.
    again: BTreeSet<String>,
}

/// Stands in [`Tried`] for all that the units make from which one reads.
const MADE: &str = "";

/// By how much turns may make any run longer, also one that takes less than that without them. Small units that wait for one another
/// so have their turn in one run, and all rest after it. For units that run for minutes or hours the time of the run itself is the
/// bound: several times that would be hours that nobody asked for.
const LONGER: Duration = Duration::from_mins(1);

/// Where a unit met others that ran at the same time.
#[derive(Default)]
pub struct Met {
    /// With whom it raced.
    with: BTreeSet<String>,
    /// The places at which it looked and that another one changed.
    looked: BTreeSet<String>,
    /// The places that it changed and at which another one looked.
    changed: BTreeSet<String>,
}

/// What is known of the units of one run.
#[derive(Default)]
pub struct Turns {
    met: HashMap<String, Met>,
    /// The units that were given out with a place at which they wait for others, or others for them.
    waits: BTreeMap<String, BTreeSet<String>>,
    /// The units that ran.
    ran: BTreeSet<String>,
    /// Those that waited, or for which others waited, when all were let go.
    let_go: BTreeSet<String>,
    /// How many units run at once.
    places: usize,
    /// Whether it was said that units take turns in this run.
    is_told: bool,
    tried: Tried,
    /// The units that are to run and whose last start was already one because of a unit beside them.
    due: BTreeSet<String>,
    /// Those of them that wait for all from which they read.
    reads: BTreeSet<String>,
    /// Whether `tried` is another one than at the begin.
    is_other: bool,
    price: Price,
    /// Whether nobody waits any more in this run.
    is_over: bool,
    /// Whether that is so because of the price, or because nobody asked for turns. Then who had no turn has tried nothing.
    is_untried: bool,
}

/// What it cost the run so far that units took turns, and what the run costs without that.
#[derive(Default)]
struct Price {
    /// For how long units waited though a place was free, up to the last end of one for which they waited. One that waits for
    /// those that are held back never ends, and is no reason to say of these that they had no turn.
    waited: Duration,
    /// Since when they wait now.
    since: Option<Instant>,
    /// How long all units that are to run took when they ran last, one after the other, and the longest of them.
    all: Duration,
    longest: Duration,
}

/// How long the requests that are open have run, as far as that ends a wait. A host that is handed more units than it runs at once
/// says when it starts one ([`crate::plugin::Event::Begins`]). Whatever it says, too late, twice, of a unit that is not open, or
/// nothing at all, each request has a moment from which on nobody waits for it. Nothing else rests on that word, so not either
/// with whom a unit ran at the same time ([`crate::races`]).
#[derive(Default)]
pub struct Runs {
    open: BTreeMap<u64, Run>,
    /// Whether the host said of a unit that is open that it begins.
    says_begins: bool,
    /// When the last one was given out, began or ended.
    moved: Option<Instant>,
}

/// How long the units of a request took when they ran last, and since when they run now.
struct Run {
    took: Duration,
    since: Instant,
    began: bool,
}

/// Units that run at the same time.
#[derive(Clone, Default)]
pub struct Beside<'a> {
    units: Vec<&'a str>,
    looked: BTreeSet<&'a str>,
    changed: BTreeSet<&'a str>,
}

/// After how long nobody waits any more for a unit that took this long when it ran last.
pub fn lets_go_after(took: Duration) -> Duration {
    (took * 3).max(Duration::from_secs(10))
}

impl Turns {
    /// Begins a run with what the runs before it tried. `places` is how many units run at once in it. Without it they do not take
    /// turns: nobody waits from its begin on, and it tries nothing. A unit that it keeps rests all the same.
    pub fn begin(tried: Tried, places: Option<usize>) -> Self {
        let is_off = places.is_none();
        Self { places: places.unwrap_or(0), tried, is_over: is_off, is_untried: is_off, ..Self::default() }
    }

    /// Whether a unit could start where so many are open.
    pub fn has_a_place(&self, open: usize) -> bool {
        open < self.places
    }

    /// Notes that it is said now that units take turns in this run. Gives whether nobody said it before.
    pub fn tells(&mut self) -> bool {
        !std::mem::replace(&mut self.is_told, true)
    }

    /// Notes that these others changed this place, at which the unit looked, and gives all with which it raced.
    pub fn note(&mut self, unit: &str, place: &str, others: impl IntoIterator<Item = String>) -> &BTreeSet<String> {
        let mut with: BTreeSet<String> = others.into_iter().collect();
        for other in &with {
            self.met.entry(other.clone()).or_default().changed.insert(place.to_owned());
        }
        let is_tried = self.has_tried(unit, place);
        let one = self.met.entry(unit.to_owned()).or_default();
        if !is_tried && self.due.contains(unit) {
            one.looked.insert(place.to_owned());
        }
        one.with.append(&mut with);
        &one.with
    }

    fn has_tried(&self, unit: &str, place: &str) -> bool {
        self.tried.at.get(unit).is_some_and(|places| places.contains_key(place))
    }

    /// Notes that this unit is to run for this reason. What it tried stays where the reason is at the same place, and where
    /// nobody can tell where that is.
    pub fn runs(&mut self, unit: &str, why: &Why) {
        if self.tried.again.contains(unit) {
            self.due.insert(unit.to_owned());
        }
        let Some(places) = self.tried.at.get_mut(unit) else { return };
        let before = places.len();
        match place_of(why) {
            Lies::At(path) => places.retain(|place, let_go| *let_go || place == path || place == MADE),
            Lies::Elsewhere => places.retain(|_, let_go| *let_go),
            Lies::Unclear => {}
        }
        self.is_other |= places.len() != before;
        if places.is_empty() {
            self.tried.at.remove(unit);
        }
    }

    /// Notes that this unit reads what others make, without needing them. Where it waits, it waits for all of them.
    pub fn reads_others(&mut self, unit: &str) {
        if self.due.contains(unit) && !self.has_tried(unit, MADE) {
            self.reads.insert(unit.to_owned());
        }
    }

    /// Notes that this unit is given out, with all that [`Self::note`] was told of its last run, which took this long.
    pub fn is_given_out(&mut self, unit: &str, took: Duration) {
        self.price.all += took;
        self.price.longest = self.price.longest.max(took);
        self.is_other |= match self.met.get(unit).is_some_and(|met| !met.with.is_empty()) {
            true => self.tried.again.insert(unit.to_owned()),
            false => self.tried.again.remove(unit),
        };
        if self.is_untried {
            return;
        }
        let looked = self.met.get(unit).into_iter().flat_map(|met| &met.looked).cloned();
        let places: BTreeSet<String> = looked.chain(self.reads.contains(unit).then(|| MADE.to_owned())).collect();
        if !places.is_empty() {
            self.waits.entry(unit.to_owned()).or_default().extend(places);
        }
    }

    /// Notes how this unit ended. One that is kept rests, so what it tried is over. One that ran in this run can be decided once
    /// more and stay as it is, and that says nothing.
    pub fn ends(&mut self, unit: &str, is_kept: bool) {
        if !is_kept {
            self.ran.insert(unit.to_owned());
        } else if !self.ran.contains(unit) {
            self.is_other |= self.tried.at.remove(unit).is_some() | self.tried.again.remove(unit);
        }
    }

    /// Notes whether units wait from now on though a place is free.
    pub fn waits(&mut self, is_so: bool, now: Instant) {
        self.price.since = is_so.then(|| self.price.since.unwrap_or(now));
    }

    /// Notes that one ended for which others waited. Gives for how long units waited so far where that is too long. Then nobody
    /// waits any more.
    pub fn had_a_turn(&mut self, now: Instant) -> Option<Duration> {
        let Price { waited, since, all, longest } = &mut self.price;
        *waited += since.take().map_or(Duration::ZERO, |since| now.saturating_duration_since(since));
        let places = u32::try_from(self.places).unwrap_or(u32::MAX).max(1);
        if self.is_over || *waited <= (*all / places).max(*longest).max(LONGER) {
            return None;
        }
        (self.is_over, self.is_untried) = (true, true);
        // Whoever has not ended has others beside it now.
        self.waits.retain(|unit, _| self.ran.contains(unit));
        Some(*waited)
    }

    /// From now on nobody waits any more in this run. Who waited until now has tried it.
    pub fn lets_all_go(&mut self) {
        self.is_over = true;
        self.let_go = self.waits.keys().filter(|unit| !self.ran.contains(*unit)).cloned().collect();
    }

    /// Ends the run, and gives what was tried so far where that is another thing than at the begin. A place counts as tried
    /// where one that waits there ran, and one for which it waits too.
    pub fn end(&mut self) -> Option<&Tried> {
        let mut changers: HashMap<&str, Vec<&str>> = HashMap::new();
        for (unit, met) in self.met.iter().filter(|(unit, _)| self.ran.contains(*unit)) {
            met.changed.iter().for_each(|place| changers.entry(place).or_default().push(unit));
        }
        for (unit, places) in self.waits.iter().filter(|(unit, _)| self.ran.contains(*unit)) {
            for place in places {
                let is_tried = match place.as_str() {
                    // Where only units ran that it does not read from, it rests, and that takes this back.
                    MADE => self.ran.len() > 1,
                    place => changers.get(place).is_some_and(|all| all.iter().any(|one| one != unit)),
                };
                if is_tried {
                    let let_go = self.let_go.contains(unit);
                    let before = self.tried.at.entry(unit.clone()).or_default().insert(place.clone(), let_go);
                    self.is_other |= before != Some(let_go);
                }
            }
        }
        std::mem::take(&mut self.is_other).then_some(&self.tried)
    }
}

impl Runs {
    /// Notes that this request is given out.
    pub fn is_given_out(&mut self, id: u64, took: Duration, now: Instant) {
        self.open.insert(id, Run { took, since: now, began: false });
        self.moved = Some(now);
    }

    /// Notes that the host says that a unit of this request begins. The first time counts.
    pub fn begins(&mut self, id: u64, now: Instant) {
        if let Some(run) = self.open.get_mut(&id).filter(|run| !run.began) {
            (run.began, run.since) = (true, now);
            (self.says_begins, self.moved) = (true, Some(now));
        }
    }

    /// Notes that a unit ended, and that nothing more comes of its request where it `is_done`.
    pub fn ends(&mut self, id: u64, is_done: bool, now: Instant) {
        if is_done {
            self.open.remove(&id);
        }
        self.moved = Some(now);
    }

    /// From when on nobody waits any more for the units of this request ([`lets_go_after`]). One of which the host did not say yet
    /// that it begins waits for those that run. So its time counts from when something moved last, and it is that of the longest
    /// of these.
    pub fn lets_go(&self, id: u64) -> Option<Instant> {
        let run = self.open.get(&id)?;
        if run.began || !self.says_begins {
            return Some(run.since + lets_go_after(run.took));
        }
        let longest = self.open.values().filter(|run| run.began).map(|run| run.took).max().unwrap_or_default();
        Some(self.moved.unwrap_or(run.since) + lets_go_after(longest))
    }
}

impl<'a> Beside<'a> {
    /// Adds a unit that runs too.
    pub fn add(&mut self, turns: &'a Turns, unit: &'a str) {
        if turns.is_over {
            return;
        }
        self.units.push(unit);
        if let Some(met) = turns.met.get(unit) {
            self.looked.extend(met.looked.iter().map(String::as_str));
            self.changed.extend(met.changed.iter().map(String::as_str));
        }
    }

    /// Why this unit does not start beside them: one of the two looked at a place and the other one changed it, or one of them
    /// `reads` what the other one makes. Of many units that all look at one place and change it each met only those that ran beside
    /// it, so with the names of these alone each run would have others meet there.
    pub fn keeps_out(&self, turns: &'a Turns, reads: impl Fn(&str, &str) -> bool, unit: &'a str) -> Option<Meet<'a>> {
        let met = turns.met.get(unit);
        let of_it = met.into_iter().flat_map(|met| &met.looked).filter(|place| self.changed.contains(place.as_str()));
        let of_them = met.into_iter().flat_map(|met| &met.changed).filter(|place| self.looked.contains(place.as_str()));
        if let Some(place) = of_it.chain(of_them).next() {
            return Some(Meet::At(place));
        }
        let from = |one: &str, other: &str| turns.reads.contains(one) && reads(one, other);
        let of_one = |other: &&'a str| match from(unit, other) {
            true => Some(Meet::Made(other)),
            false => from(other, unit).then_some(Meet::Made(unit)),
        };
        self.units.iter().find_map(of_one)
    }
}

/// Where two units meet.
#[derive(Clone, Copy, Debug, Eq, Ord, PartialEq, PartialOrd)]
pub enum Meet<'a> {
    /// At this place.
    At(&'a str),
    /// At what this unit makes.
    Made(&'a str),
}

impl std::fmt::Display for Meet<'_> {
    fn fmt(&self, to: &mut std::fmt::Formatter) -> std::fmt::Result {
        match self {
            Self::At(place) => write!(to, "{place}"),
            Self::Made(unit) => write!(to, "what {unit} makes"),
        }
    }
}

/// Where the reason of a run lies.
enum Lies<'a> {
    At(&'a str),
    Elsewhere,
    Unclear,
}

fn place_of(why: &Why) -> Lies<'_> {
    let of = |question| match (path_of(question), question) {
        (Some(path), _) => Lies::At(path),
        // The answer of the plug-in can rest on any place.
        (None, Question::Own(..) | Question::Asks(_) | Question::View(_) | Question::Load(_)) => Lies::Unclear,
        (None, _) => Lies::Elsewhere,
    };
    match why {
        Why::Changed { question, .. } | Why::Used { question, .. } => of(question),
        Why::Excluded(excluded) => match &excluded.kind {
            NotUsed::Incomplete(Gap::Raced { path, .. }) => Lies::At(path),
            NotUsed::Incomplete(Gap::Changed { question }) => of(question),
            _ => Lies::Unclear,
        },
        Why::NoRecord | Why::OutputLost(_) => Lies::Elsewhere,
    }
}

#[cfg(test)]
mod tests {
    use super::{Beside, Meet, Runs, Tried, Turns, lets_go_after};
    use crate::message::{Answer, Question, Why};
    use std::time::{Duration, Instant};

    fn changed(path: &str) -> Why {
        let question = Question::File(path.to_owned());
        Why::Changed { question, then: Answer::Absent, now: Answer::Absent, then_text: None, now_text: None }
    }

    /// Whether `b` waits for `a` in a run in which both start for this reason, where the last run saw `a` change `db` and `b`
    /// look there; and what the next run gets of it.
    fn run(tried: Tried, why: &Why, ran: &[&str]) -> (bool, Tried) {
        run_with(tried, why, ran, Some(2))
    }

    /// What the store says where the last start of these was one because of a unit beside them.
    fn again(units: &[&str], mut tried: Tried) -> Tried {
        tried.again.extend(units.iter().map(|unit| (*unit).to_owned()));
        tried
    }

    /// Begins a run in which all of these are to run, and in which each may wait.
    fn begin(units: &[&str], places: usize) -> Turns {
        let mut turns = Turns::begin(again(units, Tried::default()), Some(places));
        units.iter().for_each(|unit| turns.runs(unit, &changed("db")));
        turns
    }

    fn run_with(tried: Tried, why: &Why, ran: &[&str], places: Option<usize>) -> (bool, Tried) {
        let tried = again(&["b"], tried);
        let mut turns = Turns::begin(tried.clone(), places);
        turns.runs("b", why);
        turns.note("b", "db", ["a".to_owned()]);
        turns.is_given_out("b", Duration::ZERO);
        let waits = {
            let mut beside = Beside::default();
            beside.add(&turns, "a");
            beside.keeps_out(&turns, |_, _| false, "b").is_some()
        };
        ran.iter().for_each(|unit| turns.ends(unit, false));
        (waits, turns.end().cloned().unwrap_or(tried))
    }

    #[test]
    fn a_unit_waits_once_at_a_place_and_again_only_after_it_was_kept_or_ran_for_another_reason() {
        let (waits, tried) = run(Tried::default(), &changed("db"), &["a", "b"]);
        assert!(waits && tried.at["b"].contains_key("db"), "{tried:?}");
        let (waits, tried) = run(tried, &changed("db"), &["a", "b"]);
        assert!(!waits && tried.at["b"].contains_key("db"), "it brought nothing: {tried:?}");
        for why in [changed("in.txt"), Why::NoRecord] {
            assert!(run(tried.clone(), &why, &["a", "b"]).0, "it runs for another reason: {why:?}");
        }
        let mut turns = Turns::begin(tried.clone(), Some(2));
        turns.ends("b", true);
        let rests = turns.end().cloned().expect("another one");
        assert!(run(rests, &changed("db"), &["a", "b"]).0, "it was kept");
        let mut turns = Turns::begin(tried, Some(2));
        turns.ends("a", true);
        assert_eq!(turns.end(), None, "nothing to write");
    }

    /// A run in which nobody asked for turns: nobody waits, and it says nothing of waiting to a later run that does take turns.
    /// But what rests in it rests.
    #[test]
    fn a_run_without_turns_holds_nobody_back_and_tries_nothing() {
        let nothing = again(&["b"], Tried::default());
        assert_eq!(run_with(Tried::default(), &changed("db"), &["a", "b"], None), (false, nothing));
        let (_, tried) = run(Tried::default(), &changed("db"), &["a", "b"]);
        assert_eq!(run_with(tried.clone(), &changed("db"), &["a", "b"], None), (false, tried.clone()));
        let mut turns = Turns::begin(tried, None);
        let now = Instant::now();
        turns.waits(true, now);
        assert_eq!(turns.had_a_turn(now + Duration::from_hours(1)), None, "nobody waited");
        turns.ends("b", true);
        assert_eq!(turns.end(), Some(&Tried::default()));
    }

    /// `a` ran on until `b` was let go. It may wait for what `b` does, so `b` does not wait for it again, whatever it runs for.
    #[test]
    fn a_unit_that_was_let_go_waits_again_only_after_it_was_kept() {
        let mut turns = begin(&["b"], 2);
        turns.note("b", "db", ["a".to_owned()]);
        turns.is_given_out("b", Duration::ZERO);
        turns.lets_all_go();
        ["a", "b"].iter().for_each(|unit| turns.ends(unit, false));
        let tried = turns.end().cloned().expect("another one");
        for why in [changed("db"), changed("in.txt"), Why::NoRecord] {
            let (waits, next) = run(tried.clone(), &why, &["a", "b"]);
            assert_eq!((waits, &next), (false, &tried), "{why:?}");
        }
        let mut turns = Turns::begin(tried, Some(2));
        turns.ends("b", true);
        assert_eq!(turns.end(), Some(&Tried::default()));
    }

    #[test]
    fn a_place_is_not_tried_where_nobody_ran_for_whom_the_unit_waits() {
        assert!(run(Tried::default(), &changed("db"), &["b"]).1.at.is_empty());
        // What the two do in this run says nothing of waiting: they were given out before anybody knew.
        let mut turns = Turns::begin(Tried::default(), Some(2));
        turns.is_given_out("b", Duration::ZERO);
        turns.note("b", "db", ["a".to_owned()]);
        ["a", "b"].iter().for_each(|unit| turns.ends(unit, false));
        assert_eq!(turns.end(), None);
    }

    /// `b` starts because of `a` for the first time, and once more after that. It is the second of these starts that waits. A start
    /// for another reason between the two, or a run that keeps it, begins the count anew; a run in which nobody decided it does not.
    #[test]
    fn a_unit_waits_only_where_its_last_start_was_because_of_a_unit_beside_it_too() {
        let next = |tried: &Tried, met: bool| {
            let mut turns = Turns::begin(tried.clone(), Some(2));
            turns.runs("b", &changed(if met { "db" } else { "in.txt" }));
            if met {
                turns.note("b", "db", ["a".to_owned()]);
            }
            turns.is_given_out("b", Duration::ZERO);
            let mut beside = Beside::default();
            beside.add(&turns, "a");
            let waits = beside.keeps_out(&turns, |_, _| false, "b").is_some();
            // Only `b` ran, so it tried nothing.
            turns.ends("b", false);
            (waits, turns.end().cloned().unwrap_or_else(|| tried.clone()))
        };
        let (waits, once) = next(&Tried::default(), true);
        assert!(!waits && once == again(&["b"], Tried::default()), "{once:?}");
        assert!(next(&once, true).0);
        assert_eq!(next(&once, false), (false, Tried::default()));
        let mut kept = Turns::begin(once.clone(), Some(2));
        kept.ends("b", true);
        assert_eq!(kept.end(), Some(&Tried::default()));
        let mut other = Turns::begin(once, Some(2));
        other.runs("c", &Why::NoRecord);
        other.is_given_out("c", Duration::ZERO);
        other.ends("c", false);
        assert_eq!(other.end(), None, "`b` still waits in the next run");
    }

    /// Each of these reads what all others make, and met one of them at one file. In the next run it would meet another one at another
    /// file. So it waits for all from which it reads, and `other`, from which none reads, waits for nobody. That is tried once too,
    /// at whichever of the files they meet after that.
    #[test]
    fn a_unit_waits_for_all_from_which_it_reads_and_not_only_for_the_one_that_it_met() {
        let reads = |one: &str, from: &str| one != from && one != "other" && from != "other";
        let next = |tried: &Tried, place: &str| {
            let mut turns = Turns::begin(tried.clone(), Some(4));
            for unit in ["a", "b", "c", "other"] {
                turns.runs(unit, &changed(place));
                if unit != "other" {
                    turns.note(unit, place, ["gone".to_owned()]);
                    turns.reads_others(unit);
                }
                turns.is_given_out(unit, Duration::ZERO);
            }
            let waits = |running: &'static str, unit: &'static str| {
                let mut beside = Beside::default();
                beside.add(&turns, running);
                beside.keeps_out(&turns, reads, unit).map(|meet| meet.to_string())
            };
            let all = [waits("a", "b"), waits("c", "a"), waits("other", "a"), waits("b", "other")];
            ["a", "b", "c", "other"].iter().for_each(|unit| turns.ends(unit, false));
            (all, turns.end().cloned().unwrap_or_else(|| tried.clone()))
        };
        let (waits, tried) = next(&Tried::default(), "out/a");
        assert_eq!(waits, [const { None }; 4], "it is the first start in a row");
        let (waits, tried) = next(&tried, "out/b");
        assert_eq!(waits, [Some("what a makes".to_owned()), Some("what c makes".to_owned()), None, None]);
        let (waits, tried) = next(&tried, "out/c");
        assert_eq!(waits, [const { None }; 4], "it brought nothing");
        let mut kept = Turns::begin(tried, Some(4));
        ["a", "b", "c"].iter().for_each(|unit| kept.ends(unit, true));
        assert_eq!(kept.end(), Some(&Tried::default()));
    }

    #[test]
    fn only_units_that_met_at_a_place_wait_and_only_one_that_looked_there_for_one_that_changed_it() {
        let mut turns = begin(&["b", "c"], 2);
        // `a` changed it; `b` and `c` only looked.
        turns.note("b", "db", ["a".to_owned()]);
        turns.note("c", "db", ["a".to_owned()]);
        ["b", "c"].iter().for_each(|unit| turns.is_given_out(unit, Duration::ZERO));
        let waits = |running: &'static str, unit: &'static str| {
            let mut beside = Beside::default();
            beside.add(&turns, running);
            beside.keeps_out(&turns, |_, _| false, unit)
        };
        assert_eq!([waits("a", "b"), waits("b", "a"), waits("c", "a")], [Some(Meet::At("db")); 3]);
        assert_eq!([waits("b", "c"), waits("a", "other"), waits("other", "b")], [None; 3]);
    }

    #[test]
    fn a_unit_that_runs_much_longer_than_last_time_holds_nobody_back() {
        assert_eq!(lets_go_after(Duration::ZERO), Duration::from_secs(10));
        assert_eq!(lets_go_after(Duration::from_secs(3)), Duration::from_secs(10));
        assert_eq!(lets_go_after(Duration::from_secs(60)), Duration::from_secs(180));
    }

    /// What a host can say of a unit that begins, in seconds from the start: one place, on which `1` runs for 20 s and then `2`, for
    /// which somebody waits. Each took 5 s the last time, so 15 s without anything that moves is too long.
    struct Host {
        runs: Runs,
        start: Instant,
    }

    impl Host {
        fn new() -> Self {
            let (mut runs, start) = (Runs::default(), Instant::now());
            [1, 2].iter().for_each(|id| runs.is_given_out(*id, Duration::from_secs(5), start));
            Self { runs, start }
        }

        fn at(&self, second: u64) -> Instant {
            self.start + Duration::from_secs(second)
        }

        fn begins(&mut self, id: u64, second: u64) {
            self.runs.begins(id, self.at(second));
        }

        /// From which second on nobody waits for `2`.
        fn lets_go(&self) -> u64 {
            (self.runs.lets_go(2).expect("it is open") - self.start).as_secs()
        }
    }

    #[test]
    fn the_time_in_the_queue_of_a_host_is_no_time_that_a_unit_runs() {
        let mut host = Host::new();
        host.begins(1, 1);
        host.runs.ends(1, true, host.at(12));
        host.begins(2, 13);
        assert_eq!(host.lets_go(), 13 + 15);
    }

    #[test]
    fn a_unit_of_which_a_host_never_says_that_it_begins_holds_nobody_for_ever() {
        let mut host = Host::new();
        assert_eq!(host.lets_go(), 15, "it says nothing of any unit");
        host.begins(1, 1);
        assert_eq!(host.lets_go(), 1 + 15, "it says it of the other one alone");
        host.runs.ends(1, true, host.at(12));
        assert_eq!(host.lets_go(), 12 + 10, "nothing runs any more");
    }

    #[test]
    fn a_unit_of_which_a_host_says_too_late_that_it_begins_is_let_go_before() {
        let mut host = Host::new();
        host.begins(1, 1);
        host.runs.ends(1, true, host.at(12));
        assert_eq!(host.lets_go(), 22, "it runs since then, and the host says it at 40 s");
        host.begins(2, 40);
        assert_eq!(host.lets_go(), 40 + 15);
    }

    #[test]
    fn a_unit_of_which_a_host_says_twice_that_it_begins_gets_no_more_time() {
        let mut host = Host::new();
        host.begins(2, 1);
        [5, 10, 14].iter().for_each(|second| host.begins(2, *second));
        assert_eq!(host.lets_go(), 1 + 15);
    }

    #[test]
    fn a_word_on_a_unit_that_is_not_open_changes_nothing() {
        let mut host = Host::new();
        host.begins(3, 9);
        assert_eq!(host.lets_go(), 15);
        host.runs.ends(1, true, host.at(2));
        host.begins(1, 9);
        assert_eq!(host.lets_go(), 15);
    }

    /// Ten units meet at one place, and each took so long the last time, while units that have nothing to do with it are open at so
    /// many places. Gives how many of them had their turn when nobody waited any more, and those that tried it.
    fn had_turns_beside(took: Duration, places: usize, open: usize) -> (usize, Vec<String>) {
        let units: Vec<String> = (0..10).map(|number| format!("u{number}")).collect();
        let mut turns = begin(&units.iter().map(String::as_str).collect::<Vec<_>>(), places);
        for unit in &units {
            turns.note(unit, "db", units.iter().filter(|other| *other != unit).cloned());
            turns.is_given_out(unit, took);
        }
        let (mut now, mut had) = (Instant::now(), 0);
        for unit in &units {
            let mut beside = Beside::default();
            beside.add(&turns, unit);
            if units.iter().any(|other| other != unit && beside.keeps_out(&turns, |_, _| false, other).is_some()) {
                turns.waits(turns.has_a_place(open), now);
                now += took;
                had += 1;
            }
            turns.ends(unit, false);
            assert!(turns.had_a_turn(now).is_none() || had < 10, "the last one keeps nobody waiting");
        }
        (had, turns.end().expect("another one").at.keys().cloned().collect())
    }

    fn had_turns(took: Duration, places: usize) -> (usize, Vec<String>) {
        had_turns_beside(took, places, 1)
    }

    /// Who waits while each place is taken would not start without turns either.
    #[test]
    fn turns_cost_nothing_while_no_place_is_free() {
        assert_eq!(had_turns_beside(Duration::from_mins(5), 2, 1).0, 6);
        assert_eq!(had_turns_beside(Duration::from_mins(5), 2, 2).0, 10);
    }

    /// Ten units of 5 minutes, two at once, take 25 minutes, so the turns may take that long too, and then the rest runs at once. Those
    /// that ran by then tried it, and the turn of the others comes the next time.
    #[test]
    fn turns_end_once_they_cost_as_much_as_the_run() {
        let units = |count| (0..count).map(|number| format!("u{number}")).collect::<Vec<_>>();
        let minutes = Duration::from_mins;
        assert_eq!(had_turns(minutes(5), 2), (6, units(6)), "a bit more than 25 minutes");
        assert_eq!(had_turns(minutes(5), 8), (2, units(2)), "on eight places they take 6.25 minutes");
        assert_eq!(had_turns(minutes(5), 1_000_000), (2, units(2)), "and never less than the longest one");
    }

    #[test]
    fn turns_that_cost_less_than_a_minute_never_end() {
        let seconds = Duration::from_secs;
        assert_eq!(had_turns(seconds(6), 8).0, 10, "60 s, and on eight places it takes 7.5 s");
        assert_eq!(had_turns(seconds(7), 8).0, 9, "63 s");
    }
}
