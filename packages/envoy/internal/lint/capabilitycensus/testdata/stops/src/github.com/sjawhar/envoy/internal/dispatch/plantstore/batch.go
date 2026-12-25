package plantstore

// statement is a queued statement of a batch, whose callback Results.Close runs: the field that
// Census.BatchCallbacks names.
type statement struct {
	fn func(*Results) error
}

// Batch queues statements, as a batch under a cut does.
type Batch struct {
	queued []*statement
}

// Queued is one statement of a batch.
type Queued struct {
	st *statement
}

// Queue queues a statement with no callback.
func (b *Batch) Queue() Queued {
	st := &statement{}
	b.queued = append(b.queued, st)
	return Queued{st: st}
}

// Run gives the statement read as its callback.
func (q Queued) Run(read func() error) {
	q.st.fn = func(*Results) error { return read() }
}

// Results holds a sent batch's statements, each copied with its callback.
type Results struct {
	statements []statement
}

// Send sends b.
func Send(b *Batch) *Results {
	sent := &Results{}
	for _, each := range b.queued {
		sent.statements = append(sent.statements, statement{fn: each.fn})
	}
	return sent
}

// Close runs the callback of each statement that has one.
func (r *Results) Close() error {
	for _, each := range r.statements {
		if each.fn != nil {
			if err := each.fn(r); err != nil {
				return err
			}
		}
	}
	return nil
}

// Ledger holds the steps each Queue call gives it, which Commit runs: a field a parameter stores.
type Ledger struct {
	queue []func() error
}

// Queue queues step.
func (l *Ledger) Queue(step func() error) { l.queue = append(l.queue, step) }

// Commit runs each queued step.
func (l *Ledger) Commit() error {
	for _, step := range l.queue {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// Lock runs the check NewStore stored at construction, sends a batch of its own statement, which
// has no callback, and commits a ledger of its own with no step: the check runs beneath it, and no
// callback another batch queued, and no step another ledger queued.
func (s *Store) Lock(name string) error {
	if err := lockCheck.check(name); err != nil {
		return err
	}
	var b Batch
	b.Queue()
	if err := Send(&b).Close(); err != nil {
		return err
	}
	var l Ledger
	return l.Commit()
}

// Mark sends a batch whose one callback refuses a foreign name.
func (s *Store) Mark(name string) error {
	var b Batch
	b.Queue().Run(func() error { return foreign(name) })
	return Send(&b).Close()
}

// Note commits a ledger of its own whose one step refuses a locked name.
func (s *Store) Note(name string) error {
	var l Ledger
	l.Queue(func() error { return locked(s.locked, name) })
	return l.Commit()
}

// checker holds the check Lock runs.
type checker struct {
	check func(name string) error
}

var lockCheck checker

// NewStore stores check, which Lock runs, from its parameter: a store at construction, which only
// api's newServer makes and no route walks.
func NewStore(check func(name string) error) *Store {
	lockCheck.check = check
	return &Store{}
}

// LockedName refuses the name "locked": the check newServer stores.
func LockedName(name string) error {
	if name == "locked" {
		return &LockedError{Holder: name}
	}
	return nil
}
