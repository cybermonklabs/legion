import Lake
import LeanPlug.Install
import Std.Sync.Mutex

/-!
# `farside`: what `leanplug` has done on a build service

The settings are the variables `LAKE_REMOTE_EXEC…`, which Lake reads, and all that is sent and fetched goes through Lake's own
client (`Lake.RemoteExec`). Nothing here decides: the plug-in forms each request.

It first writes one line of JSON: the service (`service`), with the runtime that a compile there has now, or why there is none
(`error`), and then it ends. After that each request is a line of JSON with texts behind it, and is answered by a line of JSON, in the
order in which they end. Any number of them run at once. Of a request:

- `id`: the answer has it too.
- `run`: the action, in the form that `Lake.RemoteExec.execute` takes, without the inputs that stand behind the line.
- `texts`: the inputs whose text stands behind the line, one after the other, each as its name and a pair: its size in bytes, and
  whether it can be run.
- `listed`: how many bytes the list of the other inputs has, which comes last. A line of it has an input's name and digest, and
  its file here where it is sent by its file. They are as many as the modules below the one that compiles.
- `put`: the outputs that are fetched, each with the path where it goes.

Another request has only an `id` and `bring`: files that the service has, each with its digest, the path where it goes, and whether it
can be run.

A request with an `id` and `holds` asks whether the service has the files with these digests. A machine of the service reads each one,
as Lake asks for what it keeps there. The answer names those that are `missing`, or only some of them.

One more has an `id` and `native`: a step that makes native code, for which `Lake.NativeAction.request` forms the action. Its file
stays there. Of `native`:

- `kind`: one of `Lake.NativeKind`. `target`: the name of the step. `name`: that of its file.
- `inputs`: each with its name, its digest, and its path here where it is sent by its file.
- `args`: the arguments of its library.
- `is_new`: whether it runs where the service has a result.

An answer has the run's `exit`, `stdout` and `stderr`, whether it was `cached`, and the digest of each output (`outputs`), or an
`error`, with the digests of the inputs that the service does not have (`missing`).

When its input ends, it stops the client and ends, whatever still runs.
-/

open Lean Lake System LeanPlug

namespace FarSide

/-- A build service, as the variables name it. -/
structure Service where
  cfg : RemoteExecConfig
  client : RemoteExec.ClientConfig
  toolchain : String
  /-- Where the toolchain is there. -/
  sysroot : String
  /-- The program that starts each compile there. -/
  launcher : FilePath
  launcherDigest : RemoteExec.Digest
  /-- The environment of a compile there, but for `LEAN_PATH` (`remoteLeanEnv` in `Lake/Build/Module.lean`). -/
  env : Array (String × String)

def invocationId : IO String := do
  let hex := (← IO.getRandomBytes 16).foldl (init := "") fun text byte =>
    text ++ (if byte < 16 then "0" else "") ++ String.ofList (Nat.toDigits 16 byte.toNat)
  let part (from_ to : Nat) := ((hex.drop from_).take (to - from_)).toString
  return "-".intercalate [part 0 8, part 8 12, part 12 16, part 16 20, part 20 32]

/-- The service, as Lake sees it (`remoteSession?`, `remoteLauncher`). -/
def serviceOf : IO Service := do
  let env ← envOf
  let some cfg := env.remoteExec? | throw <| IO.userError "LAKE_REMOTE_EXEC names no build service"
  let some toolchain := cfg.toolchain?
    | throw <| IO.userError "LAKE_REMOTE_EXEC is set but LAKE_REMOTE_EXEC_TOOLCHAIN is not"
  let sysroot := (← match cfg.sysroot? with
    | some sysroot => pure sysroot
    | none => IO.FS.realPath env.lean.sysroot).toString
  let launcher := cfg.launcher?.getD (env.lake.binDir / "lake-launch")
  let bytes ← try IO.FS.readBinFile launcher catch error =>
    throw <| IO.userError s!"Lake's launcher, with which each compile on the build service starts, can not be read: {error}"
  let lib := s!"{sysroot}/lib/lean"
  let declared := if env.leanEnv.any (·.1 == "LD_LIBRARY_PATH") then
      env.leanEnv.map fun (name, value) => if name == "LD_LIBRARY_PATH" then (name, s!"{lib}:{value}") else (name, value)
    else env.leanEnv.push ("LD_LIBRARY_PATH", lib)
  let path := if declared.any (·.1 == "PATH") then #[]
    else #[("PATH", leanCompilePath (FilePath.mk s!"{sysroot}/bin/lean"))]
  return {
    cfg, toolchain, sysroot, launcher
    launcherDigest := {hash := (sha256Bytes bytes).hex, size := bytes.size}
    env := path ++ declared ++ (← usageTestEnv) ++ (← leanRuntimeEnv)
    client := {
      reclient := {
        endpoint := cfg.endpoint, instanceName := cfg.instanceName, binDir := cfg.reclientDir
        caCert? := cfg.caCert?, credentialsHelper? := cfg.credentialsHelper?, logDir? := cfg.reclientLogDir?
        proxyDir? := cfg.proxyDir? }
      lean := FilePath.mk s!"{sysroot}/bin/lean"
      -- Each request has its own. This one is for a probe that is not made here.
      platform := ""
      leanGithash := env.lean.githash, invocationId := ← invocationId, clientLabel := cfg.clientLabel
      skipCache := cfg.skipCache, maxMemory := cfg.maxMemory, workerWaitSecs := cfg.workerWaitSecs }}

/-- When somebody was told last that the service does not answer. -/
initialize toldAt : IO.Ref Nat ← IO.mkRef 0

/-- Says that the service does not answer, once a minute. -/
def tell (service : Service) (why : String) : BaseIO Unit := do
  let now ← IO.monoMsNow
  let isTime ← toldAt.modifyGet fun last => if last == 0 || now ≥ last + 60000 then (true, now) else (false, last)
  if isTime then
    discard <| (IO.eprintln s!"leanplug: the build service at {service.cfg.endpoint} does not answer: {why}").toBaseIO

/-- Sends an action. A worker that did not find an input of it ran nothing. Then it is sent again at once, and after that once the
service asks its store again (`Lake.withInputLossResend`). -/
def sendWhole (service : Service) (run : Json) : BaseIO (Except RemoteExec.Error RemoteExec.RunResult) := do
  for wait in [0, service.cfg.inputLossWaitSecs] do
    match ← RemoteExec.execute service.client run with
    | .error error =>
      unless error.inputLost do return .error error
      IO.sleep (1000 * wait).toUInt32
    | .ok result => return .ok result
  RemoteExec.execute service.client run

/-- Sends an action. Where the service does not answer, it is sent once more a second later, or under
`LAKE_REMOTE_EXEC_FALLBACK=wait` until it answers. -/
partial def send (service : Service) (run : Json) (delay : UInt32 := 1000) :
    BaseIO (Except RemoteExec.Error RemoteExec.RunResult) := do
  match ← sendWhole service run with
  | .error error =>
    unless error.code == .unavailable && error.missing.isEmpty do return .error error
    if service.cfg.fallback == .wait then
      tell service error.message
      IO.sleep delay
      send service run (min (2 * delay) 30000)
    else
      IO.sleep delay
      sendWhole service run
  | .ok result => return .ok result

/-- The exit status of a compile for which the service has another runtime than the request names. -/
def otherRuntime : Int := 78

def platformOf (service : Service) : Json :=
  Json.mkObj [("OSFamily", "Linux"), ("arch", "x86_64"), ("memory", "std"), ("os", "linux"), ("toolchain", service.toolchain)]

/-- The runtime of a compile there now, measured through the same launcher and with the same variables
(`RemoteSession.runtimeProbeRequest`). No cache answers this. -/
def runtimeOf (service : Service) : IO String := do
  let nonce := String.join ((← IO.getRandomBytes 16).toList.map (toString ·.toNat))
  let run := Json.mkObj [
    ("argv", toJson (RemoteExec.launch service.env none #[s!"{service.sysroot}/bin/lean", "--runtime-digest"])),
    ("env", Json.mkObj []),
    ("inputs", Json.arr #[Json.mkObj [("rel", RemoteExec.launcherRel), ("path", service.launcher.toString),
      ("executable", true), ("expectedDigest", toJson service.launcherDigest)]]),
    ("files", Json.arr #[Json.mkObj [("rel", "runtime-probe.nonce"), ("contents", nonce)]]),
    ("inputDirs", Json.arr #[]), ("outputs", Json.arr #[]),
    ("platform", platformOf service),
    ("timeoutSecs", toJson service.cfg.timeoutSecs), ("mnemonic", "LeanRuntimeProbe"),
    ("target", "lean-runtime-probe"), ("skipCacheLookup", true), ("doNotCache", true)]
  match ← send service run with
  | .error error =>
    throw <| IO.userError s!"the build service at {service.cfg.endpoint} can not be used: {error.message.trimAscii}"
  | .ok result =>
    let first := ((result.stdout.splitOn "\n").headD "").trimAscii.copy
    unless result.exitCode == 0 && (Sha256.ofHex? first).isSome do
      throw <| IO.userError s!"the Lean of the build service at {service.cfg.endpoint} does not say its runtime (exit \
        status {result.exitCode}): {first} {result.stderr.trimAscii}"
    return first

def sessionOf (service : Service) : RemoteSession := {
  cfg := service.cfg, client := service.client, sysroot := FilePath.mk service.sysroot, toolchain := service.toolchain
  leanGithash := service.client.leanGithash }

/-- The action of a step that makes native code, as Lake sends it. Each input has its name, its digest, and its path here where it is
sent by its file. -/
def nativeAction (service : Service) (kind : NativeKind) (target name : String) (args : Array String)
    (inputs : Array (String × RemoteExec.Digest × Option String)) (isNew : Bool) : Json :=
  let action : NativeAction := {kind, target, file := FilePath.mk name, rel := name, args, inputs := .objects #[] #[]}
  let refer : RemoteExec.Digest × Option String → NativeInputRef
    | (digest, some path) => .path (FilePath.mk path) digest
    | (digest, none) => .output {digest}
  let inputs := inputs.map fun (name, of) => (name, refer of, FilePath.mk name)
  let given : NativeRequestInputs := match kind, inputs[0]? with
    | .cCompile, some (name, of, file) => .source file name of
    | _, _ => .objects inputs
  action.request (sessionOf service) given isNew

def nativeOf (service : Service) (of : Json) : Except String Json := do
  let kind ← match ← of.getObjValAs? String "kind" with
    | "cCompile" => pure .cCompile
    | "linkShared" => pure .linkShared
    | "linkSharedLibrary" => pure .linkSharedLibrary
    | kind => throw s!"there is no native step {kind}"
  return nativeAction service kind (← of.getObjValAs? String "target") (← of.getObjValAs? String "name")
    (← of.getObjValAs? (Array String) "args")
    (← of.getObjValAs? (Array (String × RemoteExec.Digest × Option String)) "inputs") (← of.getObjValAs? Bool "is_new")

/-- The first line. -/
def describe (service : Service) (runtime : String) : Json :=
  Json.mkObj [("service", Json.mkObj [
    ("endpoint", service.cfg.endpoint), ("sysroot", service.sysroot),
    ("env", Json.arr (service.env.map fun (name, value) => Json.arr #[name, value])),
    ("toolchain", service.toolchain), ("is_fixed", service.cfg.imageDigest?.isSome),
    ("launcher", service.launcher.toString), ("launcher_sha256", service.launcherDigest.hash),
    ("launcher_size", toJson service.launcherDigest.size), ("large", toJson service.cfg.largeModules),
    ("timeout_secs", toJson service.cfg.timeoutSecs), ("most_at_once", toJson service.cfg.maxRequests),
    ("lazy", service.cfg.lazy),
    ("runtime", runtime),
    ("tools", Json.arr #[
      nativeAction service .cCompile "" "o" #[] #[("c", RemoteExec.Digest.empty, none)] false,
      nativeAction service .linkShared "" "so" #[] #[] false])])]

/-- What stands behind the line of a request. -/
structure Behind where
  texts : Array String
  listed : String

/-- So many bytes of text. -/
def read (from_ : IO.FS.Stream) (size : Nat) : IO String := do
  let mut bytes := ByteArray.emptyWithCapacity size
  while bytes.size < size do
    let more ← from_.read (size - bytes.size).toUSize
    if more.isEmpty then throw <| IO.userError "the input ended in a request"
    bytes := bytes ++ more
  let some text := String.fromUTF8? bytes | throw <| IO.userError "a text of a request is no UTF-8"
  return text

def readBehind (from_ : IO.FS.Stream) (request : Json) : IO Behind := do
  if ["bring", "holds", "native"].any fun kind => (request.getObjVal? kind).isOk then return {texts := #[], listed := ""}
  let texts ← IO.ofExcept <| request.getObjValAs? (Array (String × Nat × Bool)) "texts"
  return {
    texts := ← texts.mapM fun (_, size, _) => read from_ size
    listed := ← read from_ (← IO.ofExcept <| request.getObjValAs? Nat "listed") }

/-- The input of a line of the list. -/
def listedInput (line : String) : Except String Json :=
  match line.splitOn "\t" with
  | [name, digest] => return Json.mkObj [("rel", name), ("digest", digest)]
  | [name, digest, path] =>
    return Json.mkObj [("rel", name), ("path", path), ("executable", false), ("expectedDigest", digest)]
  | _ => throw s!"an input has no name, digest and path: {line}"

/-- The action of a request, whole. -/
def actionOf (request : Json) (behind : Behind) : Except String Json := do
  let run ← request.getObjVal? "run"
  let mut inputs ← run.getObjValAs? (Array Json) "inputs"
  for line in behind.listed.splitOn "\n" do
    unless line.isEmpty do inputs := inputs.push (← listedInput line)
  let texts ← request.getObjValAs? (Array (String × Nat × Bool)) "texts"
  let files := (texts.zip behind.texts).map fun ((name, _, canRun), text) =>
    Json.mkObj [("rel", name), ("contents", text), ("executable", canRun)]
  return (run.setObjVal! "inputs" (Json.arr inputs)).setObjVal! "files" (Json.arr files)

def pastTheCache (run : Json) : Json := run.setObjVal! "skipCacheLookup" true

/-- Runs an action and fetches its outputs. An output that the service lost is made once more. -/
def perform (service : Service) (run : Json) (put : Array (String × FilePath)) :
    BaseIO (Except RemoteExec.Error RemoteExec.RunResult) := do
  let mut run := run
  let mut result ← send service run
  -- Another machine of the service can have the runtime that the request names.
  for _ in [0:2] do
    let .ok done := result | break
    unless done.exitCode == otherRuntime do break
    done.dropFetched
    run := pastTheCache run
    result ← send service run
  for isLast in [false, true] do
    let .ok done := result | return result
    unless done.exitCode == 0 do
      done.dropFetched
      return result
    let files := put.filterMap fun (name, path) =>
      (done.outputs.find? (·.rel == name)).map fun output => (output.digest, path, output.executable)
    match ← RemoteExec.materialize service.client files done.fetched with
    | .ok _ => return result
    | .error error =>
      if isLast || error.missing.isEmpty then return .error error
      result ← send service (pastTheCache run)
  return result

def failed (error : RemoteExec.Error) : Json :=
  Json.mkObj [("error", s!"{error.codeText}: {error.message.trimAscii}"), ("missing", toJson error.missing)]

/-- Brings files here. Lake's client checks each one before it gets its name. -/
def bring (service : Service) (files : Array (RemoteExec.Digest × String × Bool)) : IO Json := do
  let files := files.map fun (digest, path, canRun) => (digest, FilePath.mk path, canRun)
  match ← RemoteExec.materialize service.client files with
  | .ok _ => return Json.mkObj []
  | .error error => return failed error

/-- Reads each file that it is given. -/
def readsAll : String := "def main (files : List String) : IO Unit := files.forM fun file => discard (IO.FS.readBinFile file)\n"

/-- Whether the service has these files. Like Lake (`heldHashRequest`) it lets a machine there read them. -/
def holds (service : Service) (files : Array RemoteExec.Digest) : IO Json := do
  let named := files.mapIdx fun at_ digest => (s!"held/{at_}", digest)
  let run := Json.mkObj [
    ("argv", toJson (#[s!"{service.sysroot}/bin/lean", "--run", "reads.lean"] ++ named.map (·.1))),
    ("env", Json.mkObj []),
    ("inputs", Json.arr (named.map fun (name, digest) => Json.mkObj [("rel", name), ("digest", toJson digest)])),
    ("files", Json.arr #[Json.mkObj [("rel", "reads.lean"), ("contents", readsAll)]]),
    ("inputDirs", Json.arr #[]), ("outputs", Json.arr #[]), ("platform", platformOf service),
    ("timeoutSecs", toJson service.cfg.timeoutSecs), ("target", "held-presence:hashes")]
  match ← send service (pastTheCache run) with
  | .error error => return failed error
  | .ok done =>
    if done.cached then return Json.mkObj [("error", "its cache answered what a machine has to")]
    if done.exitCode != 0 then return Json.mkObj [("error", s!"exit status {done.exitCode}: {done.stderr.trimAscii}")]
    return Json.mkObj []

def answer (service : Service) (request : Json) (behind : Behind) : IO Json := do
  if (request.getObjVal? "holds").isOk then
    return ← holds service (← IO.ofExcept <| request.getObjValAs? (Array RemoteExec.Digest) "holds")
  if (request.getObjVal? "bring").isOk then
    return ← bring service (← IO.ofExcept <| request.getObjValAs? (Array (RemoteExec.Digest × String × Bool)) "bring")
  let (run, put) ← IO.ofExcept <| match request.getObjVal? "native" with
    | .ok native => return (← nativeOf service native, #[])
    | .error _ => return (← actionOf request behind, ← request.getObjValAs? (Array (String × String)) "put")
  match ← perform service run (put.map fun (name, path) => (name, FilePath.mk path)) with
  | .ok done =>
    let other := if done.otherCompiler then
        some "its image has another build of Lean than this toolchain"
      else if done.exitCode == otherRuntime then
        some "it has another Lean runtime now than when this build began, and the next build takes that one"
      else none
    return Json.mkObj [
      ("exit", toJson done.exitCode), ("cached", done.cached), ("stdout", done.stdout), ("stderr", done.stderr),
      ("other", toJson other), ("outputs", Json.arr (done.outputs.map fun o => Json.arr #[o.rel, toJson o.digest]))]
  | .error error => return failed error

end FarSide

open FarSide in
def main : IO UInt32 := do
  let stdin ← IO.getStdin
  let stdout ← IO.getStdout
  let lock ← Std.Mutex.new ()
  let say (reply : Json) : IO Unit := do
    let line := reply.compress.push '\n'
    lock.atomically do stdout.putStr line; stdout.flush
  let service ← try
      let service ← serviceOf
      say (describe service (← runtimeOf service))
      pure service
    catch error =>
      say (Json.mkObj [("error", toString error)])
      RemoteExec.shutdown
      return 1
  repeat
    let line ← stdin.getLine
    if line.isEmpty then break
    let request ← IO.ofExcept (Json.parse line)
    let id ← IO.ofExcept (request.getObjVal? "id")
    let behind ← readBehind stdin request
    discard <| IO.asTask (prio := .dedicated) do
      let reply ← try answer service request behind
        catch error => pure (Json.mkObj [("error", toString error), ("missing", Json.arr #[])])
      say (reply.setObjVal! "id" id)
  RemoteExec.shutdown
  -- Without a wait for what still runs: nobody reads its answer.
  IO.Process.exit 0
