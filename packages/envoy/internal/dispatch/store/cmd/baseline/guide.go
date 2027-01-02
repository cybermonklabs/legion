package main

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"text/template"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const recordedQuery = "COPY (SELECT version, name, checksum, applied_checksum FROM schema_migrations ORDER BY version) TO STDOUT"

const (
	notPrivate  = "so do not name a private server, a login or a private storage bucket (the releases and the commits of this repository are public)"
	newBranch   = `git switch --create "next-baseline-$(date -u +%Y%m%d%H%M%S)"`
	needsBranch = `The checkout is not on a branch for the pull request, and the steps use the name of that branch. If you made the branch before, go to it with git switch. If not, make it now:
     ` + newBranch
	measuredDir    = "packages/envoy/internal/dispatch/store/cmd/coldmigration"
	workflowPath   = measuredDir + "/calibration.workflow.yaml"
	storeBuildPath = "packages/envoy/internal/dispatch/store/BUILD.bazel"
	entriesPath    = "packages/envoy/.changes/unreleased"
	commandDir     = "packages/envoy/internal/dispatch/store/cmd/baseline"
	serverDir      = `"${TMPDIR:-/tmp}/next-baseline-server"`
	rowsDir        = `"${TMPDIR:-/tmp}/next-baseline-rows"`
	readsFile      = `"${TMPDIR:-/tmp}/next-baseline-rows/reads.txt"`
	newerBaseline  = "starts from a newer baseline"
	entryOf        = "the changelog entry of "
	testAndRerun   = `If you changed a list, test that change. These tests need no server, and CI runs the others:
     go -C packages/envoy test -tags testhooks -run '^(TestEachDeclaredStatementStandsInItsFileAndTheCutNeedsIt|TestTheCutTakesOnlyTheKindsOfStatementThatFilesHold|TestAColumnTakesTheKindThatCoversEveryOtherKindItsSourcesCall)$' ./internal/dispatch/store/cmd/baseline
The first of them is in ` + commandDir + `/rights_test.go. You do not have to commit that change now. Step 1 of the list that follows the cut commits it together with the new baseline. Then run this command again.
If main needs a new migration, do not change the older file, and give the new one a pull request of its own, without a change of a list. Wait until it is on main. If the text above asks for a deploy of it, wait also until each deployed database ran it, and write the file that --recorded takes again for each of them. Then run this command again.`
	needsRepo            = "--repo" + holdsLogin + ". Give the checkout to make the cut in."
	needsRecords         = "--calibration" + holdsLogin + ". Give the directory that holds the three records. With --calibrate in its place, this command says how to make them."
	goesOnWithoutTheRest = `
   If the checkout holds a cut that an earlier session started, do only this step. Then run this command again.
   The cut then goes on, and it does not need the rest of this list.`
)

var machinePaths = []string{workflowPath, "bazel/postgres/BUILD.bazel", "bazel/postgres/defs.bzl", "bazel/postgres/extensions.bzl", "bazel/postgres/pg_server.sh"}

func needsOrigin(byHand string) string {
	return `origin did not answer the fetch of main, and each run starts from the tip of main. Run the fetch by hand, and correct what it reports:
     GIT_TERMINAL_PROMPT=0 ` + byHand
}

const correctConflicts = "   If git names a conflict, correct each file that it names, and give it to git add before the next run."

func needsNewestBaseline(main *trunk) string {
	return fmt.Sprintf(`The checkout does not hold the newest baseline of main, %s. A calibration is of the newest baseline, so it needs new records after the merge.
   Merge main:
     git merge %s
%s`, main.newest.Name, main.commit, correctConflicts)
}

func needsWholeSet(cause error) string {
	return fmt.Sprintf(`A calibration measures the migrations of the checkout, and it cannot measure these: %v
   Correct the files that these lines name, in this checkout.`, cause)
}

type startOver struct {
	files       []string
	cuts        []string
	why         string
	correctable bool
	edits       editsToCarry
}

var newCheckoutText = steps(`
{{- if .cuts}}This run cannot go on with the cut {{range $i, $cut := .cuts}}{{if $i}} or {{end}}{{$cut}}{{end}}: {{.why}}.
{{- else}}A cut starts from the migrations of main, and this branch has others.
{{- end}}
   The branch added, changed or deleted {{if .correctable}}these files, and only they keep the cut from going on{{else}}these files{{end}}:
{{- range .files}}
     {{$.migrations}}/{{.}}
{{- end}}
{{- if .more}}
     and {{.more}} more
{{- end}}
{{- if .correctable}}
   Correct each of them. A file that main holds needs the text of main. A file that the branch adds needs a number of its own, and it must load. Then run this command again in this checkout, and it goes on with the cut.
   If you cannot correct them, start again as the next lines say.
{{- end}}
{{- if .cuts}}
   Before you start again, close the pull request that holds the cut, if one is open.
{{- if .newer}} The newer baseline of main is {{.newest}}. It can make a new cut unnecessary. A cut is necessary if coldmigration_test fails at the tip of main.
{{- end}}
{{- end}}
   Start again in a new checkout at the tip of main. Run these lines from the root of this checkout, in one shell. They do not change a file of this checkout{{if .carries}}, and they take the edits of this branch to these files with them:
{{- range .changed}}
     {{.}}
{{- end}}
{{- range .untracked}}
     {{.}}
{{- end}}
   If git names a conflict in one of them, correct that file in the new checkout. The lines{{end}}:
     branch="next-baseline-$(date -u +%Y%m%d%H%M%S)" &&
       old=$(git rev-parse --show-toplevel) &&
       new="$old-$branch" &&
       git worktree add --no-track -b "$branch" "$new" {{.main}} &&
{{- range .copied}}
       mkdir -p "$(dirname "$new"/{{.}})" && cp {{.}} "$new"/{{.}} && git -C "$new" add {{.}} &&
{{- end}}
       cd "$new"
{{- if .changed}} &&
       git -C "$old" diff --binary {{.base}} --{{range .applied}} {{.}}{{end}} | git apply --3way
{{- end}}`)

func needsNewCheckout(over startOver, main *trunk) string {
	const most = 10
	shown := over.files[:min(len(over.files), most)]
	return printed(newCheckoutText, map[string]any{
		"files":       shown,
		"more":        len(over.files) - len(shown),
		"cuts":        over.cuts,
		"why":         over.why,
		"correctable": over.correctable,
		"migrations":  migrationsPath,
		"newest":      main.newest.Name,
		"newer":       main.newest.Name > slices.Max(append(over.cuts, "")),
		"main":        main.commit,
		"base":        main.base,
		"carries":     len(over.edits.changed)+len(over.edits.untracked) > 0,
		"changed":     over.edits.changed,
		"untracked":   over.edits.untracked,
		"applied":     quoted(over.edits.changed...),
		"copied":      quoted(over.edits.untracked...),
	})
}

func quoted(paths ...string) []string {
	var words []string
	for _, path := range paths {
		words = append(words, "'"+strings.ReplaceAll(path, "'", `'\''`)+"'")
	}
	return words
}

func needsLowerBaseline(own string, main *trunk) string {
	return fmt.Sprintf(`Main got the baseline %s, and its number is lower than that of this cut, %s. The cut can go on only from a checkout that holds both.
   Merge main:
     git merge %s
   If git names a conflict in %s or in %s, leave that file as it is. The next run says what to do with it.
   If git names a conflict in another file, correct that file and give it to git add before the next run.`, main.newest.Name, own, main.commit, pinsPath, calibration.Path)
}

func needsWhole(main *trunk) string {
	return fmt.Sprintf(`A %[1]s is not complete in this checkout. Until it is, git starts no branch and no merge.
   If git status names a conflict in a file, correct that file and give it to git add. Then complete the %[1]s:
     git -c core.editor=true %[1]s --continue`, main.unfinished)
}

func needsCommit(cut pgmigrate.Migration, done progress) string {
	values := commitOf(cut, done)
	values["also"] = " " + calibration.Path
	return printed(steps(commitTheCut), values)
}

func commitOf(cut pgmigrate.Migration, done progress) map[string]any {
	return map[string]any{
		"baselineCommitted": done.baseline,
		"name":              cut.Name,
		"files":             len(cut.Baseline.Covers),
		"migrations":        migrationsPath,
		"directory":         commandDir,
		"reads":             readsFile,
		"also":              "",
	}
}

func because(problem string) string {
	if problem == "" {
		return ""
	}
	return "   " + problem + ".\n"
}

func needsMergeOfMain(behind []string, main *trunk) string {
	return fmt.Sprintf(`The checkout does not hold the migrations of main. The number of absent or different files is %d. The first is %s.
   A new branch at the tip of main holds them. In a branch for this cut, merge main:
     git merge %s
%s`, len(behind), behind[0], main.commit, correctConflicts)
}

func needsPrograms(problems []string) string {
	return fmt.Sprintf(`The replays and the proof use the client programs of PostgreSQL 18, pg_dump, pg_restore and psql.
   %s.
   Install them. If they are in a directory that is not on PATH, or that comes later on PATH, put it first:
     export PATH="/usr/lib/postgresql/18/bin:$PATH"`, strings.Join(problems, ".\n   "))
}

func needsServer(problem string) string {
	return fmt.Sprintf(`%s <URL>: a PostgreSQL 18 server with no data to keep.
%s   The command makes databases, extensions and roles there. It replays the migrations in the databases. So the login must be a superuser.
   On a machine with Docker, start a server. The script prints the URL after DATABASE_URL=:
     packages/envoy/scripts/dev-postgres.sh
   In a Legion pod, the login of the pod's test server is not a superuser. Start another server:
     server=%[3]s
     mkdir -p "$server"
     [ -e "$server/data/PG_VERSION" ] || /usr/lib/postgresql/18/bin/initdb --pgdata "$server/data" --username postgres --auth trust --encoding UTF8 --locale en_US.utf8
     /usr/lib/postgresql/18/bin/pg_ctl --pgdata "$server/data" --log "$server/log" --wait --options "-c listen_addresses=127.0.0.1 -c port=55432 -c unix_socket_directories=$server -c shared_preload_libraries=pg_textsearch -c autovacuum=off" start
   Then give its URL:
     %[1]s "postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable"
   After the cut, the command prints how to stop each of these servers.`, urlFlag, because(problem), serverDir)
}

func needsRecorded(problem string) string {
	return fmt.Sprintf(`--recorded <name>=<file>: what each deployed Dispatch database ran.
%s   Run this query on each database that a running Dispatch server uses. The query only reads.
     %s
   The guide of your deployment gives the list of its databases and the way to read them.
   Keep the files outside the checkout:
     rows=%[3]s
     mkdir -p "$rows"
   To run the query with psql, run this line for each database, with a file of its own. In place of <URL>, put the URL of a login that can read:
     psql "<URL>" --no-psqlrc -c "%[2]s" > "$rows/production.tsv"
   Give each file with a name that you choose:
     --recorded production="$rows/production.tsv" --recorded staging="$rows/staging.tsv"
   Name each database. The command cannot find one that you do not name, and that one can lack a file that the baseline covers.
   In "$rows/reads.txt", write how you found each database and when you read it, with the names that you chose. If a failed coldmigration_test started this cut, also write its count of blocks. The commit of the cut takes this text. It is public, `+notPrivate+`.`, because(problem), recordedQuery, rowsDir)
}

func (c *nextCut) needs(main *trunk, needs []string) int {
	about, when, tip := "", ", after step 1", "--no-track "+mainRef
	if main != nil {
		when, tip = "", main.commit
		about = fmt.Sprintf(`
The newest baseline of main is %s. It covers %d files. This list begins a new cut.
If you came to finish the cut that made this baseline, that cut is on main, and nothing is left to do.
If an earlier session started another cut, go to the branch that holds it. Then run this command again. These lines list the branches with the name of a cut:
     git ls-remote origin 'refs/heads/next-baseline-*'
     git branch --list 'next-baseline-*'
`, main.newest.Name, len(main.newest.Baseline.Covers))
	}
	if main == nil || main.unfinished == "" {
		about += fmt.Sprintf(`
A cut has a branch and a pull request of its own. If the checkout is not on a branch for this cut, start one at the tip of main%s:
     %s %s
`, when, newBranch, tip)
	}
	c.printNeeds(about, needs)
	_, _ = fmt.Fprintf(c.stderr, `
Then run this command from the root of the checkout, with one --recorded for each database:
     %[1]s %[2]s <URL> --recorded <name>=<file>
In a Legion pod, a cut takes 5 to 12 minutes.

To calibrate the newest baseline again, without a new cut:
     %[1]s --calibrate
`, calibration.CutCommand, urlFlag)
	return exitNoAnswer
}

func (c *nextCut) needsOnly(again string, needs ...string) int {
	c.printNeeds("", needs)
	_, _ = fmt.Fprintf(c.stderr, "\nThen run this command again:\n     %s\n", again)
	return exitNoAnswer
}

func (c *nextCut) startAgain(ctx context.Context, main *trunk, over startOver) int {
	edits, err := main.editsIn(ctx, c.repo, len(over.cuts) > 0)
	if err != nil {
		return c.refuse(err)
	}
	over.edits = edits
	needs, again := []string{needsNewCheckout(over, main)}, calibration.CutCommand
	if len(over.cuts) == 0 {
		_, inputs := c.inputs(ctx, main.set)
		needs, again = append(needs, inputs...), again+" "+urlFlag+" <URL> --recorded <name>=<file>"
	}
	c.printNeeds("", needs)
	_, _ = fmt.Fprintf(c.stderr, "\nIn the new checkout, run this command:\n     %s\n", again)
	return exitNoAnswer
}

func (c *nextCut) command() string {
	command := calibration.CutCommand
	if !c.rowsAgain {
		return command
	}
	if len(c.recorded) == 0 {
		return command + " --recorded <name>=<file>"
	}
	for _, rows := range quoted(c.recorded...) {
		command += " --recorded " + rows
	}
	return command
}

func (c *nextCut) sameRun() string {
	switch {
	case c.calibration != "":
		return c.command() + " --calibration " + quoted(c.calibration)[0]
	case c.calibrate:
		return c.command() + " --calibrate"
	}
	return c.command()
}

func (c *nextCut) printNeeds(about string, needs []string) {
	_, _ = fmt.Fprintf(c.stderr, "cut: this run needs more, and it changed no file.\n%s", about)
	for i, need := range needs {
		_, _ = fmt.Fprintf(c.stderr, "\n%d. %s\n", i+1, need)
	}
}

func steps(text string) *template.Template {
	return template.Must(template.New("steps").Option("missingkey=error").Parse(text))
}

func printed(t *template.Template, values map[string]any) string {
	var text strings.Builder
	if err := t.Execute(&text, values); err != nil {
		panic(err)
	}
	return text.String()
}

func failedProof(baseline string, commits []string) string {
	return fmt.Sprintf(`
cut: the proof of the new baseline FAILED, and no file of the checkout changed.
Each line above that holds "FAILED" names a difference. For each of them, the first of these that fits decides:
  - The line holds "assertion", or "rows" with a time or another value that changes with each run. Do not use the list guards: the baseline holds the row already, and a guard would insert it again. Read the statements that write the column. If they change the value of a clock before they store it, do what the lines on a changed clock below say. If they store its plain value, the list kinds in `+choicesPath+` is wrong: it does not hold the function that they call, or it gives the column a kind of another value. Correct that list.
  - The line says "does not exist". The baseline repeats a REVOKE on an object that is gone under that name. Do not use the list guards, which repeats it too. Add the file and the start of the REVOKE to the list dumpedBlocks in `+choicesPath+`. `+alsoInTheTest+notAskedFor+` Then read what the later migrations did with each object that the REVOKE names. `+losesRevoke+` `+repeatsRevoke+`
  - The line tells you to add a statement to retired. That entry ends the only check that shows the loss of the statement, so first read what the migrations after the older baseline did with each object that the statement names. Some of them have a lower number than that baseline, because they merged while it was made. `+leftObject+` If each object is gone, add the whole statement to retired, as that line prints it. Do the same if the baseline that failed holds the statement for each object that is left, with the name and the argument types that it has now. If an object is left without it, and the statement is a REVOKE: `+repeatsRevoke+` Add the whole statement to retired too. If it is another statement, use the last line of this list. No test reads the list retired, and a proof that passes does not show that the entry is right.
  - The line starts with "prove: the upgrade". A migration after the cut gives a new database another result than a deployed one. Correct that migration on main first.
  - Each other line: the new baseline lacks the work of a statement that it covers. Add the start of the statement to the list guards in `+choicesPath+`. No other statement of its file may begin in the same way. `+alsoInTheTest+notAskedFor+` A line about a right names only a role and an object. Find the file of the statement with the name of the object, and the lines that follow this list. If more than one file holds the name, take the file whose statement gives or takes away the right that the line names.

The lines on a changed clock:
`+ofAChangedClock+`
`+linesThatFind(commits)+`
`+testAndRerun+`
The baseline that failed is %s
`, baseline)
}

func undoOf(name, base string, entries []string) string {
	file, entry, which := migrationsPath+"/"+name, "", ""
	switch {
	case len(entries) == 0:
		entry = " $(git log --format= --name-only --diff-filter=A --grep '" + entryOf + name + "' " + base + "..HEAD -- " + entriesPath + ")"
	case len(entries) == 1:
		entry = " " + quoted(entries[0])[0]
	case len(entries) > 1:
		which = "\n   More than one changelog entry of the branch tells of a new baseline. Delete the one of this cut too, and commit that: " + strings.Join(entries, ", ") + "."
	}
	return fmt.Sprintf(`   These lines delete the new baseline. If you want to read it later to find a cause, first commit it or copy it to another place.%[6]s
     git rm --quiet --force --ignore-unmatch %[1]s%[7]s
     rm -f %[1]s
     git checkout %[2]s -- %[3]s %[4]s
   If a commit holds the cut, commit the undo too:
     git commit -m "chore(dispatch): undo the cut of %[5]s" -- %[1]s%[7]s %[3]s %[4]s
   If the branch is on origin, push the undo. Then keep the draft pull request for the next cut, or close it:
     git push origin HEAD`, file, base, pinsPath, calibration.Path, name, which, entry)
}

var mergeText = steps(`
A merge is not complete in this checkout. Complete it first. If git status names a conflict in a file that the next lines do not name, correct that file and give it to git add.
{{- if .conflict}}
   This branch holds the calibration of the cut. Keep it:
     git checkout --ours -- {{.record}} &&
       git add {{.record}}
{{- end}}
   Commit the merge with the pins of the baselines:
     git add {{.pins}} &&
       git commit --no-edit
Then run this command again:
     {{.again}}
`)

func mergeSteps(conflict bool, again string) string {
	return printed(mergeText, map[string]any{"conflict": conflict, "record": calibration.Path, "pins": pinsPath, "again": again})
}

const commitTheCut = `{{if .baselineCommitted}}Commit the pins of the baselines, and each other file that you changed for this cut:
     git add {{.directory}}{{.also}}
     git commit -m "chore(dispatch): the pins and the command of {{.name}}" -- {{.directory}}{{.also}}
{{- else}}Commit the new files, and each other file that you changed for this cut. The message takes the text that you wrote about the reads. If its file is absent, write it first: how you found each deployed database, when you read it, and each line of the cut with the words "for the reviewer of a cut", if it printed one. The commit is public, ` + notPrivate + `:
     git add {{.migrations}}/{{.name}} {{.directory}}{{.also}}
     reads=$(cat {{.reads}}) &&
       git commit -m "feat(dispatch): an empty database starts from a baseline of {{.files}} migrations" -m "$reads" -- {{.migrations}}/{{.name}} {{.directory}}{{.also}}
{{- end}}`

const changedStatements = `   After the source commit, main changed a statement in these files, and the new baseline covers them:
{{- range .statements}}
     {{.}}
{{- end}}
   The new baseline holds the result of the older text. Read the change of each file:
     git diff {{.from}} {{.tip}} -- <file>
   No proof sees this difference. A database that ran the file before the change has the older result, and one that ran it after the change has the newer result. Decide if a new database can have the older one:
     - It can, if the two texts give the same schema and the same rows, or if a later migration makes the difference good. Then the file needs no work.
     - If it cannot, undo this cut. Make a new cut after a deploy that holds the changed file.`

var calibrationText = steps(`
The baseline {{.name}} needs a calibration. A cold migration applies all migrations to an empty database. Three CI jobs measure its time. The result gives the new bound.
{{- if .goesOn}}
Until the checkout holds the calibration, coldmigration_test and store_calibration_test fail.
{{- if .statements}}

Do this before the calibration, because it can end this cut:
` + changedStatements + `
{{- end}}
{{end}}
Do these steps from the root of the checkout. Run the lines of one step in one shell.
{{- if and .goesOn (not .onBranch)}}
` + needsBranch + `
{{- end}}

{{if not .goesOn}}1. Commit the change that needs the calibration, if it is not in a commit.
{{- else if and .baselineCommitted .commandCommitted}}1. This step is done. A commit holds the new files.
{{- else}}1. ` + commitTheCut + `
{{- end}}
{{- if .goesOn}}

{{if .rowsAgain}}After the commit of step 1, nothing uses the PostgreSQL server. But the later runs of this command read the files of the rows, because main moved a migration. So keep those files until the cut is on main. In a Legion pod, see which of them are still there:
{{- else}}After the commit of step 1, nothing uses the PostgreSQL server or the files of the rows. In a Legion pod, see which of them are still there:
{{- end}}
     ls -d "${TMPDIR:-/tmp}"/next-baseline-*
   If the answer names the server, stop it and remove it:
     /usr/lib/postgresql/18/bin/pg_ctl --pgdata {{.server}}/data stop
     rm -r {{.server}}
{{- if not .rowsAgain}}
   If the answer names the rows, remove them:
     rm -r {{.rows}}
{{- end}}
   On a machine with Docker, remove the container dispatch-pg and its data if you made it only for this cut:
     docker rm --force --volumes dispatch-pg
{{- end}}

2. Push a scratch branch that holds the workflow of the calibration. Its name holds the commit that the run measures: the newest one of the checkout. First see if an earlier session pushed it:
     git ls-remote origin refs/heads/{{.scratch}}
   If the answer holds a line, this step is done. Go to step 3.
   If the answer is empty, push the branch. The push starts the three jobs. It also prints a link that opens a pull request. Do not use the link, because the scratch branch never merges:
{{- if .back}}
   The jobs run each file that the baseline covers, and the checkout does not hold all of them. So the lines with "checkout" put these files on the scratch branch, from older commits. The last one of them keeps each file that the checkout holds as it is.
{{- end}}
     scratch=$(mktemp -d) &&
       git worktree add --detach "$scratch" HEAD &&
{{- range .back}}
       git -C "$scratch" checkout {{.}} -- {{$.migrations}} &&
{{- end}}
       cp {{.workflow}} "$scratch/.github/workflows/cold-migration-calibration.yaml" &&
       git -C "$scratch" add .github/workflows/cold-migration-calibration.yaml &&
       git -C "$scratch" commit -m "ci: calibrate $(git rev-parse --short=12 HEAD) with {{.name}}" &&
       git -C "$scratch" push --force origin HEAD:refs/heads/{{.scratch}} &&
       git worktree remove --force "$scratch"

3. Read the state and the conclusion of the run:
     gh run list --branch {{.scratch}}
   The three jobs take 7 to 12 minutes. If the answer is empty, the run did not start yet. If the run is not "completed", it continues. In both cases, read it again later. If the checkout got a commit after step 2, the answer stays empty: do step 2 again. You can also stop here. This command prints these steps again:
     {{.again}}
   When the run is "completed" with the conclusion "success", go to step 4.
   When it is "completed" with another conclusion, a job made no record. Find the cause:
     gh run view --log-failed "$(gh run list --branch {{.scratch}} --limit 1 --json databaseId --jq '.[0].databaseId')"
   If the cause is in the checkout and no commit corrects it yet, first delete the scratch branch, because the name of the next one holds another commit:
     git push origin --delete {{.scratch}}
   Then correct the cause and commit the correction. In each case, run the lines of step 2 that push the branch.

4. Get the three records of the run and give them to this command. The last two lines delete the records and the scratch branch:
     records=$(mktemp -d)
     gh run download --dir "$records" "$(gh run list --branch {{.scratch}} --limit 1 --json databaseId --jq '.[0].databaseId')" &&
       {{.command}} --calibration "$records" &&
       rm -r "$records" &&
       git push origin --delete {{.scratch}}
   Each new commit gives the scratch branch a new name. If this answer names older ones of your work, delete them too:
     git ls-remote origin {{.scratches}}
{{- if .goesOn}}

To undo this cut:
{{.undo}}
{{- end}}
`)

func (c *nextCut) calibrationSteps(ctx context.Context, main *trunk, set []pgmigrate.Migration, done progress, covered changesInCovered) (string, error) {
	baseline, _ := pgmigrate.NewestBaseline(set)
	_, back, err := wholeSet(ctx, c.repo, set, filepath.Join(main.dir, "covered"))
	if err != nil {
		return "", fmt.Errorf("the migrations that %s covers: %w", baseline.Name, err)
	}
	if len(back) > 0 {
		back = append(back, "HEAD")
	}
	again := c.command()
	if c.calibrate || !done.goesOn {
		again += " --calibrate"
	}
	values := commitOf(baseline, done)
	maps.Copy(values, map[string]any{
		"goesOn":           done.goesOn,
		"back":             back,
		"statements":       covered.statements,
		"from":             baseline.Baseline.From,
		"tip":              mainRef,
		"commandCommitted": done.command,
		"onBranch":         done.branch,
		"workflow":         workflowPath,
		"scratch":          `"` + strings.TrimSuffix(baseline.Name, ".up.sql") + `-$(git rev-parse --short=12 HEAD)-cold-migration-calibration"`,
		"scratches":        `"refs/heads/` + strings.TrimSuffix(baseline.Name, ".up.sql") + `-*-cold-migration-calibration"`,
		"command":          c.command(),
		"again":            again,
		"rowsAgain":        c.rowsAgain,
		"server":           serverDir,
		"rows":             rowsDir,
		"undo":             undoOf(baseline.Name, done.base, done.entries),
	})
	return printed(calibrationText, values), nil
}

var calibratedText = steps(`
The checkout holds the new calibration of {{.name}}.
In the calibration, a cold migration took {{.blocks}} blocks. The bound is {{.bound}} blocks, and the {{.mark}} s figure is {{.due}} blocks.
{{- if .full}}
The count is not below the {{.mark}} s figure, so a new cut is due. To start it, run this command without --calibration:
     {{.command}}
{{- end}}
Commit the calibration with the change that needs it:
     git add {{.record}}
     git commit -m "test(dispatch): the calibration of {{.name}}" -- {{.record}}
`)

func figuresOf(record calibration.Record) map[string]any {
	return map[string]any{
		"name":    record.Baseline,
		"blocks":  record.Set.Blocks,
		"bound":   record.Bound(),
		"mark":    calibration.Mark,
		"due":     record.Figure(calibration.Mark),
		"full":    record.Set.Blocks >= record.Figure(calibration.Mark),
		"record":  calibration.Path,
		"command": calibration.CutCommand,
		"job":     record.Job,
	}
}

func calibratedAlone(record calibration.Record) string {
	return printed(calibratedText, figuresOf(record))
}

var lastText = steps(`
The checkout holds the new baseline and its calibration.
In the calibration, a cold migration took {{.blocks}} blocks. The bound is {{.bound}} blocks, and the {{.mark}} s figure is {{.due}} blocks.
{{- with .older}}
The calibration of main is of {{.name}}. In it, a cold migration took {{.blocks}} blocks. Its bound is {{.bound}} blocks, and its {{.mark}} s figure is {{.due}} blocks.
{{- end}}
{{- if .full}}
The count is not below the {{.mark}} s figure, so this cut leaves too little room before the bound. Do not finish it. Undo it:
{{.undo}}
Wait for a deploy that runs more files of main. Then make a new cut.
{{- else}}
Do these steps from the root of the checkout. Run the lines of one step in one shell.
{{- if not .onBranch}}
` + needsBranch + `
{{- end}}

{{if .committed}}1. This step is done. A commit holds the calibration and the pins of the baselines.
{{- else}}1. Commit the calibration and the pins of the baselines, with each change that you made to the command for this cut. If only {{.record}} changed, nothing is missing, because an earlier commit holds the pins:
     git add {{.migrations}}/{{.name}} {{.directory}} {{.record}}
     git commit -m "test(dispatch): the calibration and the pins of {{.name}}" -- {{.migrations}}/{{.name}} {{.directory}} {{.record}}
{{- end}}

2. {{if .merged}}This step is done. The branch holds main at {{.main}} of {{.date}}.
{{- else}}Merge main. This run read it at {{.date}}:
     git merge {{.main}}
   If git names a conflict in {{.record}}, keep the file of this branch:
     git checkout --ours -- {{.record}} &&
       git add {{.record}}
   If git names a conflict in another file, correct that file and give it to git add. After a conflict, complete the merge:
     git commit --no-edit
{{- end}}
   The next lines are of this commit of main. Read them also if the merge is done.
{{- if .calibratedOn}}
   After the calibration, main changed these files. They set the machine class and the PostgreSQL of the tests:
{{- range .calibratedOn}}
     {{.}}
{{- end}}
   Read the change of each file:
     git diff {{.calibrated}} {{.main}} -- <file>
   If a block can take more time after the change, a new calibration does not show it. For that, measure the ratio ciOverReference again before the next cut, as packages/envoy/internal/dispatch/store/README.md says.
{{- else}}
   The calibration stays valid after the merge.
{{- end}}
{{- if .statements}}
` + changedStatements + `
{{- else}}
   After the source commit, main has no change to a statement that the new baseline covers.
{{- end}}
{{- if .comments}}
   Main changed only comments in {{.comments}} files that the new baseline covers. They need no work.
{{- end}}

{{if .entry}}3. This step is done. The changelog entry is {{.entry}}.
{{- else}}3. Add a changelog entry, with the key of your issue in place of <issue>:
     issue=<issue>
     now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
     mkdir -p {{.entries}}
     entry="{{.entries}}/$issue-Changed-$(echo "$now" | tr -d ':Z-' | tr T -).yaml"
     printf '%s\n' "kind: Changed" "body: 'A new, empty Dispatch database ` + newerBaseline + `, so its first migration takes less time. A database that already holds Dispatch only records the baseline.'" "time: $now" "custom:" "  Issue: $issue" > "$entry"
     git add "$entry"
     git commit -m "docs(dispatch): ` + entryOf + `{{.name}}" -- "$entry"
{{- end}}

4. Open the pull request as a draft. First see if it is open:
     gh pr list --head "$(git branch --show-current)"
   If the answer holds a pull request, read its title and its body. Correct each point that is of an older cut, and add each point of the list below that the body does not give. Put the key of your issue in place of <issue>, and the name of the file with the new body in place of <body>:
     gh pr view --json title,body --jq '.title, .body'
     gh pr edit --title "feat(dispatch): an empty database starts from a baseline of {{.files}} migrations (<issue>)" --body-file <body>
   Then go to step 5.
   If the answer holds none, write the body in a file. The pull request is public, ` + notPrivate + `. The body must give:
     - each database, how you found it, and when you read it. The commit of the cut gives them:
         git log -1 --diff-filter=A --format=%b -- {{.migrations}}/{{.name}}
     - the source commit: {{.from}}
     - the calibration: {{.job}}
     - the count of blocks of a cold migration before the cut. The same commit gives it if a failed coldmigration_test started the cut. If it does not, run that test at the commit of main from which the cut started. Its log gives the count: "hit or read <count> blocks on an empty database"
         before=$(git merge-base "$(git log -1 --diff-filter=A --format=%H -- {{.migrations}}/{{.name}})" refs/remotes/origin/main)
         atmain=$(mktemp -d) &&
           git worktree add --detach "$atmain" "$before" &&
           (cd "$atmain" && bazel test --test_output=all {{.cold}})
         git worktree remove --force "$atmain"
       In a Legion pod, use these lines in place of the last two commands:
         log=$(mktemp)
         "$LEGION_REMOTE_TEST" --ref "$before" --bazel {{.cold}} --out "$log"
         gcloud storage cat "$(grep -ao 'gs://[^ ,]*/artifacts.tar.gz' "$log" | tail -1)" |
           tar -xzO --wildcards '*/test.log' | grep -ao 'cold migration: .* blocks on an empty database'
     - the count of blocks after the cut: {{.blocks}}
     - each line of the cut with the words "for the reviewer of a cut", if it printed one. The same commit gives them. The reviewer reads in the file that the line names, and in the migration that you wrote beside it, if the object is gone or if one of them takes the same right again
{{- if or .statements .calibratedOn}}
     - your decision on each file that step 2 names, and its reason
{{- end}}
{{- if .choices}}
     - each edit of {{.choicesPath}}, and its reason
{{- end}}
   Then push the branch and open the pull request. Put the key of your issue in place of <issue>, and the name of the file in place of <body>:
     git push origin HEAD
     gh pr create --draft --head "$(git branch --show-current)" --title "feat(dispatch): an empty database starts from a baseline of {{.files}} migrations (<issue>)" --body-file <body>

5. Run the tests of the new baseline. CI does not run all of them before a merge. First see if they ran:
     gh pr view --json comments --jq '[.comments[] | select(.viewerDidAuthor) | .body | select(startswith("The tests of the new baseline"))] | last // empty'
   The answer is the last result that your login wrote. Use no result from a comment of another login, because everybody can comment on a public pull request. If the answer names a commit at which they passed, put that in place of <commit>:
     git log --first-parent --no-merges --oneline <commit>..HEAD
     git diff --stat <commit> HEAD -- {{.migrations}}/{{.name}} {{.pins}}
   If these two lines print nothing, only merges of main came after that commit, and they left the baseline and the pins as they were. Then this step is done. Go to step 6.
   If the answer says that they failed, and it names the commit that git rev-parse HEAD prints, do not run all tests again. Go on with its targets at the lines below: after "failed at", run the failed targets again. After "failed again", run them at the commit of main.
   If the answer says that they were compared with main, and it names that commit, do not repeat a run whose result it gives. Go on where the steps below compare the tests.
   If the answer says that the new baseline is wrong, and it names that commit, run no test. Undo the cut, correct the cause that the answer gives, and make a new cut.
   If the answer says that they need a decision, and it names that commit, read the later reviews and comments of the pull request:
     gh pr view --json reviews,comments
   Everybody can comment there. So take a decision only from the reviewer of your task, or from a person for whom this line prints write, maintain or admin. Put the login of the person in place of <login>:
     gh api "repos/{owner}/{repo}/collaborators/<login>/permission" --jq .role_name
   Do what the decision says. If there is none yet, stop here.
   In each other case, push the branch and run the tests:
     git push origin HEAD
     set --{{range .tests}} \
       {{.}}{{end}}
     for shard in $(seq {{.shards}}); do set -- "$@" "{{.shard}}$shard"; done
     bazel test "$@"
   In a Legion pod, use this line in place of the last one. The build service then runs the tests, in about {{.minutes}} minutes:
     "$LEGION_REMOTE_TEST" --ref "$(git rev-parse HEAD)" $(printf -- '--bazel %s ' "$@")
   A run that did not start or did not end says nothing about the baseline. A failed download or a lost machine is a cause. Start such a run again.
   If a target fails, write that on the pull request, so that a later session can see it. The pull request is public, ` + notPrivate + `. Put the failed targets in place of <targets>, and the name of the run in place of <run>:
     set -- <targets>
     gh pr comment --body "The tests of the new baseline failed at $(git rev-parse HEAD) in <run>: $*"
   Run the failed targets again:
     bazel test "$@"
   In a Legion pod, use this line in place of the last one:
     "$LEGION_REMOTE_TEST" --ref "$(git rev-parse HEAD)" $(printf -- '--bazel %s ' "$@")
   If a target fails again, write that too. Then run it at the commit of main that the branch holds:
     set -- <targets>
     gh pr comment --body "The tests of the new baseline failed again at $(git rev-parse HEAD) in <run>: $*"
     held=$(git merge-base HEAD refs/remotes/origin/main)
     atmain=$(mktemp -d) &&
       git worktree add --detach "$atmain" "$held" &&
       (cd "$atmain" && bazel test "$@")
     git worktree remove --force "$atmain"
   In a Legion pod, use this line in place of the last two commands:
     "$LEGION_REMOTE_TEST" --ref "$held" $(printf -- '--bazel %s ' "$@")
   Read the messages of the failed tests in the full log of each run, because its last lines do not always hold them.
   A test that only ran out of time also says nothing about the baseline. Its messages name a deadline, a timeout or a wait that gave up, and no wrong value. Run each such test alone, here and at the commit of main. Put its name in place of <test>, and its target in place of <target>:
     held=$(git merge-base HEAD refs/remotes/origin/main)
     atmain=$(mktemp -d) &&
       git worktree add --detach "$atmain" "$held" &&
       for tree in "$PWD" "$atmain"; do (cd "$tree" && bazel test --test_sharding_strategy=disabled --test_output=all --test_arg='-test.run=^<test>$' <target>); done
     git worktree remove --force "$atmain"
   In a Legion pod, use these lines in place of the last two commands. A target can run the test more than one time:
     for commit in "$(git rev-parse HEAD)" "$held"; do
       log=$(mktemp)
       "$LEGION_REMOTE_TEST" --ref "$commit" --bazel <target> --test-arg '-test.run=^<test>$' --out "$log"
       gcloud storage cat "$(grep -ao 'gs://[^ ,]*/artifacts.tar.gz' "$log" | tail -1)" |
         tar -xzO --wildcards '*/test.log' | grep -aoE -- '--- [A-Z]+: Test[^ ]* \([0-9.]+s\)'
     done
   Each run must print "--- PASS" or "--- FAIL" with the name of the test and its time. If it prints neither, and no log says that the test timed out, the test did not run, also if the target passed. Correct the name, and run it again.
   If a target itself ran out of time, its result is TIMEOUT, or its log says "test timed out" or "ran past its deadline". Then some of its tests did not run. So also run the target again by itself, with the lines for the failed targets, and write the result in the comment below. That result counts as its second run.
   Write the results on the pull request too. Put the failed tests, the kind of their messages and the results of the tests that ran alone in place of <result>. Give no address of a log:
     gh pr comment --body "The tests of the new baseline were compared with main at $(git rev-parse HEAD) in <run>: <result>"
   Compare the names and the messages of the failed tests, not of the targets, because one target of store_test holds many tests. The first of these lines that fits a test decides:
     - A test that ran out of time and passes here alone needs no correction. If its target failed for time in both runs here, name the target in the body of the pull request too: it has little time left, and it can fail again in the tests before the merge.
     - A test that runs out of time here alone too, and not on main: run both again. If the answer is the same, the baseline makes the test slower, and it is wrong.
     - A test that runs out of time alone on both counts as a test that fails on main too. A test that fails alone with another message counts as one that fails with that message. The lines below decide.
     - A test of store_test, readiness_test or embedqueue_test that passes here the second time needs no correction.
     - A test of one of these three that fails on main too, with the same message, needs no correction.
     - A test of one of these three that fails here again and not on main: read what its failed check compares. In these cases, correct the test, and the baseline stays. If you change which migrations a test takes, or their order, name the test in the body of the pull request, as the line on a corrected choice below says:
         - The check judges each statement of the migrations, for example which tables it writes. Do not leave out the baselines: nothing judges them then, and the test passes. Find the migration that makes the same object or does the same work, and read how the test takes the statement there. Look for the name of the object in {{.migrations}}, in the older baselines too, because PostgreSQL can write a statement in another form than the migration. If none of them does that work, the baseline is wrong. If the test takes it by the name of the file, it must also take the same statement in a baseline, by its text, as changesRolesOfARequest in projection_sql_guard_test.go does. If the text does not show what the statement does, as with SQL that it builds at run time, read the statement in the baseline, and pin the SHA-256 of the baseline, as migrationsReadByHand in the same file does.
         - The check compares the list, the count or the text of the migration files, and judges no statement. The test must leave out the baselines. A baseline is a migration whose Baseline is not nil. If the check looks for the last text of a definition, leave out none: the line on the order of the run is for that test.
         - The test runs the text of a baseline itself.
         - The loader refuses the test's own set, because the test changed a file that the baseline covers.
         - The test leaves out a migration that the new baseline covers, and keeps the baseline. If the test takes the file out of its set, a database with rows refuses the run: "lacks versions that this build's baseline covers". An empty database starts from the new baseline, so the work of that file is there. If the test only does not select the version, nothing refuses the run: the database gets the row of the new baseline too, and lacks the version. In each case, the test must choose the migrations with storetest.VersionsWithout or storetest.OpenThrough. A test in the package store cannot import storetest: it must leave out each baseline that pgmigrate.BaselinesCovering names.
         - The test's own code chooses the files, and its database holds no table of Dispatch at all. It starts from the newest baseline alone, and an older baseline stands beside it. The runner does not start from the newest one while the run leaves the older one out. The test must choose the files with pgmigratetest.Through.
         - The test reads the files in the order of their numbers, to find the last text of a definition. A file that merged after the source commit has a lower number than the new baseline, and runs after it. The test must read the files in the order of the run, as inRunOrder in owner_run_functions_test.go does. It then reads the new baseline too and proves nothing about it, so baseline_prove_test must pass at this commit.
         - The test needs a file outside the newest baseline, and the new one covers each such file.
         - The check compares the stored text of a definition, and both texts mean the same.
     - In each other case of such a test, see which migrations the failed test takes, and in which order. The first of these lines that fits decides:
         - The test's own code, or a helper of it, picks a part of the migrations, or puts them in another order than a run does. Correct only this choice, and write no other expected value into the test. The test and baseline_prove_test must then pass. If the test still fails, the last of these lines decides. A corrected choice can change what a test proves: one that stopped at a covered migration can now pass from the baseline and prove nothing of the upgrade. So name each corrected test in the body of the pull request, with its old choice, its new choice and what it still proves. If it lost its subject, name the test that proves the subject in its place, or the word of its owner that it may go.
         - The test runs all migrations on an empty database. Then the baseline is wrong. Do not change the test or its helper. Undo the cut, correct the cause, and make a new cut.
         - Neither is clear. Keep the pull request a draft, and ask a reviewer to decide. Write the name and the message of each such test in one file, and put the name of that file in place of <message>. The pull request is public, ` + notPrivate + `. After the comment, stop here until a reviewer decided. Do not undo the cut for these tests before the answer:
             { echo "The tests of the new baseline need a decision at $(git rev-parse HEAD). For each test below: is the test wrong, or the baseline?"; cat <message>; } | gh pr comment --body-file -
     - A target of these three that fails and names no failed test must pass when it runs again.
     - Each other target must pass at this commit, in the first run or in the second. If it fails on main too, correct the cause on main first. This does not hold for coldmigration_test: it fails on main above the bound, and the cut must repair that.
     - If another target fails here again and not on main, the cut is the cause. If the failed test is about the pins or the calibration, do not edit their files by hand. For the pins, run "{{.command}}" again from the root of the checkout, which writes them. For the calibration, run it with --calibrate, and do the steps that it prints. If the failed test is about the command, correct its code. If its check reads the files of the migrations, do what the lines above say for such a check in store_test. In each other case, the baseline is wrong: undo the cut, correct the cause, and make a new cut.
     - The target baseline_prove_test is no test of the command: it proves the new baseline again. If it fails here again, do not edit the command. If its message names {{.pins}}, the pins are old: write them again, as the line above says. If its message says that the upgrade differs, and a migration of main after the cut is the cause, correct that migration on main first. In each other case, the baseline is wrong.
   When the baseline is wrong, write that on the pull request before you undo the cut, so that a later session does not run the tests again. Put the cause in place of <cause>:
     gh pr comment --body "The tests of the new baseline found it wrong at $(git rev-parse HEAD): <cause>"
   After a correction, commit it and push the branch. Then run all tests of this step again.
   When all tests pass, or when no failed test needs a correction, write that on the pull request. Put the name of each run and the count of its tests in place of <result>:
     gh pr comment --body "The tests of the new baseline passed at $(git rev-parse HEAD): <result>"

6. Push the branch, and mark the pull request ready for review:
     git push origin HEAD
     gh pr ready
   CI runs no test on a draft, so its tests start now. When CI has ended, read its result:
     gh pr checks
   If a job failed, its link ends with the number of the job. Put that in place of <job>. In the log, the lines with "--- FAIL" name the failed tests of Go. A test of another language, a check or a build that failed prints its own message, in most cases near the end:
     gh run view --log-failed --job <job>
   The first of these lines that fits a failure decides:
     - The log says that the machine was lost, or that a download failed: run the job again one time with gh run rerun --job <job>.
     - Step 5 ran the test, and it passed there: the failure is not of the baseline alone. Run the test again with the lines of step 5 for the failed targets, here and at the commit of main. If it passes here now, write no comment of step 5 for it. A test that only fails at times needs no correction for this cut: write its name and the link of the job in the body of the pull request, and run the job again one time with gh run rerun --job <job>. If it fails here again, use the lines of step 5 for it.
     - Step 5 did not run the test: use the lines of step 5 for a test of store_test. If they say that the pull request must be a draft, make it one first with gh pr ready --undo.
     - It is no test, such as a check of the format or of the title: correct what its message names. Do not edit the new baseline, its pins or its calibration by hand: step 5 says how to write them again.
   When CI has passed, the pull request is ready for its reviewer, and nothing is left to do here.
   After a correction, commit it, push the branch, and read the result of CI again:
     - If the correction changes only that test, do not run the tests of step 5 again. Write the last comment of step 5 for the new commit, because the first lines of step 5 look for it. In <result>, name the commit at which the tests of step 5 ran, and the test that changed after it.
     - If the correction changes more, for example a helper that other tests share, run all tests of step 5 again.

To undo this cut:
{{.undo}}
{{- end}}
`)

const (
	storeTest = "//packages/envoy/internal/dispatch/store:store_test"
	coldTest  = "//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test"
)

const minutesOfTheTests = 35

var testsOfACut = []string{
	"//packages/envoy:edited_migrations",
	"//packages/envoy/internal/dispatch/store/cmd/baseline:baseline_prove_test",
	coldTest,
	"//packages/envoy/cmd/dispatch:dispatch_previous_schema_test",
	"//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_documents_test",
	"//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test",
	"//packages/envoy/cmd/dispatch:dispatch_twobuild_same_documents_test",
	"//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test",
	"//packages/envoy/internal/dispatch/readiness:readiness_test",
	"//packages/envoy/internal/dispatch/embedqueue:embedqueue_test",
}

func lastSteps(baseline pgmigrate.Migration, record calibration.Record, done progress, main *trunk, covered changesInCovered, since string, machine []string, shards int, command string) string {
	values := figuresOf(record)
	maps.Copy(values, map[string]any{
		"onBranch":     done.branch,
		"merged":       main.base == main.commit,
		"main":         main.commit,
		"tip":          main.commit,
		"date":         main.date,
		"calibrated":   since,
		"calibratedOn": machine,
		"committed":    done.record && done.baseline && done.command,
		"directory":    commandDir,
		"command":      command,
		"pins":         pinsPath,
		"entry":        strings.Join(done.entries, ", "),
		"entries":      entriesPath,
		"choices":      done.choices,
		"choicesPath":  choicesPath,
		"files":        len(baseline.Baseline.Covers),
		"from":         baseline.Baseline.From,
		"migrations":   migrationsPath,
		"statements":   covered.statements,
		"comments":     covered.comments,
		"tests":        testsOfACut,
		"cold":         coldTest,
		"shard":        storeTest + "_shard_",
		"shards":       shards,
		"minutes":      minutesOfTheTests,
		"undo":         undoOf(baseline.Name, main.base, done.entries),
		"older":        nil,
	})
	if done.older != nil {
		values["older"] = figuresOf(*done.older)
	}
	return printed(lastText, values)
}
