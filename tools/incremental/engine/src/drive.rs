//! The engine drives: it asks for the units, decides about each after what it needs, and runs those that it must.

use crate::engine::{Engine, Foresight, Heard};
use crate::foreseen::StartPut;
use crate::message::{Claim, Ended, Kept, Observer, Question, Unit, Unplaced, Use, Verdict, Why};
use crate::plan::Plan;
use crate::plugin::WithoutRun;
use crate::store::Record;
use crate::turns::{Beside, Meet, Runs};
use crate::{Early, Error, Result};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::path::PathBuf;
use std::rc::Rc;
use std::time::{Duration, Instant, SystemTime};

/// How a unit ended.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum End {
    /// An earlier result was given out, and its outputs were in their place. This one vouches for its record.
    Kept(Observer),
    /// An earlier result was given out, and an output was put back.
    Restored(Observer),
    /// It ran and has a result. The text is how its language says that.
    Ran(Why, Option<String>),
    /// It ran and has no result.
    Failed(Why, String),
    /// It could not run.
    CannotRun(String),
    /// An earlier result held, and an output of it could not be put in its place: it has no result, and it did not run. This
    /// says which output, where, and why.
    Unplaced(Unplaced),
}

impl End {
    /// Whether the unit has a result.
    pub fn is_good(&self) -> bool {
        matches!(self, Self::Kept(_) | Self::Restored(_) | Self::Ran(..))
    }

    /// Whether the unit ran or an output of it was put back.
    fn did_something(&self) -> bool {
        !matches!(self, Self::Kept(_) | Self::CannotRun(_) | Self::Unplaced(_))
    }
}

/// Settles these units and all that they need, or all units where `wanted` is empty. Up to `jobs` requests to run units
/// are open at the same time.
pub fn drive(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    // This starts every unit itself, so the engine knows when one may write.
    engine.share_looks();
    engine.note_loaded()?;
    let ends = settle(engine, wanted, jobs)?;
    match wanted.iter().find(|unit| !ends.contains_key(*unit)) {
        None => Ok(ends),
        Some(unit) => Err(Error::new(format!("there is no unit {unit}"))),
    }
}

/// The same, for as many of the wanted units as there are. One that another unit makes can be gone after that ran.
///
/// The units are decided again, all of them, where something was withdrawn while they were settled, or where the load of
/// the project does not hold once they are ([`Engine::confirm_load`]): a keep that rests on the load stands only then. So
/// they are where a unit made something anew that the load had read, and where the project can't be loaded again the run
/// ends with an error ([`Engine::made_anew`]). And so they are once at most where an output that was put back changed the
/// answer of a look that served on ([`Engine::confirm_looks`]), and once where a unit of the pass may have got "nothing" for a
/// path that goes up out of a directory that the pass made later ([`Engine::went_up_early`]); where that comes again, the run
/// ends as one that read too early, and the host runs again. A unit that ran or was restored in an earlier pass and is kept in
/// a later one is told as in the earlier one. For a host that looks back ([`Engine::look_back`]) all is decided once more, once,
/// where somebody wrote unsaid.
///
/// Whatever has units decided again, one that ran in this run starts again in it only where an output of another unit that it
/// read is another one now, and once at most. All else that is wrong with its record is for the next run, and this one says so
/// ([`Engine::later`]).
fn settle(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    engine.begin_run();
    let ends = pass(engine, wanted, jobs).and_then(|ends| engine.note_struck().map(|()| ends));
    // Also where the run ends with an error: what ended before that has its result.
    let is_said = engine.end_run();
    ends.and_then(|ends| is_said.map(|()| ends))
}

/// Passes over the units until one stands ([`settle`]).
fn pass(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    let (mut before, mut went_up, mut looked_again) = (BTreeMap::new(), false, false);
    // How each unit ended that failed in an earlier pass of this run.
    let mut failed: BTreeMap<String, End> = BTreeMap::new();
    let ends = loop {
        engine.begin_pass();
        let number = engine.store().withdrawn()?.number;
        let mut ends = Drive::new(engine, wanted, jobs, &failed).settle().inspect_err(|_| {
            // What ended has a result, whatever went wrong after it.
            let _ = engine.rescue();
        })?;
        for (unit, end) in &mut ends {
            if let Some(did) = before.remove(unit)
                && matches!(end, End::Kept(_))
            {
                *end = did;
            }
        }
        let is_confirmed = engine.confirm_looks();
        // What the pass did is written before the load is confirmed, which can take long.
        engine.close()?;
        let is_old = engine.takes_old();
        if !is_old && engine.confirm_load()? && is_confirmed && engine.store().withdrawn()?.number == number {
            match engine.made_anew() {
                None => {
                    let wrote =
                        ends.values().any(|end| matches!(end, End::Ran(..) | End::Restored(_) | End::Failed(..)));
                    let units = ends.iter().filter(|(_, end)| end.is_good()).map(|(unit, _)| unit.as_str());
                    let went = engine.went_up_early(wrote, units);
                    match went {
                        None if !wrote => break ends,
                        None if looked_again => {
                            engine.tell_left();
                            break ends;
                        }
                        None => match engine.saw_another() {
                            None => break ends,
                            // Once at most: a file that somebody writes all the time would end no run.
                            Some(path) => {
                                looked_again = true;
                                let path = path.display();
                                crate::aside::tell(&format!("{path} changed during the run: all is decided once more"));
                                crate::profile::event_at("all is decided once more");
                            }
                        },
                        Some((unit, read)) if went_up => {
                            let restored = ends.into_iter().filter(|(_, end)| matches!(end, End::Restored(_)));
                            let restored = restored.map(|(unit, _)| unit).collect();
                            return Err(Error::read_too_early(Early { unit: Some(unit), read, restored }));
                        }
                        Some(_) => went_up = true,
                    }
                }
                Some(why) if !engine.loads_again(&why.to_string())? => {
                    let restored = ends.into_iter().filter(|(_, end)| matches!(end, End::Restored(_)));
                    return Err(Error::read_too_early(Early {
                        restored: restored.map(|(unit, _)| unit).collect(),
                        ..why
                    }));
                }
                Some(_) => {}
            }
        }
        let of_failed = ends.iter().filter(|(_, end)| matches!(end, End::Failed(..)));
        failed.extend(of_failed.map(|(unit, end)| (unit.clone(), end.clone())));
        // A pass that ends early has no end for the units that it did not come to: what an earlier one did with them stays.
        before.extend(ends.into_iter().filter(|(_, end)| matches!(end, End::Ran(..) | End::Restored(_))));
    };
    Ok(ends)
}

/// What is so of a unit now, before anything runs.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Now {
    /// Its result is still good and in its place. This one vouches for its record.
    Holds(Observer),
    /// Its result is still good, and these outputs of it would be put back from the store, which has all of them.
    Restores(Observer, Vec<String>),
    /// It would run.
    Runs(Why),
    /// Nobody can say before this unit, which it needs, is settled.
    Waits(String),
    /// Its record holds only on answers that rest on the load of the project, which only a run starts and compares
    /// ([`Engine::rests_on_the_load`]). A unit behind it waits.
    Unknown,
    /// Its result is still good, and an output of it can not be put in its place: the run fails the unit, as with
    /// [`End::Unplaced`].
    Unplaced(Unplaced),
}

/// What is so of these units now, or of all where `wanted` is empty. Nothing is run and nothing is put back, so a unit
/// behind one that has to run only waits: whether that one's outputs come out equal is not known. A unit behind one whose
/// outputs are put back is decided by what the run puts there, which the store has. Nor is a unit known whose record rests
/// on the load of the project, as no load starts.
pub fn status(engine: &mut Engine, wanted: &[String]) -> Result<BTreeMap<String, Now>> {
    status_from(engine, wanted, Vec::new(), Vec::new())
}

/// [`status`], after what the start of the run writes before any unit (`start`) and the directories whose owner write bit it
/// sets (`writable`, [`Engine::foresee_start`]): each unit is decided from what lies there then.
pub fn status_from(
    engine: &mut Engine,
    wanted: &[String],
    start: Vec<(PathBuf, StartPut)>,
    writable: Vec<PathBuf>,
) -> Result<BTreeMap<String, Now>> {
    // Nothing runs here, so a look serves each decision until it returns.
    engine.with_shared_looks(|engine| {
        let now = engine.foresee_start(start, writable).and_then(|()| statuses(engine, wanted));
        engine.forget_foreseen();
        now
    })
}

fn statuses(engine: &mut Engine, wanted: &[String]) -> Result<BTreeMap<String, Now>> {
    let mut now: BTreeMap<String, Now> = BTreeMap::new();
    let mut plan = Plan::for_status();
    list(engine, &mut plan, None, wanted)?;
    loop {
        // As in the run, where nothing runs.
        let all_hold = now.values().all(|one| matches!(one, Now::Holds(_) | Now::Restores(..)));
        let ready = plan.take(all_hold, usize::MAX);
        if ready.is_empty() {
            now.extend(plan.waiting().map(|(unit, need)| (unit.to_owned(), Now::Waits(need.to_owned()))));
            unordered(engine, &plan, &mut now);
            return Ok(now);
        }
        for (unit, verdict) in ready.iter().zip(engine.hold(&ready)?) {
            let mut settles = false;
            // It rests on what an output that is put back holds, and nothing can say that before it is back.
            let untold = engine.untold(&unit.unit);
            let is = match verdict {
                _ if untold.is_some() => Now::Waits(untold.unwrap_or_default()),
                Verdict::Keep { .. } | Verdict::Restore { .. } if engine.rests_on_the_load(&unit.unit) => Now::Unknown,
                Verdict::Keep { observed_by, .. } => {
                    settles = true;
                    Now::Holds(observed_by)
                }
                Verdict::Restore { observed_by, outputs } => match engine.foresee(&unit.unit, &outputs)? {
                    Foresight::Runs(why) => Now::Runs(why),
                    Foresight::Unplaced(unplaced) => Now::Unplaced(unplaced),
                    // A unit that makes others lists them from the disk, where its outputs are not back yet: those wait.
                    Foresight::Restores(names, is_told) => {
                        settles = is_told && !unit.makes;
                        Now::Restores(observed_by, names)
                    }
                    // The plug-in leaves each output that is not in its place as it is: the run keeps the unit.
                    Foresight::Keeps => {
                        settles = true;
                        Now::Holds(observed_by)
                    }
                },
                Verdict::Run(why) => Now::Runs(why),
            };
            if settles {
                engine.settle(&unit.unit);
                if unit.makes {
                    list(engine, &mut plan, Some(&unit.unit), wanted)?;
                }
                plan.settle(&unit.unit, true)?;
            }
            now.insert(unit.unit.clone(), is);
        }
    }
}

/// Of the units that hold, or that the run puts back, each that reads where a unit writes that can run in this run waits
/// for it, and in turn each that reads where that one writes. Nothing orders the two ([`Engine::reads_from`]): the run
/// decides the one before the other writes there, or after. A unit writes at the places of its results, and at those that
/// the plug-in says ([`Unit::writes`]); where it has no result and says none, nobody waits for it. Where every unit
/// holds, nothing writes, and nothing is compared.
fn unordered(engine: &Engine, plan: &Plan, now: &mut BTreeMap<String, Now>) {
    let is_settled = |is: &Now| matches!(is, Now::Holds(_) | Now::Restores(..) | Now::Unplaced(_));
    let places = |unit: &str| engine.places_of(unit, plan.unit(unit).map_or(&[][..], |unit| &unit.writes));
    let mut writes = engine.writes();
    for (unit, _) in now.iter().filter(|(_, is)| !is_settled(is)) {
        for place in places(unit) {
            writes.add(&place, unit);
        }
    }
    if !engine.may_read_at(&writes) {
        return;
    }
    while !writes.is_empty() {
        let held = now.iter().filter(|(_, is)| matches!(is, Now::Holds(_) | Now::Restores(..)));
        let found: Vec<(String, String)> =
            held.filter_map(|(unit, _)| Some((unit.clone(), engine.reads_from(unit, &writes)?))).collect();
        if found.is_empty() {
            return;
        }
        for (unit, by) in found {
            for place in places(&unit) {
                writes.add(&place, &unit);
            }
            now.insert(unit, Now::Waits(by));
        }
    }
}

/// A unit that holds, and that gave something else when it ran again.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Rerun {
    /// Its name.
    pub unit: String,
    /// The outputs that its record has.
    pub kept: BTreeMap<String, Kept>,
    /// The outputs of the new run.
    pub now: BTreeMap<String, Kept>,
    /// Why the new run failed, where it did.
    pub failed: Option<String>,
    /// What the new run asked and the record does not have. One of these may be what the record misses.
    pub new: Vec<Question>,
}

/// Runs up to `count` of these units again that hold now, and gives how many ran and which gave something else. Such a
/// unit gives another result for the same answers, or its record misses something. That record is withdrawn, with each that
/// says the same.
pub fn rerun(engine: &mut Engine, wanted: &[String], count: usize, jobs: usize) -> Result<(usize, Vec<Rerun>)> {
    // This starts every unit itself, so the engine knows when one may write.
    engine.share_looks();
    let holds = status(engine, wanted)?.into_iter().filter(|(_, now)| matches!(now, Now::Holds(_)));
    let holds: Vec<String> = holds.map(|(unit, _)| unit).collect();
    let step = holds.len().div_ceil(count.max(1)).max(1);
    let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    let first = since.subsec_nanos() as usize % step;
    let sample: Vec<String> = holds.into_iter().skip(first).step_by(step).take(count).collect();
    let before: Vec<Rc<Record>> = sample.iter().filter_map(|unit| engine.used(unit)).collect();
    engine.force(sample.iter().cloned());
    let ends = if sample.is_empty() { Ok(BTreeMap::new()) } else { settle(engine, &sample, jobs) };
    engine.force([]);
    let mut ends = ends?;
    let (mut count, mut differ) = (0, Vec::new());
    for (unit, record) in sample.iter().zip(before) {
        let failed = match ends.remove(unit) {
            Some(end) if end.is_good() => None,
            Some(End::Failed(_, why)) => Some(why),
            // It did not run, because of another one.
            _ => continue,
        };
        count += 1;
        let now = engine.outputs(unit).filter(|_| failed.is_none()).cloned().unwrap_or_default();
        if failed.is_some() || now != record.outputs {
            let new = engine.store().records(unit).first().map(|new| engine.store().new_questions(&record, new));
            engine.withdraw(&record, "a check ran the unit again, and it gave something else")?;
            let (unit, kept, new) = (unit.clone(), record.outputs.clone(), new.unwrap_or_default());
            differ.push(Rerun { unit, kept, now, failed, new });
        }
    }
    Ok((count, differ))
}

/// Asks for the units of the project, or for those that a unit made. A wanted unit that is not among those of the project can
/// be one that another unit makes, and nobody knows which, so each unit that makes others is wanted then.
fn list(engine: &mut Engine, plan: &mut Plan, maker: Option<&str>, wanted: &[String]) -> Result<Rc<[Unit]>> {
    let units = engine.units(maker)?;
    let of_project: BTreeMap<&str, bool> = units.iter().map(|unit| (unit.unit.as_str(), unit.makes)).collect();
    let seeks = maker.is_none() && wanted.iter().any(|one| !of_project.contains_key(one.as_str()));
    let mut are_wanted: BTreeSet<String> = wanted.iter().cloned().collect();
    are_wanted.extend(of_project.iter().filter(|(_, makes)| seeks && **makes).map(|(unit, _)| (*unit).to_owned()));
    let is_wanted = |unit: &str| maker.is_none() && (wanted.is_empty() || are_wanted.contains(unit));
    // To follow what each unit needs costs more than to see that each has a record of this version.
    if engine.store().has_waiting() && units.iter().any(|unit| engine.store().records(&unit.unit).is_empty()) {
        engine.meet(needed(&units, |unit| maker.is_some() || is_wanted(unit)));
    }
    let reads = engine.reads(&units, plan.all().chain(units.iter().map(|unit| unit.unit.as_str())))?;
    plan.add(maker, &units, &reads, is_wanted)?;
    Ok(units)
}

/// Those of these units that are wanted, with all that they need.
fn needed(units: &[Unit], is_wanted: impl Fn(&str) -> bool) -> impl Iterator<Item = &str> {
    let by_name: HashMap<&str, &Unit> = units.iter().map(|unit| (unit.unit.as_str(), unit)).collect();
    let mut next: Vec<&Unit> = units.iter().filter(|unit| is_wanted(&unit.unit)).collect();
    let mut needed: BTreeSet<&str> = BTreeSet::new();
    while let Some(unit) = next.pop() {
        if needed.insert(&unit.unit) {
            next.extend(unit.needs.iter().filter_map(|need| by_name.get(need.as_str())));
        }
    }
    needed.into_iter()
}

/// A request to run units.
struct Open {
    units: Vec<(Unit, Why)>,
    until: Option<Instant>,
    ended: bool,
}

/// A unit that has an end.
struct Settled {
    end: End,
    /// How many units had an end when this one was decided. Only those can count as settled before it.
    decided: usize,
    /// How many had one when this one got it, itself included.
    settled: usize,
    /// How many had one when the last of this one and of those that it made got it.
    with_made: usize,
}

struct Drive<'a, 'b> {
    engine: &'a mut Engine<'b>,
    wanted: &'a [String],
    /// How each unit ended that failed in an earlier pass of this run.
    failed: &'a BTreeMap<String, End>,
    jobs: usize,
    plan: Plan,
    /// The units of the project, as `plan` got them.
    listed: Option<Rc<[Unit]>>,
    /// The units that have a result and make others, for which nobody asked yet.
    makers: Vec<String>,
    settled: HashMap<String, Settled>,
    /// How many units had an end when each of those that wait or run was decided.
    decided: HashMap<String, usize>,
    count: usize,
    queue: Vec<(Unit, Why)>,
    /// The units of a request that took too long, and that nobody knows to be the one that did.
    alone: BTreeSet<String>,
    /// The units that made their outputs a second time.
    twice: BTreeSet<String>,
    open: HashMap<u64, Open>,
    /// Whether a unit made something anew that the load of the project had read, or another run something on which this pass
    /// rests. What this pass decides after that can rest on the old one, so it starts nothing more.
    is_late: bool,
    /// The units that another run keeps from being given out, each with what for.
    busy: Vec<(Unit, Use)>,
    /// When to ask for them again.
    ask_at: Instant,
    /// The units that did not run because they have to be decided again. The plug-in holds their claims.
    again: BTreeSet<String>,
    /// Whether the profile was told how many units were decided before the first unit started.
    told_first: bool,
    /// How many requests started and how many units were put back in this pass: what can make a round other than the one
    /// before it ([`Standstill`]).
    did: usize,
    standstill: Standstill,
    /// The orders by [`Unit::after`] that were dropped and said, so each is said once.
    dropped: BTreeSet<(String, String)>,
    /// How long the open requests have run.
    runs: Runs,
}

/// How long to wait before a claim is asked for again that another run held.
const ASKS_AGAIN: Duration = Duration::from_millis(500);

/// How many units it decides at a time while others run. An end is heard between two portions, so what waits for that end
/// waits no longer than one takes.
const PORTION: usize = 256;

/// What the last round of [`Drive::list_again`] held back. A round that holds back the same units, for the same reasons, as
/// the round before it, where nothing started and nothing was put back in between, sees the project as that one saw it: so
/// would every round after it, and the run would never end.
#[derive(Default)]
struct Standstill {
    /// How many requests started and units were put back before that round, and each unit that it held back with what it
    /// waits for.
    last: Option<(usize, BTreeMap<String, String>)>,
}

impl Standstill {
    /// Takes a round. `did` counts the requests that started and the units that were put back in the pass so far. Gives the
    /// words of the error where this round is the one before it again.
    fn round(&mut self, did: usize, held: BTreeMap<String, String>) -> Option<String> {
        if !held.is_empty() && self.last.as_ref().is_some_and(|(before, last)| *before == did && *last == held) {
            let waits: Vec<String> = held.iter().map(|(unit, what)| format!("{unit} waits for {what}")).collect();
            return Some(format!(
                "the run can not go on: two rounds in a row started nothing, put nothing back, and held back the same units: \
                 {}. The next run decides them anew",
                waits.join("; ")
            ));
        }
        self.last = Some((did, held));
        None
    }
}

impl<'a, 'b> Drive<'a, 'b> {
    fn new(engine: &'a mut Engine<'b>, wanted: &'a [String], jobs: usize, failed: &'a BTreeMap<String, End>) -> Self {
        Self {
            engine,
            wanted,
            failed,
            jobs: jobs.max(1),
            plan: Plan::default(),
            listed: None,
            makers: Vec::new(),
            settled: HashMap::new(),
            decided: HashMap::new(),
            count: 0,
            queue: Vec::new(),
            alone: BTreeSet::new(),
            twice: BTreeSet::new(),
            open: HashMap::new(),
            is_late: false,
            busy: Vec::new(),
            ask_at: Instant::now(),
            again: BTreeSet::new(),
            told_first: false,
            did: 0,
            standstill: Standstill::default(),
            dropped: BTreeSet::new(),
            runs: Runs::default(),
        }
    }

    fn settle(mut self) -> Result<BTreeMap<String, End>> {
        self.list(None)?;
        // A circle is refused before anything is given out: the work of a build that cannot end is work for nothing. Two
        // units that make one path are not refused here. The one that is settled first keeps or runs, and the other is
        // refused with the words of `Engine::other_maker`.
        if let Some((unit, need)) = self.plan.circle() {
            return Err(Error::new(format!("some units need each other: {unit} waits for {need}")));
        }
        // Only the order of the decisions: what probably runs, and all that it waits for, comes before the rest. It is
        // asked for here, where every unit of the project is in the plan and nothing has run.
        let changed = self.engine.what_changed(self.plan.needed())?;
        self.plan.expect(&changed);
        loop {
            if self.waits_for_others() && self.ask_at <= Instant::now() && self.engine.can_ask() {
                self.claim_busy()?;
            }
            // Only until a unit can start. The others are decided while that one runs, a portion at a time.
            let mut is_left = !self.is_late && self.engine.can_ask();
            while is_left && self.queue.is_empty() && self.open.is_empty() {
                is_left = self.decide()?;
            }
            if is_left && !self.open.is_empty() {
                is_left = self.decide()?;
            }
            if !self.is_late {
                self.start()?;
            }
            if !self.open.is_empty() || self.waits_for_others() {
                self.wait(is_left && self.engine.can_ask())?;
                continue;
            }
            if self.is_late {
                // Another run may wait for one of these, and this one for that run in its next pass.
                let queued: Vec<&str> = self.queue.iter().map(|(unit, _)| unit.unit.as_str()).collect();
                self.engine.let_go(&queued)?;
                return Ok(self.settled.into_iter().map(|(unit, one)| (unit, one.end)).collect());
            }
            if let Some((unit, need)) = self.plan.waiting().next() {
                return Err(Error::new(format!("some units need each other: {unit} waits for {need}")));
            }
            if !self.settled.values().any(|one| one.end.did_something()) || !self.list_again()? {
                let needed: BTreeSet<&str> = self.plan.needed().collect();
                let ends = self.settled.into_iter().filter(|(unit, _)| needed.contains(unit.as_str()));
                return Ok(ends.map(|(unit, one)| (unit, one.end)).collect());
            }
        }
    }

    /// Whether a unit waits for another run in this project.
    fn waits_for_others(&self) -> bool {
        !self.is_late && !self.busy.is_empty()
    }

    fn list(&mut self, maker: Option<&str>) -> Result<()> {
        let units = list(self.engine, &mut self.plan, maker, self.wanted)?;
        if maker.is_none() {
            self.listed = Some(units);
        }
        for (unit, other) in self.plan.dropped() {
            if self.dropped.insert((unit.clone(), other.clone())) {
                let why = "which comes after it already, so the two would wait for each other";
                crate::aside::tell(&format!("{unit} is decided without waiting for {other}, {why}"));
            }
        }
        Ok(())
    }

    /// Whether nothing that ran or came back can have changed the order in which the units were decided: the project has the
    /// same units, each was decided after all that it needs and reads from, and what ran changed neither from which unit
    /// another one reads nor read itself from one that was settled later. Then a new list would say to decide nothing again,
    /// and this asks only about what ran, and not about each path of the project.
    fn is_still_in_order(&mut self) -> Result<bool> {
        let units = self.engine.units(None)?;
        if !self.plan.is_in_order() || !self.listed.as_ref().is_some_and(|listed| Rc::ptr_eq(listed, &units)) {
            return Ok(false);
        }
        let did = self.settled.iter().filter(|(_, one)| one.end.did_something());
        let did: Vec<Unit> = did.filter_map(|(unit, _)| self.plan.unit(unit).cloned()).collect();
        let Some(reads) = self.engine.reads_since(&units, &did)? else { return Ok(false) };
        // One without an end is not wanted here, and did nothing.
        let is_before = |unit: &str, other: &str| match (self.settled.get(unit), self.settled.get(other)) {
            (Some(one), Some(other)) => other.settled <= one.decided,
            _ => true,
        };
        Ok(reads.iter().all(|(unit, others)| others.iter().all(|other| is_before(unit, other))))
    }

    /// The units that ran, and of which the plug-in says something else now than their run did
    /// ([`Engine::answered_otherwise`]). Only where another one did something after it was decided can that be. Such a unit is
    /// decided again: where the answer rests on what another one made it starts again, and else the run says that the next one
    /// starts it.
    fn answered_otherwise(&mut self, is_asked: bool) -> Result<BTreeSet<String>> {
        let did = |one: &&Settled| one.end.did_something();
        let mut ends: Vec<usize> = self.settled.values().filter(did).map(|one| one.settled).collect();
        ends.sort_unstable();
        let is_open = |(unit, one): &(&String, &Settled)| {
            // Its own end is one of those after its decision.
            let after = ends.len() - ends.partition_point(|end| *end <= one.decided);
            matches!(one.end, End::Ran(..)) && after > 1 && !self.twice.contains(*unit)
        };
        let open = self.settled.iter().filter(is_open).filter_map(|(unit, _)| self.plan.unit(unit).cloned());
        let open: Vec<Unit> = open.collect();
        self.engine.answered_otherwise(&open, is_asked)
    }

    /// Asks for all units again, because what ran may have changed which there are and what they need. False where nothing
    /// is left to do. A unit is decided again where it needs one that got its result after this one was decided. Where this
    /// round holds back the same units as the round before it, and nothing started or was put back since, the next round could
    /// only do the same: the run ends with an error that says what each of them waits for ([`Standstill`]).
    fn list_again(&mut self) -> Result<bool> {
        // What each unit made is read from its record.
        let is_asked = self.engine.flush()?;
        let otherwise = self.answered_otherwise(is_asked)?;
        if otherwise.is_empty() && self.is_still_in_order()? {
            return Ok(false);
        }
        self.plan = Plan::default();
        self.list(None)?;
        // Each unit that this round holds back, with what it waits for.
        let mut held: BTreeMap<String, String> = BTreeMap::new();
        loop {
            let ready = self.plan.take(true, usize::MAX);
            if ready.is_empty() {
                self.engine.only(self.plan.all());
                for (unit, need) in self.plan.waiting() {
                    let need = if need.is_empty() { "a unit that is not settled" } else { need };
                    held.entry(unit.to_owned()).or_insert_with(|| format!("{need}, which it needs or reads from"));
                }
                if let Some(why) = self.standstill.round(self.did, held) {
                    return Err(Error::new(why));
                }
                return Ok(self.plan.release() || self.plan.waiting().next().is_some());
            }
            for unit in ready {
                let one = self.settled.get(&unit.unit);
                let is_before = |one: &Settled, other: &str| {
                    self.settled.get(other).is_some_and(|other| other.settled <= one.decided)
                };
                // What a unit needs is the other one with all that it made, unless that one is needed alone.
                let has_all = |one: &Settled, need: &str| {
                    let is_alone = self.plan.unit(need).is_some_and(|need| need.needed_alone);
                    let count = |need: &Settled| if is_alone { need.settled } else { need.with_made };
                    self.settled.get(need).is_some_and(|need| count(need) <= one.decided)
                };
                let needs = |one: &&Settled| unit.needs.iter().all(|need| has_all(one, need));
                let Some(one) = one.filter(needs) else {
                    let open = unit.needs.iter().filter(|need| one.is_none_or(|one| !has_all(one, need)));
                    let open: Vec<&str> = open.map(String::as_str).collect();
                    held.insert(unit.unit.clone(), format!("{}, which it needs", open.join(", ")));
                    self.plan.hold_back(&unit.unit)?;
                    continue;
                };
                // Whoever lists a directory counts as reading from all that make something below it. That matters only where
                // the unit would see something else now. Two units can read from each other, so this ends where one of them
                // made its outputs a second time. Its record says what it saw, so the next run goes on from there.
                let late = self.plan.reads(&unit.unit).filter(|other| !is_before(one, other));
                let late: BTreeSet<&str> = late.collect();
                let sees_another = || {
                    otherwise.contains(&unit.unit) || !late.is_empty() && self.engine.sees_another(&unit.unit, &late)
                };
                if !self.twice.contains(&unit.unit) && sees_another() {
                    let why = if otherwise.contains(&unit.unit) {
                        "the plug-in, which answers otherwise now than its run saw".to_owned()
                    } else {
                        let late: Vec<&str> = late.iter().copied().collect();
                        format!("{}, which wrote where it reads after it was decided", late.join(", "))
                    };
                    held.insert(unit.unit.clone(), why);
                    self.plan.hold_back(&unit.unit)?;
                    continue;
                }
                let is_good = one.end.is_good();
                if is_good && unit.makes {
                    self.list(Some(&unit.unit))?;
                }
                self.plan.settle(&unit.unit, is_good)?;
            }
        }
    }

    /// Decides about each unit that is ready. False where there is none.
    fn decide(&mut self) -> Result<bool> {
        if let Some(maker) = self.makers.pop() {
            self.list(Some(&maker))?;
            self.plan.settle(&maker, true)?;
            return Ok(true);
        }
        let most = if self.open.is_empty() { usize::MAX } else { PORTION };
        let ready = self.plan.take(self.open.is_empty() && self.queue.is_empty() && self.busy.is_empty(), most);
        if ready.is_empty() {
            return Ok(false);
        }
        let mut units = Vec::with_capacity(ready.len());
        for unit in ready {
            self.decided.insert(unit.unit.clone(), self.count);
            match self.plan.bad(&unit).map(|bad| format!("it needs {bad}, which has no result")) {
                Some(why) => self.end(&unit, End::CannotRun(why))?,
                None => units.push(unit),
            }
        }
        let verdicts = self.engine.hold(&units)?;
        self.take(units.into_iter().zip(verdicts).collect(), None)?;
        Ok(true)
    }

    /// Decides these units again, whose claims the plug-in holds for this use. A unit that has to run now keeps its claim.
    fn decide_again(&mut self, units: Vec<Unit>, claimed: Use) -> Result<()> {
        if units.is_empty() {
            return Ok(());
        }
        let names: Vec<&str> = units.iter().map(|unit| unit.unit.as_str()).collect();
        if !self.engine.look_again(&names)? {
            self.is_late = true;
            return self.engine.let_go(&names);
        }
        self.decided.extend(units.iter().map(|unit| (unit.unit.clone(), self.count)));
        let verdicts = self.engine.hold(&units)?;
        self.take(units.into_iter().zip(verdicts).collect(), Some(claimed))
    }

    /// Asks for the units again that another run held. What that run did counts, so they are decided again.
    fn claim_busy(&mut self) -> Result<()> {
        let (keep, put_back): (Vec<_>, Vec<_>) =
            std::mem::take(&mut self.busy).into_iter().partition(|(_, what)| *what == Use::Keep);
        for (units, what) in [(keep, Use::Keep), (put_back, Use::PutBack)] {
            let names: Vec<&str> = units.iter().map(|(unit, _)| unit.unit.as_str()).collect();
            let claims = self.engine.claim(&names, what)?;
            let mut free = Vec::new();
            for ((unit, what), claim) in units.into_iter().zip(claims) {
                if claim == Claim::Busy { self.busy.push((unit, what)) } else { free.push(unit) }
            }
            self.decide_again(free, what)?;
        }
        self.ask_at = Instant::now() + ASKS_AGAIN;
        Ok(())
    }

    /// Does what was decided. A result is given out only while no other run works on what it reads or makes. `claimed` says
    /// for what the plug-in holds the claims of these units already, and then they were decided under them.
    fn take(&mut self, units: Vec<(Unit, Verdict)>, claimed: Option<Use>) -> Result<()> {
        let use_of = |verdict: &Verdict| match verdict {
            Verdict::Run(_) => None,
            Verdict::Keep { .. } => Some(Use::Keep),
            Verdict::Restore { .. } => Some(Use::PutBack),
        };
        // To put back asks for more than to keep. Whoever holds only the less gives it back first, and asks as anybody.
        let is_held = |verdict: &Verdict| {
            claimed == Some(Use::PutBack) || claimed.is_some() && use_of(verdict) == Some(Use::Keep)
        };
        if claimed.is_some() {
            let less: Vec<&str> =
                units.iter().filter(|(_, is)| !is_held(is)).map(|(unit, _)| unit.unit.as_str()).collect();
            self.engine.let_go(&less)?;
        }
        let mut claims: HashMap<String, Claim> = HashMap::new();
        for what in [Use::Keep, Use::PutBack] {
            let asks = units.iter().filter(|(_, is)| !is_held(is) && use_of(is) == Some(what));
            let asks: Vec<&str> = asks.map(|(unit, _)| unit.unit.as_str()).collect();
            let said = self.engine.claim(&asks, what)?;
            claims.extend(asks.into_iter().map(str::to_owned).zip(said));
        }
        let (mut again, mut taken, mut ended) = ((Vec::new(), Vec::new()), Vec::with_capacity(units.len()), Vec::new());
        for (unit, verdict) in units {
            match (claims.get(&unit.unit), use_of(&verdict)) {
                (Some(Claim::Busy), Some(what)) => {
                    if self.busy.is_empty() {
                        self.ask_at = Instant::now() + ASKS_AGAIN;
                    }
                    self.busy.push((unit, what));
                    continue;
                }
                (Some(Claim::Again), Some(Use::Keep)) => {
                    again.0.push(unit);
                    continue;
                }
                (Some(Claim::Again), Some(Use::PutBack)) => {
                    again.1.push(unit);
                    continue;
                }
                _ => {}
            }
            taken.push((unit, verdict));
        }
        let asked: Vec<String> =
            taken.iter().filter(|(_, is)| use_of(is).is_some()).map(|(unit, _)| unit.unit.clone()).collect();
        let asked: Vec<&str> = asked.iter().map(String::as_str).collect();
        let (mut given, mut done) = (self.engine.give_all(&asked)?.into_iter(), Vec::with_capacity(asked.len()));
        for (unit, verdict) in taken {
            let before = self.settled.get(&unit.unit).map(|one| &one.end);
            let has_made = before.is_some_and(End::did_something);
            let was_good = before.is_some_and(End::is_good);
            if has_made && !matches!(verdict, Verdict::Keep { .. }) {
                self.twice.insert(unit.unit.clone());
            }
            let (kept, what) = match verdict {
                Verdict::Run(_) if self.engine.stays_failed(&unit.unit) && self.failed.contains_key(&unit.unit) => {
                    self.end(&unit, self.failed[&unit.unit].clone())?;
                    continue;
                }
                Verdict::Run(why) => {
                    self.engine.note_to_run(&unit.unit, &why, self.plan.reads(&unit.unit).next().is_some());
                    self.queue.push((unit, why));
                    continue;
                }
                Verdict::Keep { observed_by, .. } => (End::Kept(observed_by), Use::Keep),
                Verdict::Restore { observed_by, .. } => (End::Restored(observed_by), Use::PutBack),
            };
            let (given, took) =
                given.next().ok_or_else(|| Error::new(format!("nobody said whether {} is given out", unit.unit)))?;
            if matches!(given, Ok(Some(_))) && self.engine.is_decided_again(&unit.unit) {
                // It was decided with looks from before an output was put back. It is held once more, under the claim
                // that it has: it keeps it, so it is not in `done`, which gives the claims back.
                match what {
                    Use::Keep => again.0.push(unit),
                    Use::PutBack => again.1.push(unit),
                }
                continue;
            }
            done.push(unit.unit.clone());
            let end = match given {
                Ok(Some(why)) => {
                    self.engine.note_to_run(&unit.unit, &why, self.plan.reads(&unit.unit).next().is_some());
                    self.queue.push((unit, why));
                    continue;
                }
                // The plug-in left each output that was not in its place as it is: nothing was put back.
                Ok(None) => match kept {
                    End::Restored(by) if self.engine.is_kept_as_is(&unit.unit) => End::Kept(by),
                    kept => kept,
                },
                Err(why) => End::Unplaced(why),
            };
            self.end(&unit, end.clone())?;
            if !was_good || !matches!(end, End::Kept(_)) {
                let restored = self.engine.restored(&unit.unit);
                ended.push(WithoutRun { unit: unit.unit, end, restored, took });
            }
        }
        self.engine.let_go(&done.iter().map(String::as_str).collect::<Vec<_>>())?;
        self.engine.tell_ended(ended)?;
        self.decide_again(again.0, Use::Keep)?;
        self.decide_again(again.1, Use::PutBack)
    }

    fn end(&mut self, unit: &Unit, end: End) -> Result<()> {
        self.count += 1;
        if !matches!(end, End::CannotRun(_) | End::Unplaced(_)) {
            self.engine.note_end(&unit.unit, matches!(end, End::Kept(_) | End::Restored(_)));
        }
        self.did += usize::from(matches!(end, End::Restored(_)));
        self.is_late |= matches!(end, End::Ran(..) | End::Restored(_)) && self.engine.changes_the_load(&unit.unit);
        // Whoever waits for it probably runs now, so what they wait for is decided before the rest.
        if matches!(end, End::Ran(..) | End::Restored(_)) {
            self.plan.came(&unit.unit)?;
        }
        let decided = self.decided.remove(&unit.unit).unwrap_or_default();
        if end.is_good() && unit.makes {
            self.makers.push(unit.unit.clone());
        } else {
            self.plan.settle(&unit.unit, end.is_good())?;
        }
        let one = match (self.settled.remove(&unit.unit), end) {
            (Some(before), End::Kept(_)) if before.end.is_good() => Settled { decided, ..before },
            (_, end) => {
                for maker in self.plan.makers(&unit.unit) {
                    if let Some(maker) = self.settled.get_mut(maker) {
                        maker.with_made = self.count;
                    }
                }
                Settled { end, decided, settled: self.count, with_made: self.count }
            }
        };
        self.settled.insert(unit.unit.clone(), one);
        Ok(())
    }

    /// The places in the queue of the units that go in one request, for the first such group that fits. Units of one asker
    /// go together, but not those with a limit to their time and those without. A unit that met another one when it ran last
    /// ([`crate::turns`]) waits until that one ended, in a group too. What does not run holds nobody back, so where nothing
    /// runs there is always a group, and of two that wait for each other the first in the queue starts.
    fn group(&self, fits: impl Fn(usize) -> bool) -> Option<BTreeSet<usize>> {
        let (turns, running) = (self.engine.turns(), self.running());
        let mut seen = BTreeSet::new();
        for (place, (unit, _)) in self.queue.iter().enumerate() {
            if self.keeps_out(&running, &unit.unit).is_some() {
                continue;
            }
            let is_alone = |unit: &Unit| unit.asker.is_none() || self.alone.contains(&unit.unit);
            if !is_alone(unit) && !seen.insert((&unit.asker, unit.time_ms.is_some())) {
                continue;
            }
            let is_with = |other: &Unit| {
                let of_one = (&other.asker, other.time_ms.is_some()) == (&unit.asker, unit.time_ms.is_some());
                other.unit == unit.unit || !is_alone(unit) && !is_alone(other) && of_one
            };
            let mut with = running.clone();
            let group = self.queue.iter().enumerate().skip(place).filter(|(_, (other, _))| {
                let is_one = is_with(other) && self.keeps_out(&with, &other.unit).is_none();
                if is_one {
                    with.add(turns, &other.unit);
                }
                is_one
            });
            let (places, beside): (BTreeSet<usize>, Vec<Option<usize>>) =
                group.map(|(place, (unit, _))| (place, unit.beside)).unzip();
            if fits(beside.into_iter().flatten().min().unwrap_or(usize::MAX)) {
                return Some(places);
            }
        }
        None
    }

    /// The units that run.
    fn at_work(&self) -> impl Iterator<Item = &str> {
        self.open.values().flat_map(|open| &open.units).map(|(unit, _)| unit.unit.as_str())
    }

    /// Where these met others ([`crate::turns`]).
    fn running(&self) -> Beside<'_> {
        let mut running = Beside::default();
        self.at_work().for_each(|unit| running.add(self.engine.turns(), unit));
        running
    }

    /// Why this unit does not start beside those ([`crate::turns`]).
    fn keeps_out<'s>(&'s self, beside: &Beside<'s>, unit: &'s str) -> Option<Meet<'s>> {
        beside.keeps_out(self.engine.turns(), |one, other| self.plan.reads_from(one, other), unit)
    }

    /// Whether a unit waits for this one.
    fn holds(&self, unit: &str) -> bool {
        let mut beside = Beside::default();
        beside.add(self.engine.turns(), unit);
        self.queue.iter().any(|(one, _)| self.keeps_out(&beside, &one.unit).is_some())
    }

    /// Lets all go that wait, where a unit for which one waits runs much longer than the last time.
    fn let_go(&mut self) {
        let now = Instant::now();
        let is_late = |id: &u64| self.runs.lets_go(*id).is_some_and(|at| at <= now);
        let late = self.open.iter().filter(|(id, _)| is_late(id)).flat_map(|(_, open)| &open.units);
        let late = late.map(|(unit, _)| &unit.unit).find(|unit| self.holds(unit));
        if let Some(unit) = late {
            crate::aside::tell(&format!(
                "nobody waits any more in this run: {unit} runs much longer than the last time"
            ));
            self.engine.turns_mut().lets_all_go();
        }
    }

    /// Says once in a run that units take turns in it, which and because of which place: the run takes longer for it, and nothing
    /// else would tell the user why. Gives whether any waits though a place is free.
    fn tell_turns(&mut self) -> bool {
        let (turns, running) = (self.engine.turns(), self.running());
        let mut waits: BTreeMap<Meet, Vec<&str>> = BTreeMap::new();
        for (unit, _) in &self.queue {
            if let Some(place) = self.keeps_out(&running, &unit.unit) {
                waits.entry(place).or_default().push(&unit.unit);
            }
        }
        let Some((place, units)) = waits.iter().max_by_key(|(_, units)| units.len()) else { return false };
        let holds = |one: &&str| {
            let mut beside = Beside::default();
            beside.add(turns, one);
            self.keeps_out(&beside, units[0]).is_some()
        };
        let first: Vec<&str> = self.at_work().filter(holds).collect();
        let more = if waits.len() > 1 { format!(", and so at {} more", waits.len() - 1) } else { String::new() };
        let line = format!(
            "{} units take turns in this run, such as {} after {}: one of them changes {place} while another one looks there{more}. \
             Where one needs what another one makes there, declare it, and none waits for that",
            first.len() + units.len(),
            units[0],
            first.first().unwrap_or(&"another one"),
        );
        if self.engine.turns_mut().tells() {
            crate::aside::tell(&line);
        }
        true
    }

    /// Fills the free places.
    fn start(&mut self) -> Result<()> {
        self.let_go();
        while self.open.len() < self.jobs && self.engine.can_ask() {
            let running = self.open.values().flat_map(|open| &open.units).map(|(unit, _)| unit);
            let most = running.filter_map(|unit| unit.beside).min().unwrap_or(usize::MAX);
            let Some(places) = self.group(|group| self.open.len() < most.min(group).max(1)) else {
                let does_wait = self.engine.turns().has_a_place(self.open.len()) && self.tell_turns();
                self.engine.turns_mut().waits(does_wait, Instant::now());
                return Ok(());
            };
            let mut place = 0;
            let units = self.queue.extract_if(.., |_| {
                place += 1;
                places.contains(&(place - 1))
            });
            let units: Vec<(Unit, Why)> = units.collect();
            let time = units.iter().map(|(unit, _)| unit.time_ms).sum::<Option<u64>>();
            if !std::mem::replace(&mut self.told_first, true) {
                // What the first unit of a run waited for: the decisions that were taken before it could be given out.
                let decided = self.decided.len() + self.count;
                crate::profile::note("decided_before_the_first_start", decided as u64);
            }
            let id = self.engine.start(units.iter().map(|(unit, why)| (unit.unit.clone(), why.clone())).collect())?;
            self.did += 1;
            let until = time.map(|time| Instant::now() + Duration::from_millis(time));
            let took = units.iter().map(|(unit, _)| self.engine.took(&unit.unit)).sum();
            self.runs.is_given_out(id, took, Instant::now());
            self.open.insert(id, Open { units, until, ended: false });
        }
        self.engine.turns_mut().waits(false, Instant::now());
        Ok(())
    }

    /// Waits until the plug-in says something, and takes all that it said by then. Where there are more units to decide, it
    /// waits for nothing and takes only what is there.
    fn wait(&mut self, is_left: bool) -> Result<()> {
        let late = self.open.values().filter_map(|open| open.until).min();
        let write = self.engine.write_by();
        let ask = self.waits_for_others().then_some(self.ask_at);
        let now = Instant::now();
        // A unit that waits for one of these starts then.
        let lets_go = self
            .open
            .keys()
            .filter_map(|id| self.runs.lets_go(*id))
            .filter(|at| *at > now && !self.queue.is_empty())
            .min();
        let until = late.into_iter().chain(write).chain(ask).chain(lets_go).min();
        let is_time = until.is_some_and(|until| until <= now);
        match self.engine.event(if is_left { Some(now) } else { until })? {
            Some(heard) => self.hear(heard)?,
            None if late.is_some_and(|late| late <= Instant::now()) => return self.late(),
            None if is_left && !is_time => return Ok(()),
            // Also where it is only time to ask for a unit again: the other run may wait for what is not written yet.
            None => return self.engine.flush().map(drop),
        }
        while !self.open.is_empty()
            && let Some(heard) = self.engine.event(Some(Instant::now()))?
        {
            self.hear(heard)?;
        }
        Ok(())
    }

    fn hear(&mut self, heard: Heard) -> Result<()> {
        match heard {
            Heard::More | Heard::Ended { ended: Ended::NotRun, .. } => {}
            Heard::Begins(unit) => {
                let is_in = |open: &Open| open.units.iter().any(|(one, _)| one.unit == unit);
                if let Some((id, _)) = self.open.iter().find(|(_, open)| is_in(open)) {
                    self.runs.begins(*id, Instant::now());
                }
            }
            Heard::Ended { unit, ended: Ended::Again, .. } => {
                self.again.insert(unit);
            }
            Heard::Ended { unit, ended, word } => {
                for (id, open) in &mut self.open {
                    if let Some(place) = open.units.iter().position(|(one, _)| one.unit == unit) {
                        let (unit, why) = open.units.remove(place);
                        open.ended = true;
                        self.runs.ends(*id, false, Instant::now());
                        if self.holds(&unit.unit)
                            && let Some(waited) = self.engine.turns_mut().had_a_turn(Instant::now())
                        {
                            crate::aside::tell(&format!(
                                "nobody waits any more in this run: that made it {:.1} s longer so far",
                                waited.as_secs_f64()
                            ));
                        }
                        let end = match ended {
                            Ended::Done => End::Ran(why, word),
                            _ => End::Failed(why, word.unwrap_or_default()),
                        };
                        return self.end(&unit, end);
                    }
                }
            }
            Heard::Done(id) => {
                let Some(open) = self.open.remove(&id) else { return Ok(()) };
                self.runs.ends(id, true, Instant::now());
                let is_again = open.units.iter().any(|(unit, _)| self.again.contains(&unit.unit));
                let mut again = Vec::new();
                for (unit, why) in open.units {
                    if self.again.remove(&unit.unit) {
                        again.push(unit);
                    } else if open.ended || is_again {
                        self.queue.push((unit, why));
                    } else {
                        self.end(&unit, End::CannotRun("the plug-in ran nothing that it was asked to".to_owned()))?;
                    }
                }
                self.decide_again(again, Use::PutBack)?;
            }
        }
        Ok(())
    }

    /// Ends the plug-in, because a request took too long. The units of others that ran beside it are asked for again.
    fn late(&mut self) -> Result<()> {
        self.engine.abandon()?;
        self.runs = Runs::default();
        let now = Instant::now();
        for open in std::mem::take(&mut self.open).into_values() {
            let is_late = open.until.is_some_and(|until| until <= now);
            let is_one = open.units.len() == 1;
            for (unit, why) in open.units {
                if is_late && !is_one {
                    self.alone.insert(unit.unit.clone());
                    self.queue.push((unit, why));
                } else if is_late {
                    let took = unit.time_ms.unwrap_or_default();
                    self.end(&unit, End::Failed(why, format!("it took longer than its {took} ms")))?;
                } else {
                    self.queue.push((unit, why));
                }
            }
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::Standstill;
    use std::collections::BTreeMap;

    fn held(units: &[(&str, &str)]) -> BTreeMap<String, String> {
        units.iter().map(|(unit, what)| ((*unit).to_owned(), (*what).to_owned())).collect()
    }

    #[test]
    fn a_round_like_the_one_before_it_with_nothing_started_between_ends_the_run_and_names_what_waits() {
        let mut standstill = Standstill::default();
        assert_eq!(standstill.round(3, held(&[("b", "a, which wrote")])), None);
        let why = standstill.round(3, held(&[("b", "a, which wrote")])).expect("the same round twice");
        assert!(why.contains("b waits for a, which wrote"), "{why}");
    }

    /// Each control can fail for its own reason: a start between, another unit held back, another reason, or nothing held.
    #[test]
    fn a_round_after_a_start_or_with_other_units_held_back_goes_on() {
        let mut standstill = Standstill::default();
        assert_eq!(standstill.round(3, held(&[("b", "a, which wrote")])), None);
        assert_eq!(standstill.round(4, held(&[("b", "a, which wrote")])), None, "a request started between");
        assert_eq!(standstill.round(4, held(&[("c", "a, which wrote")])), None, "another unit");
        assert_eq!(standstill.round(4, held(&[("c", "d, which it needs")])), None, "another reason");
        assert_eq!(standstill.round(4, held(&[])), None, "nothing held back");
        assert_eq!(standstill.round(4, held(&[])), None, "nothing held back twice");
    }
}
