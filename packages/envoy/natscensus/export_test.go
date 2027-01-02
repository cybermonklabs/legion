package natscensus

// Seam is where a test acts between the requests of a server's pass, sees a pass start again, and says
// at the end of Options.Wait whether the census listens for another. Owed gets the name of the server
// that was asked, empty where every server was, the subject, and the number of answers so far. The
// census asks for the accounts of one server at the same time, so it calls Owed from several
// goroutines at once.
// BeforeEveryAccount and BeforeLastList are ReadAccounts's: between its three requests.
type Seam = seam

// MonitorAnswerBound is how long an answer of the monitoring port may be.
const MonitorAnswerBound = monitorAnswerBound

// StoresAnswerBound is how long an answer with all stores and readers of a server may be.
const StoresAnswerBound = storesAnswerBound

// WithSeam is o with s as its seam. It keeps o's Owed where s sets none.
func WithSeam(o Options, s Seam) Options {
	if s.Owed == nil {
		s.Owed = o.seam.Owed
	}
	o.seam = s
	return o
}
