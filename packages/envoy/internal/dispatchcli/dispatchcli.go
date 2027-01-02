// Package dispatchcli is the frame of the Go dispatch program. It builds the clikit program, runs
// each leaf with one Exec, and holds the settings chain, the credentials, the session identity, the
// bounded file reader and the local state under XDG. Each group of leaves is a package of its own
// under dispatchcli with one AddGroup function, and cmd/dispatch lists each group on one line.
package dispatchcli

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/spf13/cobra"
)

// Run is the body of one leaf. The frame calls it after argument parsing ends, with the Exec of
// the call. It returns nil, a *clikit.CommandError or a *dispatchclient.Error.
type Run func(ctx context.Context, x Exec, args []string) error

// Command is what one leaf registers beside its Cobra command. Tool names the declaration in
// dispatchwire/tools that gives the leaf's steps, guards and right, and the frame copies them into
// Declaration. A leaf outside the declarations, such as help, completion, route check or auth login,
// leaves Tool empty and sets Declaration.Right itself. A built-in leaf with no Tool that sends
// requests, such as a launcher leaf, declares them in Steps, and the frame treats them as the steps
// of a declaration: Step resolves its names there, the route check reads each step's Route, and help
// lists each step with its Route and Final. Guards holds the check of each guard that the
// declaration names, by the name of the step it guards. The frame gives each leaf with a Tool the
// flag --dry-run: in a dry run Step sends nothing and refuses, except a read step of a leaf whose
// DryRunReads is true, so the leaf prints its parsed input and returns.
type Command struct {
	Tool        string
	Steps       []tools.Step
	Declaration clikit.Declaration
	Run         Run
	Guards      map[string]Guard
	DryRunReads bool
}

// Guard is the client check of one declared guard. The frame runs it before its step, only when
// the command made the step's key; an error stops the call before the step is sent.
type Guard func(ctx context.Context, x Exec, in StepInput) error

// AddGroup registers one group of leaves. cmd/dispatch passes one AddGroup for each group, one
// line each, so a new command changes only its own files and that one line.
type AddGroup func(Registrar)

// Registrar is the frame as a group sees it while the program is built. Add registers cmd under
// parent and declares it. Group returns the group command of that name under the root, made once.
// Migrate appends the group's rows to the program's migration table, so a group's one line in the
// registration list carries its rows too. Program, Root and Frame serve the launcher group, which
// registers its leaves itself.
type Registrar interface {
	Add(parent, cmd *cobra.Command, c Command)
	Group(name, short string) *cobra.Command
	Migrate(rows ...clikit.MigrationRow)
	Program() *clikit.Program
	Root() *cobra.Command
	Frame() Frame
}

// Source says where the session of a call comes from.
type Source string

const (
	// Launcher is the session that ENVOY_LAUNCHER_SOCKET names, for a managed worker.
	Launcher Source = "launcher"
	// Terminal is the session that today's discovery finds: the host, its identity order and the
	// registered Codex thread.
	Terminal Source = "terminal"
	// NoSession means that the call acts for no session, as a timer, cron job or CI job does.
	NoSession Source = "none"
)

// Identity is the session that a call acts for (spec R7 and R24). A name selects a record and
// grants no permission. Session is empty when Source is NoSession. Host is the host program whose
// variable names the session, omp, claude or codex, and is empty for a hostless call.
type Identity struct {
	Session string
	Source  Source
	Title   string
	Host    string
}

// StepInput fills the request of one declared step: the route's {name} parameters, the query keys
// and the body. A Multipart value or pointer sends multipart/form-data. A dispatchwire value
// sends JSON. Use nil for a request without a body.
type StepInput struct {
	Path  map[string]string
	Query url.Values
	Body  any
}

// Multipart is a body sent as multipart/form-data, fields first and then files, each in the order
// given. A file's bytes come from Exec.ReadFile, so the bounds of spec R21 apply to them.
type Multipart = dispatchclient.Multipart

// FormField is one text part of a Multipart body.
type FormField = dispatchclient.FormField

// FormFile is one file part of a Multipart body: the form field, the file name and the media type
// of the part.
type FormFile = dispatchclient.FormFile

// Exec is what a leaf's Run uses for one call. Session reads the identity once, before the first
// request; a launcher identity that differs from the terminal's is refused after that one read and
// before any operation request, naming both. Outside a managed worker, a call runs hostless only
// when no host is found: search, read, api, auth view and each leaf with no Tool with any session
// or none, and artifact upload and artifact edit as the session that DISPATCH_SESSION_ID names.
// Each other leaf needs a known host and that host's session variable. A managed worker runs
// hostless when no host with a plugin is found, and its dry run reads no launcher. Each such
// refusal exits 2 before any request, in a dry run too: when a leaf with a Tool ends without
// an error of its own, the frame reads the identity if the leaf did not, and a refusal then
// replaces the leaf's output. A leaf's own refusal of its input comes before it. Step sends
// the step of the leaf's declaration named name: it checks the route, fixes the write mode at the
// first write, makes the step's key, runs its guards when the command made the
// key, sends through the client, decodes a success into answer and records the step in order; a name
// that the declaration lacks is a programming error. Raw sends the caller's bytes for dispatch api.
// OpenAPI reads the document doc fresh, with no credential and no kept copy, for route check; served
// is false when the server answers 404. Origin is where the call runs: the machine, the directory and
// the tmux pane. CwdRepo is the GitHub repository, owner/name, of the directory's jj or git remote,
// and found is false when it has none; each local program runs under one time bound. ReadFile reads
// a -file value or - for stdin and refuses with exit 2, naming flag and limit, a read past limit.
// ReadText reads the value of a free-text flag or its -file twin with the 1,048,576-byte limit,
// refuses a stdin path in the inline value, a NUL and invalid UTF-8. Written emits a completed
// write's text before follow-up reads. Print writes the remaining success through clikit's output.
// Warn writes one line on stderr beside a success. Link is the address of path at
// the Dispatch that people open: the public address when the settings give one, else the address
// the call goes to. DryRun is true when the caller gave --dry-run. Subscriptions reads the topics of
// the session's listener interest; known is false when the read failed, and a listener that knows
// no interest gives none.
type Exec interface {
	Command() *cobra.Command
	Session(ctx context.Context) (Identity, error)
	Step(ctx context.Context, name string, in StepInput, answer any) (dispatchclient.Answer, error)
	Raw(ctx context.Context, method, path string, header http.Header, body []byte) (dispatchclient.Answer, error)
	OpenAPI(ctx context.Context, doc tools.Document) (body []byte, served bool, err error)
	Origin(ctx context.Context) (Origin, error)
	CwdRepo(ctx context.Context) (repo string, found bool)
	Subscriptions(ctx context.Context) (topics []string, known bool)
	DryRun() bool
	ReadFile(flag, path string, limit int64) ([]byte, error)
	ReadText(flag, inline, file string) (string, error)
	Written(line string)
	Print(kind clikit.Kind, body []byte, text string) error
	Warn(line string)
	Link(path string) string
	State() State
	Clock() dispatchclient.Clock
	Getenv(name string) string
}

// Origin is where a call runs, as today's command reports it: the host program, the machine, the
// working directory, the tmux session target and pane, and the host's session id and title. Each
// field but Cwd is empty when it is not known.
type Origin struct {
	Host         string
	Machine      string
	Cwd          string
	Tmux         string
	Pane         string
	SessionID    string
	SessionTitle string
}

// ExitCode is what a Run returns after Print when its result leaves a status other than 0, such as
// 3 for a check that found something: the frame exits with that status and writes nothing on
// stderr. The leaf declares the code in clikit.Declaration.ExitCodes.
type ExitCode int

func (e ExitCode) Error() string { return "exit status " + strconv.Itoa(int(e)) }

// State is dispatch's local state, in $DISPATCH_STATE_DIR, else $XDG_STATE_HOME/dispatch: one
// writer under one file lock. HeldRights reads the held-rights file that auth login and auth view
// write, with no request; known is false when the file does not exist. SaveRights writes it under
// the lock.
type State interface {
	HeldRights() (rights []clikit.Right, known bool)
	SaveRights(rights []clikit.Right) error
}

// Frame is what the launcher and daemon leaves use: a one-exchange Doer with the worker's login
// for a named session and the caller's own login for an empty one, the Dispatch address, the session
// that detection finds, the bounded file reader, the route check of the public or internal document,
// the clock, the environment and the User-Agent of a command path.
type Frame interface {
	DispatchDoer(session string) dispatchclient.Doer
	DispatchURL() string
	DetectedSession(ctx context.Context) (string, error)
	ReadFile(path string, limit int64) ([]byte, error)
	CheckOperation(ctx context.Context, session, method, pathTemplate string, queryKeys ...string) error
	Clock() dispatchclient.Clock
	Getenv(name string) string
	UserAgent(commandPath string) string
}
