//! The order: which units are ready, because everything that they need is settled.

use crate::message::Unit;
use crate::{Error, Result};
use std::borrow::Borrow;
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::ops::{Deref, Range};
use std::rc::Rc;

/// The number of a unit in a [`Plan`].
type No = usize;

/// A unit as it was listed. It shares that list: a unit names all that it sees, and a copy of each costs more than the plan.
#[derive(Clone)]
pub struct Listed {
    all: Rc<[Unit]>,
    place: usize,
}

impl Deref for Listed {
    type Target = Unit;

    fn deref(&self) -> &Unit {
        &self.all[self.place]
    }
}

impl Borrow<Unit> for Listed {
    fn borrow(&self) -> &Unit {
        self
    }
}

/// The units that are wanted, with all that they need and all that those make.
#[derive(Default)]
pub struct Plan {
    all: Vec<Planned>,
    by_name: HashMap<String, No>,
    ready: Vec<No>,
    held_back: Vec<No>,
    /// Whether a unit was taken before one from which it turned out to read had its end.
    took_early: bool,
    /// Whether no unit waits for those that it comes after ([`Unit::after`]): a status decides each from what lies there now.
    skips_after: bool,
    /// Whether this is the plan of a status, in which a unit that is decided and has no end would run: one that reads from it
    /// waits for it, as in a run while that one runs ([`Plan::take`]).
    is_status: bool,
    /// The orders that were dropped since [`Plan::dropped`] was asked, each as the unit and the one that it comes after.
    dropped: Vec<(String, String)>,
    /// How often chains were worked out anew ([`Plan::chains_changed`]).
    chains_changed: usize,
}

/// Which of the units that are ready are decided first.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Rank {
    /// A unit waits for it that also waits for one with new outputs, or it is such a unit.
    BehindNew,
    /// A unit waits for it that rests on something that is another thing today, or it is such a unit.
    BelowChanged,
    /// No unit that probably runs is known to wait for it.
    Rest,
}

/// Why a unit waits for another.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Wait {
    /// It needs it.
    Needs,
    /// It comes after it, and does not need it ([`Unit::after`]).
    After,
    /// It reads where the plug-in says that the other one writes ([`Unit::writes`]).
    Said,
    /// It only turned out to read from it.
    Reads,
}

struct Planned {
    unit: Listed,
    /// What it needs, in the order in which it names them. Known once it is needed itself.
    needs: Vec<No>,
    /// The units from which it reads and does not need them: where the plug-in says that they write, or where it only
    /// turned out so.
    reads: Vec<No>,
    /// Those from which it reads that were not added when it was: its maker lists such a unit later in the run, or none
    /// does any more. What is at their outputs can change after it was decided ([`Plan::reads`]).
    reads_elsewhere: Vec<String>,
    is_needed: bool,
    is_decided: bool,
    /// Whether it has its end, and all that it made is added.
    has_end: bool,
    /// How many units it still waits for, which it needs.
    waits: usize,
    /// How many it still waits for where the plug-in says that they write.
    waits_said: usize,
    /// How many it still waits for from which it only turned out to read.
    waits_to_read: usize,
    /// How many it still waits for that it comes after.
    waits_after: usize,
    /// The units that it comes after, of those that it waits for.
    after: Vec<No>,
    /// The units that wait for it, and why.
    behind: Vec<(No, Wait)>,
    /// Itself, until it has an end, and the units that it made and that are not settled.
    open: usize,
    maker: Option<No>,
    /// The first without a result, of this unit and those that it made.
    bad: Option<No>,
    rank: Rank,
    /// How many units stand in the longest chain of those that wait for it, one behind the other, itself counted
    /// ([`Plan::chain`]). Naught where it is not worked out: for a unit that is not needed, and while it is worked out anew.
    chain: usize,
    /// The units that it made.
    made: Range<No>,
}

impl Plan {
    /// A plan for a status, in which no unit waits for those that it comes after ([`Unit::after`]).
    pub fn for_status() -> Self {
        Self { skips_after: true, is_status: true, ..Self::default() }
    }

    /// The orders that were dropped since this was asked last, because each would close a circle: the unit, and the one
    /// that it is decided without waiting for.
    pub fn dropped(&mut self) -> Vec<(String, String)> {
        std::mem::take(&mut self.dropped)
    }

    /// Adds the units that this one made, or those of the project. `reads` has the units from which each one reads, each
    /// with whether the plug-in says that it writes there ([`Unit::writes`]); else it only turned out so.
    pub fn add(
        &mut self,
        maker: Option<&str>,
        units: &Rc<[Unit]>,
        reads: &BTreeMap<String, BTreeMap<String, bool>>,
        wanted: impl Fn(&str) -> bool,
    ) -> Result<()> {
        let maker = maker.map(|maker| self.number(maker)).transpose()?;
        let first = self.all.len();
        for (place, unit) in units.iter().enumerate() {
            if self.by_name.insert(unit.unit.clone(), self.all.len()).is_some() {
                return Err(Error::new(format!("the unit {} is listed twice", unit.unit)));
            }
            self.all.push(Planned {
                unit: Listed { all: units.clone(), place },
                needs: Vec::new(),
                reads: Vec::new(),
                reads_elsewhere: Vec::new(),
                is_needed: false,
                is_decided: false,
                has_end: false,
                waits: 0,
                waits_said: 0,
                waits_to_read: 0,
                waits_after: 0,
                after: Vec::new(),
                behind: Vec::new(),
                open: 1,
                maker,
                bad: None,
                // What a unit made is waited for by those that wait for that unit.
                rank: maker.map_or(Rank::Rest, |maker| self.all[maker].rank),
                chain: 0,
                made: 0..0,
            });
        }
        if let Some(maker) = maker {
            self.all[maker].made = first..self.all.len();
        }
        let mut next = Vec::new();
        for no in first..self.all.len() {
            if let Some(maker) = maker {
                self.all[maker].open += 1;
            }
            if wanted(&self.all[no].unit.unit) || maker.is_some_and(|maker| self.all[maker].is_needed) {
                next.push(no);
            }
        }
        let mut added = Vec::new();
        while let Some(no) = next.pop() {
            if !std::mem::replace(&mut self.all[no].is_needed, true) {
                added.push(no);
                let needs = self.all[no].unit.needs.iter().map(|need| self.number(need));
                let needs = needs.collect::<Result<Vec<No>>>()?;
                next.extend(&needs);
                self.all[no].needs = needs;
            }
        }
        added.sort_unstable();
        for &no in &added {
            let needs: BTreeSet<No> = self.all[no].needs.iter().copied().collect();
            let after = self.all[no].unit.after.iter().filter(|_| !self.skips_after);
            let after: BTreeSet<No> = after.filter_map(|other| self.by_name.get(other).copied()).collect();
            let after: BTreeSet<No> = after.difference(&needs).copied().collect();
            let reads: Vec<(&String, &bool)> = reads.get(&self.all[no].unit.unit).into_iter().flatten().collect();
            let elsewhere = reads.iter().filter(|(unit, _)| !self.by_name.contains_key(*unit));
            let elsewhere: Vec<String> = elsewhere.map(|(unit, _)| (*unit).clone()).collect();
            self.all[no].reads_elsewhere = elsewhere;
            let reads = reads.into_iter().filter_map(|(unit, said)| Some((*self.by_name.get(unit)?, *said)));
            let reads: BTreeMap<No, bool> = reads.filter(|(other, _)| !needs.contains(other)).collect();
            let reads = reads.into_iter().map(|(other, said)| (other, if said { Wait::Said } else { Wait::Reads }));
            let waits =
                needs.iter().map(|need| (*need, Wait::Needs)).chain(after.iter().map(|one| (*one, Wait::After)));
            for (other, wait) in waits.chain(reads) {
                // It waits once for one that it comes after. Where that order closed a circle and was dropped, what it reads
                // from that one counts as it does without the order.
                if matches!(wait, Wait::Said | Wait::Reads) && self.all[no].after.contains(&other) {
                    continue;
                }
                if self.is_settled(other) || !self.all[other].is_needed || self.made(no, other) {
                    continue;
                }
                // The plug-in says that the other one may write where this one reads, and it needs this one: it can never
                // come first, and the two would wait for each other.
                if wait == Wait::Said && self.needs_through(other, no) {
                    continue;
                }
                // An order that closes a circle is dropped: the one that closes it is decided without waiting.
                if wait == Wait::After && (other == no || self.needs_through(other, no)) {
                    self.dropped.push((self.all[no].unit.unit.clone(), self.all[other].unit.unit.clone()));
                    continue;
                }
                self.all[other].behind.push((no, wait));
                *self.count(no, wait) += 1;
                match wait {
                    Wait::Needs => {}
                    Wait::After => self.all[no].after.push(other),
                    Wait::Said | Wait::Reads => self.all[no].reads.push(other),
                }
            }
            self.look(no);
        }
        self.chains(&added);
        Ok(())
    }

    /// Works out the chain anew of these units, and of each whose chain they can change: all that they wait for, and what those
    /// made ([`Plan::chain`]). These units were added, or are needed now, or another one began or stopped to wait for them.
    /// Nobody waits for a settled unit any more, so its chain stays as it is, and so does the chain of all above it. The list
    /// of the project costs one walk over all units and what they wait for, and the list of a unit that makes others one over
    /// what its units wait for.
    fn chains(&mut self, added: &[No]) {
        self.chains_changed += 1;
        for no in added {
            self.all[*no].chain = 0;
        }
        let (mut anew, mut at, mut up) = (added.to_vec(), 0, Vec::new());
        while let Some(&no) = anew.get(at) {
            at += 1;
            let one = &self.all[no];
            let made = if one.unit.needed_alone { 0..0 } else { one.made.clone() };
            up.clear();
            up.extend(one.needs.iter().chain(&one.after).chain(&one.reads).copied().chain(made));
            for other in up.drain(..) {
                if self.all[other].chain != 0 && !self.is_settled(other) {
                    self.all[other].chain = 0;
                    anew.push(other);
                }
            }
        }
        for no in anew {
            if self.all[no].chain == 0 {
                self.chain_of(no);
            }
        }
    }

    /// Works out the chain of this unit, and on the way that of each that has none yet and of which it needs the chain. Units
    /// that read from each other wait for each other: where the walk comes back to a unit that it is still on, that unit
    /// counts for nothing there, so each chain counts each unit once at most.
    fn chain_of(&mut self, no: No) {
        const ON_THE_WAY: usize = usize::MAX;
        self.all[no].chain = ON_THE_WAY;
        // Each unit on the way, how many of those that wait for it were looked at, and the longest chain so far.
        let mut way: Vec<(No, usize, usize)> = vec![(no, 0, 1)];
        while let Some(&(no, at, most)) = way.last() {
            let one = &self.all[no];
            // Those that wait for it, and then the unit that made it: where the ones that wait for that one wait for all
            // that it made, this one stands in its place, with its chain.
            let (next, more) = match one.behind.get(at) {
                Some((behind, _)) => (Some(*behind), 1),
                None if at == one.behind.len() => (one.maker.filter(|maker| !self.all[*maker].unit.needed_alone), 0),
                None => {
                    self.all[no].chain = most;
                    way.pop();
                    continue;
                }
            };
            let top = way.len() - 1;
            match next.map(|next| (next, self.all[next].chain)) {
                Some((next, 0)) => {
                    self.all[next].chain = ON_THE_WAY;
                    way.push((next, 0, 1));
                }
                Some((_, ON_THE_WAY)) | None => way[top].1 += 1,
                Some((_, chain)) => way[top] = (no, at + 1, most.max(chain + more)),
            }
        }
    }

    fn number(&self, unit: &str) -> Result<No> {
        self.by_name.get(unit).copied().ok_or_else(|| Error::new(format!("there is no unit {unit}")))
    }

    /// Whether `no` was made by `maker`, or by what that made. It then has its end already.
    fn made(&self, no: No, maker: No) -> bool {
        std::iter::successors(self.all[no].maker, |no| self.all[*no].maker).any(|one| one == maker)
    }

    /// Whether `unit` needs `other`, or comes after it, itself or through what it needs or comes after.
    fn needs_through(&self, unit: No, other: No) -> bool {
        let (mut next, mut seen) = (vec![unit], BTreeSet::new());
        while let Some(no) = next.pop() {
            for need in self.all[no].needs.iter().chain(&self.all[no].after) {
                if *need == other {
                    return true;
                }
                if seen.insert(*need) {
                    next.push(*need);
                }
            }
        }
        false
    }

    /// Whether nothing waits for this one any more: it has its end, and so has each that it made, where that counts.
    fn is_settled(&self, no: No) -> bool {
        let one = &self.all[no];
        one.open == 0 || (one.has_end && one.unit.needed_alone)
    }

    fn count(&mut self, no: No, wait: Wait) -> &mut usize {
        let one = &mut self.all[no];
        match wait {
            Wait::Needs => &mut one.waits,
            Wait::After => &mut one.waits_after,
            Wait::Said => &mut one.waits_said,
            Wait::Reads => &mut one.waits_to_read,
        }
    }

    fn look(&mut self, no: No) {
        let one = &self.all[no];
        if one.waits + one.waits_after + one.waits_said + one.waits_to_read == 0 && !one.is_decided {
            self.ready.push(no);
        }
    }

    /// Takes the units that are ready which have the first [`Rank`] that one of them has, at most `most` of them, and the
    /// others stay ready. Where none is ready and nothing runs, units wait for each other, and one of them reads from another
    /// without needing it: these are the units that wait only for what they turned out to read, or, where there is none,
    /// those that wait also where the plug-in says that another one writes. None of them waits for one that it comes after.
    /// In a status, where nothing runs, none of them reads from one that would run: that one is decided and has no end.
    pub fn take(&mut self, is_idle: bool, most: usize) -> Vec<Listed> {
        if self.ready.is_empty() && self.held_back.is_empty() && is_idle {
            let would_run = |other: &No| self.all[*other].is_decided && !self.all[*other].has_end;
            let open = |one: &Planned| {
                one.is_needed
                    && !one.is_decided
                    && one.waits + one.waits_after == 0
                    && !(self.is_status && one.reads.iter().any(would_run))
            };
            let waits = |one: &Planned| open(one) && one.waits_said == 0;
            self.ready = (0..self.all.len()).filter(|no| waits(&self.all[*no])).collect();
            if self.ready.is_empty() {
                self.ready = (0..self.all.len()).filter(|no| open(&self.all[*no])).collect();
            }
            self.took_early |= !self.ready.is_empty();
        }
        // One can be ready twice: as one that waits only to read, and again once it waits for nothing. A portion of such
        // ones alone would look like the end, while others are ready, and a decided one says nothing about the rank.
        self.ready.retain(|no| !self.all[*no].is_decided);
        // Three walks over those that are ready for each portion. Where a project makes that too much, one list for each
        // rank takes its place.
        crate::profile::note("ready_walked", self.ready.len() as u64);
        // Only an order. A unit is ready when all that it waits for is settled, whatever its rank is, so a rank that
        // guesses wrong costs time and can never keep anything wrongly.
        let Some(first) = self.ready.iter().map(|no| self.all[*no].rank).min() else { return Vec::new() };
        let (mut taken, mut later) = (Vec::new(), Vec::new());
        for no in std::mem::take(&mut self.ready) {
            // One that stands twice in the list, and was taken as the other one a moment ago.
            if self.all[no].is_decided {
                continue;
            }
            if self.all[no].rank == first && taken.len() < most {
                self.all[no].is_decided = true;
                taken.push(self.all[no].unit.clone());
            } else {
                later.push(no);
            }
        }
        self.ready = later;
        taken
    }

    /// These units probably run. What they wait for is decided before all that no such unit waits for.
    pub fn expect(&mut self, units: &[String]) {
        let units: Vec<No> = units.iter().filter_map(|unit| self.by_name.get(unit).copied()).collect();
        self.raise(units.clone(), Rank::BelowChanged);
        crate::profile::note("units_of_the_first_rank", self.of_the_first_rank() as u64);
        crate::profile::note("of_the_first_rank_through_needs", self.through_needs(&units) as u64);
    }

    /// How many needed units are decided before the rest: those that probably run and all that they wait for.
    pub fn of_the_first_rank(&self) -> usize {
        self.all.iter().filter(|one| one.is_needed && one.rank != Rank::Rest).count()
    }

    /// How many units these wait for by what the project says alone, themselves counted. The others of their rank are
    /// there because a record says that one of them read what they make.
    fn through_needs(&self, units: &[No]) -> usize {
        let (mut seen, mut open) = (BTreeSet::new(), units.to_vec());
        while let Some(no) = open.pop() {
            if !seen.insert(no) {
                continue;
            }
            open.extend(&self.all[no].needs);
        }
        seen.len()
    }

    /// This unit has other outputs than before, or has them back. Those that wait for it probably run, so what they wait
    /// for is decided first.
    pub fn came(&mut self, unit: &str) -> Result<()> {
        let no = self.number(unit)?;
        self.raise(self.all[no].behind.iter().map(|(behind, _)| *behind).collect(), Rank::BehindNew);
        Ok(())
    }

    /// Gives this rank to these units and to all that they wait for, where theirs is a later one. A unit that another one
    /// makes has the rank of that one from the start ([`Plan::add`]), since it is added only once that one is settled.
    fn raise(&mut self, mut units: Vec<No>, rank: Rank) {
        while let Some(no) = units.pop() {
            if self.all[no].rank <= rank {
                continue;
            }
            self.all[no].rank = rank;
            units.extend(&self.all[no].needs);
            units.extend(&self.all[no].reads);
            units.extend(&self.all[no].after);
        }
    }

    /// How many units stand in the longest chain of needed units that wait for this one, one behind the other, itself
    /// counted; naught for a unit that is not in the plan or not needed. Of the units that wait for a place to run, the one
    /// with the longest chain starts first: the build can't end before the last unit of that chain ends. A unit that another
    /// one made has at least the chain of that one, where the units that wait for that one wait for all that it made. A
    /// chain counts units and not their times. Like the rank it is only an order ([`Plan::take`]): it never decides whether
    /// a unit runs or is kept.
    pub fn chain(&self, unit: &str) -> usize {
        self.by_name.get(unit).map_or(0, |no| self.all[*no].chain)
    }

    /// How often the chains were worked out anew: where this is another number than before, a chain may have changed.
    pub fn chains_changed(&self) -> usize {
        self.chains_changed
    }

    /// Whether each unit that was taken had all before it that the list says, and the list was whole from the start: no unit
    /// adds others to it.
    pub fn is_in_order(&self) -> bool {
        !self.took_early && !self.all.iter().any(|one| one.unit.makes)
    }

    /// This unit was taken, and turned out only then to read from these: it waits for each of them that has no end yet, as if
    /// that had been known when it was added, and is taken again after them. False where it waits for none that it did not
    /// wait for before.
    pub fn wait_too(&mut self, unit: &str, reads: &BTreeSet<String>) -> Result<bool> {
        let no = self.number(unit)?;
        let one = &self.all[no];
        let is_known = |other: &No| one.needs.contains(other) || one.after.contains(other) || one.reads.contains(other);
        let is_open = |other: &No| {
            *other != no && self.all[*other].is_needed && !self.is_settled(*other) && !self.made(no, *other)
        };
        let new = reads.iter().filter_map(|other| self.by_name.get(other).copied());
        let new: Vec<No> = new.filter(|other| !is_known(other) && is_open(other)).collect();
        for other in &new {
            self.all[*other].behind.push((no, Wait::Reads));
            self.all[no].reads.push(*other);
            self.all[no].waits_to_read += 1;
            self.all[no].is_decided = false;
        }
        if !new.is_empty() {
            self.chains(&new);
        }
        Ok(!new.is_empty())
    }

    /// The needed units that are not taken and wait for nothing but units from which they only turned out to read
    /// ([`Wait::Reads`]), each with those units. Such an order saves a start: the run may let it go ([`Plan::let_go_of`]).
    pub fn held_by_reads(&self) -> Vec<(&str, Vec<&str>)> {
        let mut held: BTreeMap<No, Vec<&str>> = BTreeMap::new();
        for one in &self.all {
            for (behind, _) in one.behind.iter().filter(|(_, wait)| *wait == Wait::Reads) {
                held.entry(*behind).or_default().push(one.unit.unit.as_str());
            }
        }
        let only_reads = |one: &Planned| {
            one.is_needed
                && !one.is_decided
                && one.waits + one.waits_after + one.waits_said == 0
                && one.waits_to_read > 0
        };
        let held = held.into_iter().filter(|(no, _)| only_reads(&self.all[*no]));
        held.map(|(no, by)| (self.all[no].unit.unit.as_str(), by)).collect()
    }

    /// This unit waits no more for `writer`, from which it only turned out to read ([`Wait::Reads`]): the run lets it go, as
    /// that one ran longer than it may while nothing else could start or end ([`crate::hold`]). What the writer writes where it
    /// read after it was decided is caught as for any reader decided before a writer wrote. False where it did not wait so for
    /// it.
    pub fn let_go_of(&mut self, unit: &str, writer: &str) -> Result<bool> {
        let (no, other) = (self.number(unit)?, self.number(writer)?);
        let Some(place) = self.all[other].behind.iter().position(|one| *one == (no, Wait::Reads)) else {
            return Ok(false);
        };
        self.all[other].behind.remove(place);
        self.all[no].waits_to_read -= 1;
        self.look(no);
        self.chains(&[other]);
        Ok(true)
    }

    /// This unit was taken, and is ready again once [`Plan::release`] is called.
    pub fn hold_back(&mut self, unit: &str) -> Result<()> {
        let no = self.number(unit)?;
        self.held_back.push(no);
        Ok(())
    }

    /// Makes the units ready that were held back. False where there is none.
    pub fn release(&mut self) -> bool {
        for no in &self.held_back {
            self.all[*no].is_decided = false;
        }
        self.ready.append(&mut self.held_back);
        !self.ready.is_empty()
    }

    /// This unit has its end, and all that it made is added.
    pub fn settle(&mut self, unit: &str, is_good: bool) -> Result<()> {
        let mut no = self.number(unit)?;
        if !is_good {
            self.all[no].bad = Some(no);
        }
        self.all[no].has_end = true;
        loop {
            self.all[no].open -= 1;
            if self.is_settled(no) {
                for (behind, wait) in std::mem::take(&mut self.all[no].behind) {
                    *self.count(behind, wait) -= 1;
                    self.look(behind);
                }
            }
            if self.all[no].open > 0 {
                return Ok(());
            }
            let Some(maker) = self.all[no].maker else { return Ok(()) };
            self.all[maker].bad = self.all[maker].bad.or(self.all[no].bad);
            no = maker;
        }
    }

    /// The first unit without a result, of those that this one needs and those that they made, where those count.
    pub fn bad(&self, unit: &str) -> Option<&str> {
        let needs = self.by_name.get(unit).into_iter().flat_map(|no| &self.all[*no].needs).copied();
        let bad = |need: No| self.all[need].bad.filter(|bad| *bad == need || !self.all[need].unit.needed_alone);
        needs.filter_map(bad).map(|bad| self.all[bad].unit.unit.as_str()).next()
    }

    /// The units from which this one reads and that it does not need: also those that were not added when it was, of which
    /// some may be no unit of this run.
    pub fn reads(&self, unit: &str) -> impl Iterator<Item = &str> {
        let one = self.by_name.get(unit).map(|no| &self.all[*no]);
        let reads = one.into_iter().flat_map(|one| &one.reads).map(|other| self.all[*other].unit.unit.as_str());
        reads.chain(one.into_iter().flat_map(|one| &one.reads_elsewhere).map(String::as_str))
    }

    /// The unit that made this one, the one that made that, and so on.
    pub fn makers(&self, name: &str) -> impl Iterator<Item = &str> {
        let maker = self.by_name.get(name).and_then(|no| self.all[*no].maker);
        std::iter::successors(maker, |no| self.all[*no].maker).map(|no| self.all[no].unit.unit.as_str())
    }

    /// The unit of this name, where it was added.
    pub fn unit(&self, name: &str) -> Option<&Unit> {
        self.by_name.get(name).map(|no| &*self.all[*no].unit)
    }

    /// All units that were added.
    pub fn all(&self) -> impl Iterator<Item = &str> {
        self.all.iter().map(|one| one.unit.unit.as_str())
    }

    /// The needed units.
    pub fn needed(&self) -> impl Iterator<Item = &str> {
        self.all.iter().filter(|one| one.is_needed).map(|one| one.unit.unit.as_str())
    }

    /// Whether this is a needed unit.
    pub fn needs(&self, name: &str) -> bool {
        self.by_name.get(name).is_some_and(|no| self.all[*no].is_needed)
    }

    /// The needed units that were not taken, each with one for which it waits.
    pub fn waiting(&self) -> impl Iterator<Item = (&str, &str)> {
        let left = self.all.iter().enumerate().filter(|(_, one)| one.is_needed && !one.is_decided);
        left.map(|(no, one)| {
            let needs = one.needs.iter().chain(&one.reads).chain(&one.after);
            let open = needs.copied().find(|other| !self.is_settled(*other) && !self.made(no, *other));
            (one.unit.unit.as_str(), open.map_or("", |open| self.all[open].unit.unit.as_str()))
        })
    }

    /// A needed unit that can never be ready, with one that it needs: these two stand in a circle of needs, or behind one.
    /// Nothing may be given out to run before this is known, because the build cannot end whatever it makes.
    ///
    /// Only what a unit needs counts. Two units may turn out to read from each other, and [`Plan::take`] settles that.
    /// This is for the plan as it was listed, before anything is decided: the counts of what each unit waits for are the
    /// ones from the list then, and a decision lowers them. The assertion says so, in a release build too.
    pub fn circle(&self) -> Option<(&str, &str)> {
        assert!(
            !self.all.iter().any(|one| one.is_decided),
            "the circle of needs is looked for after a unit was decided, and the counts no longer say what waits"
        );
        let mut waits: Vec<usize> = self.all.iter().map(|one| one.waits).collect();
        let mut ready: Vec<No> = (0..self.all.len()).filter(|no| self.all[*no].is_needed && waits[*no] == 0).collect();
        while let Some(no) = ready.pop() {
            for (behind, wait) in &self.all[no].behind {
                if *wait == Wait::Needs && waits[*behind] > 0 {
                    waits[*behind] -= 1;
                    if waits[*behind] == 0 {
                        ready.push(*behind);
                    }
                }
            }
        }
        let left = self.all.iter().enumerate().filter(|(no, one)| one.is_needed && waits[*no] > 0);
        left.map(|(no, one)| {
            let open = one.needs.iter().copied().find(|other| waits[*other] > 0 && !self.made(no, *other));
            (one.unit.unit.as_str(), open.map_or("", |open| self.all[open].unit.unit.as_str()))
        })
        .next()
    }
}

#[cfg(test)]
mod tests {
    use super::{Listed, Plan};
    use crate::message::Unit;
    use std::collections::BTreeMap;

    fn unit(json: &str) -> Unit {
        serde_json::from_str(json).expect(json)
    }

    fn plan() -> Plan {
        let mut plan = Plan::default();
        let units = vec![unit(r#"{"unit":"a"}"#), unit(r#"{"unit":"b","needs":["a"]}"#)];
        plan.add(None, &units.into(), &BTreeMap::new(), |_| true).expect("the plan takes the two units");
        plan
    }

    #[test]
    fn there_is_no_circle_where_one_unit_needs_the_other() {
        assert_eq!(plan().circle(), None);
    }

    /// The counts that `circle` walks are the ones from the list. Once a unit is decided they no longer say what waits
    /// for what, and the answer would be about another plan than the one that is going to run.
    #[test]
    #[should_panic(expected = "after a unit was decided")]
    fn the_circle_is_not_looked_for_after_a_unit_was_decided() {
        let mut plan = plan();
        assert_eq!(plan.take(false, usize::MAX).len(), 1, "only `a` is ready");
        plan.circle();
    }

    #[test]
    fn a_plan_is_out_of_order_once_a_unit_is_taken_early_or_where_one_makes_others() {
        let mut plan = plan();
        for unit in ["a", "b"] {
            assert_eq!(plan.take(true, 1).len(), 1);
            plan.settle(unit, true).expect(unit);
        }
        assert!(plan.take(true, 1).is_empty() && plan.is_in_order());
        let mut plan = Plan::default();
        let maker = [unit(r#"{"unit":"a","makes":true}"#)];
        plan.add(None, &maker.into(), &BTreeMap::new(), |_| true).expect("it takes the unit");
        assert!(!plan.is_in_order());
        // Each of two units turned out to read from the other, so one is taken before the other has its end.
        let mut plan = Plan::default();
        let reads = [("a", "b"), ("b", "a")].map(|(one, other)| (one.to_owned(), [(other.to_owned(), false)].into()));
        let units = [unit(r#"{"unit":"a"}"#), unit(r#"{"unit":"b"}"#)];
        plan.add(None, &units.into(), &BTreeMap::from(reads), |_| true).expect("it takes the units");
        assert!(plan.take(false, 1).is_empty() && plan.is_in_order());
        assert!(plan.take(true, 1).len() == 1 && !plan.is_in_order());
    }

    #[test]
    fn a_unit_that_was_taken_waits_for_what_it_turns_out_to_read() {
        let mut plan = Plan::default();
        let units = [unit(r#"{"unit":"a"}"#), unit(r#"{"unit":"b"}"#), unit(r#"{"unit":"c","needs":["b"]}"#)];
        plan.add(None, &units.into(), &BTreeMap::new(), |_| true).expect("it takes the units");
        assert_eq!(plan.take(false, usize::MAX).len(), 2, "`a` and `b`");
        let reads = ["a", "b", "nobody"].map(str::to_owned).into();
        assert!(plan.wait_too("b", &reads).expect("b"), "`a` has no end yet");
        assert!(plan.take(false, usize::MAX).is_empty());
        assert_eq!(plan.waiting().collect::<Vec<_>>(), [("b", "a"), ("c", "b")]);
        plan.settle("a", true).expect("a");
        assert_eq!(plan.take(false, usize::MAX)[0].unit, "b");
        assert!(!plan.wait_too("b", &reads).expect("b"), "`a` has its end");
        // One of a circle is taken where nothing else can be, and does not wait again for what it waited for before.
        let mut plan = Plan::default();
        let units = [unit(r#"{"unit":"a"}"#), unit(r#"{"unit":"b","needs":["a"]}"#)];
        plan.add(None, &units.into(), &BTreeMap::new(), |_| true).expect("it takes the units");
        let reads = ["b"].map(str::to_owned).into();
        assert_eq!(plan.take(true, usize::MAX).len(), 1);
        assert!(plan.wait_too("a", &reads).expect("a"));
        assert_eq!(plan.take(true, usize::MAX)[0].unit, "a");
        assert!(!plan.wait_too("a", &reads).expect("a"));
    }

    /// `a` and `b` turned out to read from each other, so both are ready where nothing runs, and `b` is ready a second time
    /// once `a` has its end. Taken one at a time, the second `b` must not look like the end of all: `c` is ready as well.
    /// Where the portion after `a` takes more than one, both of its places are in it, and `b` must come out once.
    #[test]
    fn a_unit_that_is_ready_twice_hides_no_other_one_and_comes_once() {
        for most in [1, 256] {
            let mut plan = Plan::default();
            let units = vec![unit(r#"{"unit":"a"}"#), unit(r#"{"unit":"b"}"#), unit(r#"{"unit":"c","needs":["a"]}"#)];
            let reads =
                [("a", "b"), ("b", "a")].map(|(one, other)| (one.to_owned(), [(other.to_owned(), false)].into()));
            plan.add(None, &units.into(), &BTreeMap::from(reads), |_| true).expect("the plan takes the three units");
            assert_eq!(names(plan.take(true, 1)), ["a"]);
            plan.settle("a", true).expect("a");
            assert_eq!(plan.ready.len(), 3, "`b` does not stand twice beside `c`, so this shows nothing");
            let mut taken = Vec::new();
            loop {
                let ready = names(plan.take(true, most));
                if ready.is_empty() {
                    break;
                }
                taken.extend(ready);
            }
            assert_eq!(taken, ["b", "c"], "{most} at a time");
        }
    }

    fn names(units: Vec<Listed>) -> Vec<String> {
        units.iter().map(|one| one.unit.clone()).collect()
    }

    /// The units in the order in which they are taken one at a time, where each has its end at once.
    fn order(plan: &mut Plan) -> Vec<String> {
        let mut taken = Vec::new();
        while let Some(one) = plan.take(false, 1).pop() {
            plan.settle(&one.unit, true).expect("it is in the plan");
            taken.push(one.unit.clone());
        }
        taken
    }

    /// `changed` does not name `low` as a need, it only turned out to read what that one makes. It waits for it all the same.
    #[test]
    fn what_a_changed_unit_reads_from_comes_before_the_rest() {
        let plan = || {
            let mut plan = Plan::default();
            let units = ["other", "low", "changed"].map(|name| unit(&format!(r#"{{"unit":"{name}"}}"#)));
            let reads = BTreeMap::from([("changed".to_owned(), [("low".to_owned(), false)].into())]);
            plan.add(None, &units.into(), &reads, |_| true).expect("the plan takes the three units");
            plan
        };
        assert_eq!(order(&mut plan()), ["other", "low", "changed"], "the order of the list");
        let mut plan = plan();
        plan.expect(&["changed".to_owned()]);
        assert_eq!(order(&mut plan), ["low", "changed", "other"]);
    }

    /// Whoever needs a unit waits for all that it made too, so these come before the rest like that unit itself.
    #[test]
    fn what_a_unit_made_that_a_changed_one_waits_for_comes_before_the_rest() {
        let mut plan = Plan::default();
        let units =
            [r#"{"unit":"other"}"#, r#"{"unit":"maker","makes":true}"#, r#"{"unit":"changed","needs":["maker"]}"#];
        plan.add(None, &units.map(unit).into(), &BTreeMap::new(), |_| true).expect("the plan takes the three units");
        plan.expect(&["changed".to_owned()]);
        assert_eq!(names(plan.take(false, 1)), ["maker"]);
        let made = [unit(r#"{"unit":"made"}"#)];
        plan.add(Some("maker"), &made.into(), &BTreeMap::new(), |_| false).expect("what it made");
        plan.settle("maker", true).expect("maker");
        assert_eq!(order(&mut plan), ["made", "changed", "other"]);
    }

    fn chains(plan: &Plan, units: &[&str]) -> Vec<usize> {
        units.iter().map(|one| plan.chain(one)).collect()
    }

    /// `side` and `middle` wait for `foot`, and `top` for `middle`: the longest chain behind `foot` has three units. `extra`
    /// waits for `top`, but nobody wants it, so it is in no chain and has none. Where it is wanted, it counts.
    #[test]
    fn a_chain_counts_the_needed_units_that_wait_one_behind_the_other() {
        let units = [
            r#"{"unit":"lone"}"#,
            r#"{"unit":"foot"}"#,
            r#"{"unit":"side","needs":["foot"]}"#,
            r#"{"unit":"middle","needs":["foot"]}"#,
            r#"{"unit":"top","needs":["middle"]}"#,
            r#"{"unit":"extra","needs":["top"]}"#,
        ];
        let names = ["lone", "foot", "side", "middle", "top", "extra"];
        for (is_wanted, want) in [(false, [1, 3, 1, 2, 1, 0]), (true, [1, 4, 1, 3, 2, 1])] {
            let mut plan = Plan::default();
            let wanted = |name: &str| is_wanted || name != "extra";
            plan.add(None, &units.map(unit).into(), &BTreeMap::new(), wanted).expect("the plan takes the units");
            assert_eq!(chains(&plan, &names), want, "`extra` is wanted: {is_wanted}");
        }
    }

    /// `a` and `b` turned out to read from each other, and `c` needs `a`; `x` and `y` need each other, which the run refuses
    /// later. The walks end, and no chain counts a unit twice.
    #[test]
    fn units_that_wait_for_each_other_have_chains_that_count_each_unit_once() {
        let mut plan = Plan::default();
        let reads = [("a", "b"), ("b", "a")].map(|(one, other)| (one.to_owned(), [(other.to_owned(), false)].into()));
        let units = [
            r#"{"unit":"a"}"#,
            r#"{"unit":"b"}"#,
            r#"{"unit":"c","needs":["a"]}"#,
            r#"{"unit":"x","needs":["y"]}"#,
            r#"{"unit":"y","needs":["x"]}"#,
        ];
        plan.add(None, &units.map(unit).into(), &BTreeMap::from(reads), |_| true).expect("the plan takes the units");
        let [a, b, c, x, y] = ["a", "b", "c", "x", "y"].map(|one| plan.chain(one));
        assert!((2..=3).contains(&a) && (1..=3).contains(&b) && c == 1, "{a} {b} {c}");
        assert!((1..=2).contains(&x) && (1..=2).contains(&y), "{x} {y}");
        assert!(plan.circle().is_some());
    }

    /// `maker` lists `made`, which needs `base`, and `above`, which needs `made` and `spare`. `base` was taken, and nobody
    /// waited for it: now a chain of three units stands on it. `spare` was not needed, and is now. `user` needs `maker`, so
    /// it waits for all that `maker` made, and these have at least the chain of `maker`; where `maker` is needed alone,
    /// nobody waits for what it made.
    #[test]
    fn the_chains_grow_where_a_maker_lists_units_that_wait() {
        for (needed_alone, want) in [(false, [2, 4, 3, 2, 3]), (true, [2, 3, 2, 1, 2])] {
            let mut plan = Plan::default();
            let maker = Unit { makes: true, needed_alone, ..unit(r#"{"unit":"maker"}"#) };
            let others =
                [r#"{"unit":"user","needs":["maker"]}"#, r#"{"unit":"base"}"#, r#"{"unit":"spare"}"#].map(unit);
            let units: Vec<Unit> = [maker].into_iter().chain(others).collect();
            plan.add(None, &units.into(), &BTreeMap::new(), |name| name != "spare").expect("the plan takes the units");
            assert_eq!(chains(&plan, &["maker", "base", "spare"]), [2, 1, 0]);
            assert_eq!(names(plan.take(false, usize::MAX)), ["maker", "base"]);
            let made = [r#"{"unit":"made","needs":["base"]}"#, r#"{"unit":"above","needs":["made","spare"]}"#];
            plan.add(Some("maker"), &made.map(unit).into(), &BTreeMap::new(), |_| false).expect("what it made");
            let now = chains(&plan, &["maker", "base", "made", "above", "spare"]);
            assert_eq!(now, want, "`maker` is needed alone: {needed_alone}");
        }
    }

    /// `c` needs `b`, and `b` turned out to read from `a` when it was decided: `a` has the chain of `b` and one more. Once the
    /// run lets `b` go, nobody waits for `a` any more.
    #[test]
    fn a_chain_grows_where_a_unit_turns_out_to_read_from_another_and_shrinks_where_that_one_is_let_go() {
        let mut plan = Plan::default();
        let units = [r#"{"unit":"a"}"#, r#"{"unit":"b"}"#, r#"{"unit":"c","needs":["b"]}"#];
        plan.add(None, &units.map(unit).into(), &BTreeMap::new(), |_| true).expect("the plan takes the units");
        assert_eq!(plan.take(false, usize::MAX).len(), 2, "`a` and `b`");
        assert_eq!(chains(&plan, &["a", "b", "c"]), [1, 2, 1]);
        let changed = plan.chains_changed();
        assert!(plan.wait_too("b", &["a".to_owned()].into()).expect("b"));
        assert_eq!(chains(&plan, &["a", "b", "c"]), [3, 2, 1]);
        assert!(plan.let_go_of("b", "a").expect("b"));
        assert_eq!(chains(&plan, &["a", "b", "c"]), [1, 2, 1]);
        assert_eq!(plan.chains_changed(), changed + 2, "the queue is told each time");
    }
}
