import { expect, setDefaultTimeout, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { goOutputSync } from "@legion/test-fixtures/go-command";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { buildAskOracle } from "./ask-oracle";
import { dispatchBlocksBuild } from "./dispatch-blocks";
import {
  envoyImportPrefix,
  goModuleFile,
  templateEnvoyImportPrefix,
} from "./dispatch-blocks-environment";
import { GO_MOD, plantedEnvoyModule } from "./dispatch-blocks-fixture";
import { parserDeclarations } from "./dispatch-blocks-glue";

const fresh = temporaryDirectories("skill-scenarios-dispatch-blocks-layouts");

setDefaultTimeout(60_000);

const API_LAYOUT_COMMIT = "a".repeat(40);
const ROOT_API = "internal/dispatch/api";
const CORE_API = `${ROOT_API}/core`;

const DOCS_LAYOUT = {
  "internal/dispatch/docs/ask_text.go": [
    "package docs",
    "func servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) { return tree, false }",
    "func keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool { return nil }",
    "func requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition, before string) error { return nil }",
    "func markQuoteInTxn(txn *crdt.Transaction, fragment *crdt.YXmlFragment, doc *pmdoc.Node, quote string, occurrence *int, spec MarkSpec) (pmdoc.Range, error) { return pmdoc.Range{}, nil }",
  ],
  "internal/dispatch/pmdoc/attrs.go": ["package pmdoc", "type Attrs map[string]any"],
};

function apiLayout(
  split: boolean,
  coreEditInput = "type EditArtifactInput struct{}",
  inputs: "root" | "subjects" | "none" = "root"
): string {
  return plantedEnvoyModule(
    {
      [`${ROOT_API}/server.go`]: [
        "package api",
        ...(split
          ? ["type server struct {", "\t*core.Server", "\topenAPI ServedOpenAPI", "}"]
          : [
              "type server struct {",
              "\tdeps Deps",
              "}",
              "func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {}",
              "func decodeJSON(r *http.Request, value any) error { return nil }",
              "func decodeJSONBody(r *http.Request, value any) ([]byte, error) { return nil, nil }",
              "func replaceFieldsRefusal(ops []model.EditOp, body []byte) error { return nil }",
              'func parseAskListState(r *http.Request) (string, error) { return "all", nil }',
              "func (s *server) anchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, error) { return model.AnchorPosition{}, nil }",
              "type createIssueInput struct {}",
              "type updateIssueInput struct {}",
              "type actorInput struct {}",
              "type editArtifactInput struct {}",
              "type createMessageInput struct {}",
              "type commentInput struct {}",
            ]),
        ...(inputs === "root"
          ? ["type claimIssueInput struct {}", "type approvalRequestInput struct {}"]
          : []),
      ],
      [`${CORE_API}/server.go`]: split
        ? [
            "package core",
            "type Server struct {",
            "\tDeps Deps",
            "}",
            "type Deps struct {",
            "\tDocs docs.API",
            "}",
            "func (s *Server) WriteHandlerError(w http.ResponseWriter, r *http.Request, err error) {}",
            "func DecodeJSON(r *http.Request, value any) error { return nil }",
            "func DecodeJSONBody(r *http.Request, value any) ([]byte, error) { return nil, nil }",
            "func replaceFieldsRefusal(ops []model.EditOp, body []byte) error { return nil }",
            'func ParseAskListState(r *http.Request) (string, error) { return "all", nil }',
            "func (s *Server) AnchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, error) { return model.AnchorPosition{}, nil }",
            "func fileUnderRoleNameRefusal(target ArtifactTarget, kind, name string, found *model.Artifact, minted string) error { return nil }",
            "func createRoleNameRefusal(name, slug, role string) error { return nil }",
            "func blankWriteToADocumentThatExists(name string, artifact model.Artifact) error { return nil }",
            "func documentTextRefusal[T string | []byte](content T, file bool) error { return nil }",
            "func (s *Server) PrepareArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *ArtifactUploadPreparation, media ArtifactUploadMedia) {}",
            "func (s *Server) readPreparedArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *ArtifactUploadPreparation) (artifactUploadInput, bool) { return artifactUploadInput{}, false }",
            "func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request, target ArtifactTarget, recovery RecoveryHandle[UploadRecovery]) {}",
            "type CreateIssueInput struct{}",
            "type UpdateIssueInput struct{}",
            "type ActorInput struct{}",
            coreEditInput,
            "type CreateMessageInput struct{}",
            "type CommentInput struct{}",
          ]
        : ["package core", "type Unrelated struct{}"],
      ...DOCS_LAYOUT,
      ...(inputs === "subjects"
        ? {
            [`${ROOT_API}/issues/issue_claim.go`]: [
              "package issues",
              "type ClaimIssueInput struct{}",
            ],
            [`${ROOT_API}/documents/reviews.go`]: [
              "package documents",
              "type ApprovalRequestInput struct{}",
            ],
          }
        : {}),
    },
    fresh()
  );
}

test("the parser plan places overlays in both packages of the split API", () => {
  const module = apiLayout(true);
  const { replace } = dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh());
  const root = replace[path.join(module, ROOT_API, "skill_scenarios_glue.go")];
  const core = replace[path.join(module, CORE_API, "skill_scenarios_blocks.go")];
  expect(path.basename(root)).toBe("dispatch-blocks-api-split.go");
  expect(readFileSync(root, "utf8")).toMatch(/^package api$/m);
  expect(readFileSync(core, "utf8")).toMatch(/^package core$/m);
  expect(
    path.basename(replace[path.join(module, ROOT_API, "skill_scenarios_upload_recovery.go")])
  ).toBe("dispatch-blocks-api-with-upload-recovery.go");
  expect(replace[path.join(module, ROOT_API, "skill_scenarios_subject_inputs.go")]).toBeUndefined();
});

test("the parser plan aliases the split API's inputs that the packages under api/ declare", () => {
  const module = apiLayout(true, undefined, "subjects");
  const { replace } = dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh());
  expect(path.basename(replace[path.join(module, ROOT_API, "skill_scenarios_glue.go")])).toBe(
    "dispatch-blocks-api-split.go"
  );
  const inputs = replace[path.join(module, ROOT_API, "skill_scenarios_subject_inputs.go")];
  expect(path.basename(inputs)).toBe("dispatch-blocks-api-split-subject-inputs.go");
  const glue = readFileSync(inputs, "utf8");
  expect(glue).toMatch(/^\tclaimIssueInput\s+= apiissues\.ClaimIssueInput$/m);
  expect(glue).toMatch(
    /^func \(s \*server\) postMarkdownRoundTrip\(w http\.ResponseWriter, r \*http\.Request\) \{$/m
  );
  expect(glue).toMatch(
    /^func \(s \*server\) postFileRoundTrip\(w http\.ResponseWriter, r \*http\.Request\) \{$/m
  );
});

const KITS_LAYOUT = {
  [`${ROOT_API}/server.go`]: ["package api", "type server struct {", "\t*core.Server", "}"],
  [`${CORE_API}/server.go`]: [
    "package core",
    "func (s *Server) WriteHandlerError(w http.ResponseWriter, r *http.Request, err error) {}",
    "func DecodeJSON(r *http.Request, value any) error { return nil }",
    "func DecodeJSONBody(r *http.Request, value any) ([]byte, error) { return nil, nil }",
    "type UpdateIssueInput struct{}",
    "type ActorInput struct{}",
    "type CreateMessageInput struct{}",
    "type CommentInput struct{}",
  ],
  [`${CORE_API}/documentkit/artifacts.go`]: [
    "package documentkit",
    "type EditArtifactInput struct{}",
    "type ArtifactUploadInput struct {",
    "\tPrecondition *model.EditPrecondition",
    "}",
    "func FileUnderRoleNameRefusal(target core.ArtifactTarget, kind, name string, found *model.Artifact, minted string) error { return nil }",
    "func createRoleNameRefusal(name, slug, role string) error { return nil }",
    "func blankWriteToADocumentThatExists(name string, artifact model.Artifact) error { return nil }",
    "func ReplaceFieldsRefusal(ops []model.EditOp, body []byte) error { return nil }",
    "func DocumentTextRefusal[T string | []byte](content T, file bool) error { return nil }",
    "func (s *Server) PrepareArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *ArtifactUploadPreparation, media ArtifactUploadMedia) {}",
  ],
  [`${ROOT_API}/issues/issue_claim.go`]: ["package issues", "type ClaimIssueInput struct{}"],
  [`${ROOT_API}/issues/issuekit/issue_create.go`]: [
    "package issuekit",
    "type CreateIssueInput struct{}",
  ],
  [`${ROOT_API}/graph/markdown_round_trip.go`]: [
    "package graph",
    "func (s *Server) AnswerMarkdownRoundTrip(w http.ResponseWriter, r *http.Request, input MarkdownRoundTripInput) {}",
    "func (s *Server) AnswerFileRoundTrip(w http.ResponseWriter, r *http.Request, input FileRoundTripInput) {}",
  ],
  [`${ROOT_API}/documents/artifacts.go`]: [
    "package documents",
    "type ApprovalRequestInput struct{}",
    "func (s *Server) readPreparedArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *documentkit.ArtifactUploadPreparation) (documentkit.ArtifactUploadInput, bool) { return documentkit.ArtifactUploadInput{}, false }",
    "func (s *Server) UploadArtifactFor(w http.ResponseWriter, r *http.Request, target core.ArtifactTarget, recovery core.RecoveryHandle[core.UploadRecovery]) {}",
  ],
  "internal/dispatch/asks/routes/list.go": [
    "package routes",
    'func ListState(r *http.Request) (string, error) { return "all", nil }',
  ],
  "internal/dispatch/docs/position.go": [
    "package docs",
    "func PositionOf(ctx context.Context, documents API, anchor *model.Anchor, place string, undated bool) (model.AnchorPosition, error) { return model.AnchorPosition{}, nil }",
  ],
};

test("the parser plan opens api/documents once api/core gave the documents their own package", () => {
  const module = plantedEnvoyModule({ ...DOCS_LAYOUT, ...KITS_LAYOUT }, fresh());
  const { replace } = dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh());
  const placed = (at: string) => replace[path.join(module, at)];
  const root = placed(`${ROOT_API}/skill_scenarios_glue.go`);
  const documents = placed(`${ROOT_API}/documents/skill_scenarios_blocks.go`);
  expect(path.basename(root)).toBe("dispatch-blocks-api-split-kits.go");
  expect(readFileSync(root, "utf8")).toMatch(/^package api$/m);
  expect(readFileSync(documents, "utf8")).toMatch(/^package documents$/m);
  const documentkit = placed(`${CORE_API}/documentkit/skill_scenarios_blocks.go`);
  expect(readFileSync(documentkit, "utf8")).toMatch(/^package documentkit$/m);
  expect(path.basename(placed(`${ROOT_API}/skill_scenarios_upload_recovery.go`))).toBe(
    "dispatch-blocks-api-kits-with-upload-recovery.go"
  );
  expect(placed(`${CORE_API}/skill_scenarios_blocks.go`)).toBeUndefined();
  expect(placed(`${ROOT_API}/skill_scenarios_subject_inputs.go`)).toBeUndefined();
  expect(parserDeclarations(module)).toMatchObject({
    fileUnderRoleNameRefusal: true,
    uploadPrecondition: true,
  });
});

test("the parser plan accepts the resource actor input alias in the kits layout", () => {
  const core = `${CORE_API}/server.go`;
  const lines = KITS_LAYOUT[core].map((line) =>
    line === "type ActorInput struct{}" ? "type ActorInput = resource.ActorInput" : line
  );
  const module = plantedEnvoyModule({ ...DOCS_LAYOUT, ...KITS_LAYOUT, [core]: lines }, fresh());
  expect(() => dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh())).not.toThrow();
});

test("the parser plan takes the input of an approval request from the package that declares it", () => {
  const documents = `${ROOT_API}/documents/artifacts.go`;
  const moved = KITS_LAYOUT[documents].filter((line) => !line.includes("ApprovalRequestInput"));
  const approvals = {
    "dispatchops/approvals/approvals.go": [
      "package approvals",
      "type ApprovalRequestInput struct{}",
    ],
  };
  const placed = (layout: Record<string, string[]>) => {
    const module = plantedEnvoyModule({ ...DOCS_LAYOUT, ...KITS_LAYOUT, ...layout }, fresh());
    const { replace } = dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh());
    return readFileSync(
      replace[path.join(module, ROOT_API, "documents", "skill_scenarios_approval_input.go")],
      "utf8"
    );
  };
  expect(placed({})).toMatch(/^type SkillScenariosApprovalRequestInput = ApprovalRequestInput$/m);
  expect(placed({ [documents]: moved, ...approvals })).toMatch(
    /^type SkillScenariosApprovalRequestInput = approvals\.ApprovalRequestInput$/m
  );
  expect(() => placed({ [documents]: moved })).toThrow(
    /approval-input glue.*ApprovalRequestInput.*it declares none/
  );
});

test("the parser plan refuses a document package that lacks a name of its glue", () => {
  const kept = `${CORE_API}/documentkit/artifacts.go`;
  const lines = KITS_LAYOUT[kept].filter((line) => !line.includes("ReplaceFieldsRefusal"));
  const module = plantedEnvoyModule({ ...DOCS_LAYOUT, ...KITS_LAYOUT, [kept]: lines }, fresh());
  expect(() => dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh())).toThrow(
    /glue of the packages below the split API.*ReplaceFieldsRefusal/
  );
});

test("the parser plan refuses split inputs that no API package declares", () => {
  const module = apiLayout(true, undefined, "none");
  expect(() => dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh())).toThrow(
    /api\/issues does not declare ClaimIssueInput as one struct: it declares none/
  );
});

test("the parser plan keeps the old request and input overlays with an unrelated core package", () => {
  const module = apiLayout(false);
  const { replace } = dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh());
  expect(path.basename(replace[path.join(module, ROOT_API, "skill_scenarios_glue.go")])).toBe(
    "dispatch-blocks-api-with-request.go"
  );
  expect(path.basename(replace[path.join(module, ROOT_API, "skill_scenarios_inputs.go")])).toBe(
    "dispatch-blocks-api-with-input-types.go"
  );
  expect(replace).not.toHaveProperty([
    path.join(module, ROOT_API, "skill_scenarios_upload_recovery.go"),
  ]);
  expect(
    Object.keys(replace).some((file) => path.dirname(file) === path.join(module, CORE_API))
  ).toBe(false);
});

test("the parser plan refuses split inputs with a core type declared only in a comment", () => {
  const module = apiLayout(true, "/*\ntype EditArtifactInput struct{}\n*/");
  expect(() => dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh())).toThrow(
    /input glue.*EditArtifactInput/
  );
});

test("the parser refuses partial or mixed ask-route ownership", () => {
  const list = 'func ParseAskListState(r *http.Request) (string, error) { return "all", nil }';
  const anchor =
    "func (s *Server) AnchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, error) { return model.AnchorPosition{}, nil }";
  const extractedList = 'func ListState(r *http.Request) (string, error) { return "all", nil }';
  const extractedAnchor =
    "func PositionOf(ctx context.Context, documents API, anchor *model.Anchor, place string, undated bool) (model.AnchorPosition, error) { return model.AnchorPosition{}, nil }";
  for (const declarations of [[list], [anchor], [], [list, list, anchor]]) {
    const module = apiLayout(true);
    const source = path.join(module, CORE_API, "server.go");
    const before = readFileSync(source, "utf8");
    writeFileSync(
      source,
      before.replace(`${list}\n`, "").replace(`${anchor}\n`, "") + declarations.join("\n")
    );
    expect(() => dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh())).toThrow(/ask-route glue/);
  }
  for (const declarations of [
    [extractedList],
    [extractedAnchor],
    [extractedList, extractedAnchor],
  ]) {
    const module = apiLayout(true);
    const routes = path.join(module, "internal/dispatch/asks/routes");
    mkdirSync(routes, { recursive: true });
    writeFileSync(
      path.join(routes, "list.go"),
      ["package routes", ...declarations.filter((line) => line === extractedList)].join("\n")
    );
    writeFileSync(
      path.join(module, "internal/dispatch/docs/position.go"),
      ["package docs", ...declarations.filter((line) => line === extractedAnchor)].join("\n")
    );
    expect(() => dispatchBlocksBuild(module, API_LAYOUT_COMMIT, fresh())).toThrow(/ask-route glue/);
  }
});

for (const layout of ["nested", "root"] as const) {
  test(`Go import prefixes decode the selected ${layout} module path and refuse control bytes`, () => {
    const root = fresh();
    const envoy = path.join(root, "packages/envoy");
    const module = layout === "nested" ? envoy : root;
    mkdirSync(envoy, { recursive: true });
    const metadata = path.join(module, "go.mod");
    const selectedPrefix =
      layout === "nested" ? "example.test/selected" : "example.test/selected/packages/envoy";
    writeFileSync(metadata, 'module "example.test/selected"\n\ngo 1.24.0\n');
    expect(envoyImportPrefix(envoy)).toBe(selectedPrefix);
    expect(templateEnvoyImportPrefix(root)).toBe(selectedPrefix);
    for (const control of ["\0", "\t", "\n", "\r", "\x1b", "\x7f", "\x85"]) {
      writeFileSync(
        metadata,
        `module ${JSON.stringify(`example.test/selected${control}injected`)}\n\ngo 1.24.0\n`
      );
      expect(() => envoyImportPrefix(envoy)).toThrow(/^Go module Path contains control bytes$/);
      expect(() => templateEnvoyImportPrefix(root)).toThrow(
        /^Go module Path contains control bytes$/
      );
    }
  });
}

for (const layout of ["nested", "root"] as const) {
  test(`Go import prefixes read a selected ${layout} module whose go.mod is a link out of its tree`, () => {
    const root = fresh();
    const envoy = path.join(root, "packages/envoy");
    const module = layout === "nested" ? envoy : root;
    mkdirSync(envoy, { recursive: true });
    const linked = path.join(fresh(), "go.mod");
    writeFileSync(linked, 'module "example.test/linked"\n\ngo 1.24.0\n');
    symlinkSync(linked, path.join(module, "go.mod"));
    const selectedPrefix =
      layout === "nested" ? "example.test/linked" : "example.test/linked/packages/envoy";
    expect(goModuleFile(envoy)).toBe(path.join(realpathSync(module), "go.mod"));
    expect(envoyImportPrefix(envoy)).toBe(selectedPrefix);
    expect(templateEnvoyImportPrefix(root)).toBe(selectedPrefix);
  });
}

const ORACLE_LAYOUTS = [
  {
    name: "old module",
    modulePath: ["github.com", "sjawhar", "envoy"].join("/"),
    moduleDirectory: "packages/envoy",
    packagePrefix: ["github.com", "sjawhar", "envoy"].join("/"),
  },
  {
    name: "root module",
    modulePath: "github.com/cybermonklabs/legion",
    moduleDirectory: ".",
    packagePrefix: "github.com/cybermonklabs/legion/packages/envoy",
  },
  {
    name: "differently named root module",
    modulePath: "example.invalid/parser-layout",
    moduleDirectory: ".",
    packagePrefix: "example.invalid/parser-layout/packages/envoy",
  },
] as const;

for (const layout of ORACLE_LAYOUTS) {
  for (const form of ["attributes", "ownType"] as const) {
    test(`ask-oracle overlays compile the selected ${layout.name} with ${form}`, () => {
      const root = fresh();
      const envoy = path.join(root, "packages/envoy");
      const module = path.join(root, layout.moduleDirectory);
      const dispatch = `${layout.packagePrefix}/internal/dispatch`;
      plantedEnvoyModule(
        {
          "internal/dispatch/pmdoc/oracle.go": [
            "package pmdoc",
            "",
            "type Node struct{ Type string; Attrs map[string]any }",
            'const BlockIDAttr = "id"',
            'func ParseRendering(markdown string) (*Node, error) { return &Node{Type: "ask", Attrs: map[string]any{BlockIDAttr: "a-selected", "markdown": markdown, "state": "open"}}, nil }',
            "func Walk(node *Node, visit func(*Node) bool) { visit(node) }",
            "func (node *Node) ID() string { return node.Attrs[BlockIDAttr].(string) }",
          ],
          "internal/dispatch/model/oracle.go": ["package model", "type Ask struct{ State string }"],
          "internal/dispatch/asks/oracle.go": ["package asks", "type Ask struct{ State string }"],
          "internal/dispatch/docs/oracle.go": [
            "package docs",
            "",
            `import (\n\t"${dispatch}/${form === "ownType" ? "asks" : "model"}"\n\t"${dispatch}/pmdoc"\n)`,
            ...(form === "ownType"
              ? [
                  "func keptAskState(ask asks.Ask, copied string) func(*pmdoc.Node) bool {",
                  '\treturn func(node *pmdoc.Node) bool { node.Attrs["state"] = ask.State + "|" + copied; return true }',
                  "}",
                  "func servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) {",
                  '\treturn &pmdoc.Node{Type: "served", Attrs: tree.Attrs}, true',
                  "}",
                ]
              : [
                  "func setAskServerAttributes(node *pmdoc.Node, ask model.Ask, copied string, kept bool) (changed, answered bool) {",
                  '\tnode.Attrs["state"] = ask.State + "|" + copied; return true, true',
                  "}",
                ]),
            "func documentBlocks(tree *pmdoc.Node) (string, []string, error) {",
            `\treturn ${JSON.stringify(`${layout.name}/${form}:`)} + tree.Type + ":" + tree.Attrs["markdown"].(string) + "|" + tree.Attrs["state"].(string), []string{tree.Type}, nil`,
            "}",
          ],
        },
        envoy
      );
      if (module !== envoy) {
        mkdirSync(module, { recursive: true });
        rmSync(path.join(envoy, "go.mod"));
      }
      writeFileSync(
        path.join(module, "go.mod"),
        [`module ${layout.modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
      );
      const restore = captureEnvironment(["GOWORK", "GOTOOLCHAIN", "GOPROXY", "GOSUMDB"]);
      try {
        process.env.GOWORK = "off";
        process.env.GOTOOLCHAIN = "local";
        process.env.GOPROXY = "off";
        process.env.GOSUMDB = "off";
        const oracle = buildAskOracle(envoy, path.join(fresh(), "ask-oracle"), form);
        const identity = goOutputSync(["version", "-m", oracle], { cwd: root });
        expect(identity).toContain(`\tpath\t${layout.packagePrefix}/cmd/ask-oracle\n`);
        const called = Bun.spawnSync([oracle], {
          env: { PATH: process.env.PATH },
          stdin: new TextEncoder().encode(
            JSON.stringify({
              Markdown: "selected tree",
              ID: "a-selected",
              Copied: "source.md",
              Ask: { State: "answered" },
            })
          ),
          stdout: "pipe",
          stderr: "pipe",
        });
        expect(called.exitCode, called.stderr.toString()).toBe(0);
        const answer = JSON.parse(called.stdout.toString());
        expect(answer.markdown).toBe(`${layout.name}/${form}:ask:selected tree|answered|source.md`);
        expect(answer.blocks).toEqual(["ask"]);
        if (form === "ownType")
          expect(answer.read.markdown).toBe(
            `${layout.name}/${form}:served:selected tree|answered|source.md`
          );
        else expect(answer).not.toHaveProperty("read");
        const wrong = Bun.spawnSync([oracle], {
          env: { PATH: process.env.PATH },
          stdin: new TextEncoder().encode("{"),
          stdout: "pipe",
          stderr: "pipe",
        });
        expect(wrong.exitCode).not.toBe(0);
        expect(wrong.stdout.toString()).toBe("");
        expect(() =>
          buildAskOracle(
            envoy,
            path.join(fresh(), "wrong-ask-oracle"),
            form === "attributes" ? "ownType" : "attributes"
          )
        ).toThrow(
          form === "attributes" ? "undefined: keptAskState" : "undefined: setAskServerAttributes"
        );
      } finally {
        restore();
      }
    });
  }
}

const PINNED_SERVED_COMMIT = "36267ca7f326fe9dc622d65c27a76e24c028df27";

const BUN_CHECKOUT = path.resolve(import.meta.dir, "../../../../bazel/tools/bun-checkout.sh");

function servedShellFixture() {
  const directory = fresh();
  const checkout = path.join(directory, "checkout");
  const plugin = path.join(checkout, "packages/pi-legion");
  const scripts = path.join(plugin, "scripts/skill-scenarios");
  const install = path.join(directory, "install");
  const installed = path.join(install, "packages/pi-legion/node_modules/layout-probe");
  mkdirSync(scripts, { recursive: true });
  mkdirSync(installed, { recursive: true });
  writeFileSync(path.join(plugin, "package.json"), '{"type":"module"}\n');
  writeFileSync(
    path.join(installed, "package.json"),
    '{"name":"layout-probe","type":"module","exports":"./index.js"}\n'
  );
  writeFileSync(
    path.join(installed, "index.js"),
    [
      'import { mkdirSync, writeFileSync } from "node:fs";',
      'import path from "node:path";',
      "export function plan(out, name) {",
      '  const build = path.join(out, name, "layout-probe.build");',
      '  mkdirSync(path.join(build, "files"), { recursive: true });',
      '  writeFileSync(path.join(build, "overlay.json"), \'{"Replace":{}}\');',
      '  writeFileSync(path.join(build, "args"), "-trimpath\\n-buildvcs=false\\n./cmd/layout-probe\\n");',
      "}",
      "",
    ].join("\n")
  );
  writeFileSync(
    path.join(scripts, "served-parsers.ts"),
    [
      'import { plan } from "layout-probe";',
      "const [out, ...entries] = process.argv.slice(2);",
      'for (const entry of entries) plan(out, entry.split("=")[0]);',
      "",
    ].join("\n")
  );
  const archive = path.join(install, "install.tar");
  const archived = spawnWithin(
    { part: "archiving the shell fixture's declared Bun member", boundMs: 60_000 },
    ["tar", "-cf", archive, "-C", install, "packages/pi-legion/node_modules"],
    { env: { PATH: process.env.PATH } }
  );
  expect(archived.exitCode, archived.stderr.toString()).toBe(0);
  writeFileSync(path.join(install, "members.txt"), "packages/pi-legion/node_modules\n");
  writeFileSync(path.join(install, "workspaces.txt"), "packages/pi-legion\n");
  const proxy = path.join(directory, "proxy");
  mkdirSync(proxy);
  const go = Bun.which("go");
  if (go === null) throw new Error("the served parser fixture needs Go");
  const listing = () => {
    const files = path.join(directory, "files");
    writeFileSync(files, `${readdirSync(checkout).join("\n")}\n`);
    return files;
  };
  return {
    checkout,
    built: path.join(checkout, "built"),
    plan(...entries: string[]) {
      return spawnWithin(
        { part: "running the served parsers' plan action", boundMs: 60_000 },
        [
          "bash",
          path.join(import.meta.dir, "served-parsers.sh"),
          process.execPath,
          BUN_CHECKOUT,
          archive,
          go,
          "plan",
          listing(),
          ...entries,
        ],
        { cwd: checkout, env: { PATH: process.env.PATH } }
      );
    },
    build(...entries: string[]) {
      return spawnWithin(
        { part: "running the served parsers' build action", boundMs: 60_000 },
        [
          "bash",
          path.join(import.meta.dir, "served-parsers-build.sh"),
          go,
          proxy,
          "plan",
          "built",
          listing(),
          "",
          "",
          ...entries,
        ],
        { cwd: checkout, env: { PATH: process.env.PATH } }
      );
    },
  };
}

function plantedShellModule(directory: string, modulePath: string, identity: string): void {
  const main = path.join(directory, "cmd/layout-probe");
  mkdirSync(main, { recursive: true });
  writeFileSync(
    path.join(directory, "go.mod"),
    [`module ${modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
  );
  writeFileSync(path.join(directory, "go.sum"), "");
  writeFileSync(
    path.join(main, "main.go"),
    ["package main", `func main() { println(${JSON.stringify(identity)}) }`, ""].join("\n")
  );
}

for (const layout of [
  {
    name: "old workspace",
    moduleDirectory: "packages/envoy",
    modulePath: "example.invalid/old-envoy",
    packagePath: "example.invalid/old-envoy/cmd/layout-probe",
  },
  {
    name: "root module",
    moduleDirectory: ".",
    modulePath: "example.invalid/root",
    packagePath: "example.invalid/root/packages/envoy/cmd/layout-probe",
  },
] as const) {
  test(`the served parser repository action builds the ${layout.name}`, () => {
    const fixture = servedShellFixture();
    const envoy = path.join(fixture.checkout, "packages/envoy");
    plantedShellModule(envoy, layout.modulePath, layout.name);
    if (layout.moduleDirectory === ".") {
      rmSync(path.join(envoy, "go.mod"));
      writeFileSync(
        path.join(fixture.checkout, "go.mod"),
        [`module ${layout.modulePath}`, ...GO_MOD.slice(1), ""].join("\n")
      );
    } else {
      writeFileSync(
        path.join(fixture.checkout, "go.work"),
        [...GO_MOD.slice(2), "", "use ./packages/envoy", ""].join("\n")
      );
    }
    const planned = fixture.plan("repository");
    expect(planned.exitCode, planned.stderr.toString()).toBe(0);
    const result = fixture.build("repository=");
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    const binary = path.join(fixture.built, "repository/layout-probe");
    const identity = goOutputSync(["version", "-m", binary], { cwd: fixture.checkout });
    expect(identity).toContain(`\tpath\t${layout.packagePath}\n`);
    const called = spawnWithin(
      { part: "running the selected layout's Go binary", boundMs: 60_000 },
      [binary],
      { env: { PATH: process.env.PATH } }
    );
    expect(called.exitCode, called.stderr.toString()).toBe(0);
    expect(called.stdout.toString()).toBe("");
    expect(called.stderr.toString()).toBe(`${layout.name}\n`);
  });
}

test("the served parser repository action refuses a present broken workspace", () => {
  const fixture = servedShellFixture();
  plantedShellModule(
    path.join(fixture.checkout, "packages/envoy"),
    "example.invalid/old-envoy",
    "old workspace"
  );
  writeFileSync(
    path.join(fixture.checkout, "go.work"),
    [...GO_MOD.slice(2), "", "use ./missing-module", ""].join("\n")
  );
  const planned = fixture.plan("repository");
  expect(planned.exitCode, planned.stderr.toString()).toBe(0);
  const result = fixture.build("repository=");
  expect(result.exitCode).toBe(1);
  expect(existsSync(path.join(fixture.built, "repository/layout-probe"))).toBe(false);
});

test("the served parser action builds matching historical module bytes without a workspace", () => {
  const fixture = servedShellFixture();
  const source = path.join(fresh(), "source");
  const envoy = path.join(source, "packages/envoy");
  plantedShellModule(envoy, "example.invalid/served-envoy", "served module");
  const pinned = fresh();
  for (const file of ["go.mod", "go.sum"])
    writeFileSync(path.join(pinned, file), readFileSync(path.join(envoy, file)));
  writeFileSync(
    path.join(fixture.checkout, "go.work"),
    [...GO_MOD.slice(2), "", "use ./missing-module", ""].join("\n")
  );
  const planned = fixture.plan(`${PINNED_SERVED_COMMIT}=${source}=${pinned}`);
  expect(planned.exitCode, planned.stderr.toString()).toBe(0);
  const result = fixture.build(`${PINNED_SERVED_COMMIT}=${source}`);
  expect(result.exitCode, result.stderr.toString()).toBe(0);
  const binary = path.join(fixture.built, PINNED_SERVED_COMMIT, "layout-probe");
  const called = spawnWithin(
    { part: "running the selected served module's Go binary", boundMs: 60_000 },
    [binary],
    { env: { PATH: process.env.PATH } }
  );
  expect(called.exitCode, called.stderr.toString()).toBe(0);
  expect(called.stderr.toString()).toBe("served module\n");
});

for (const mismatched of ["go.mod", "go.sum"]) {
  test(`served parser plans refuse changed historical ${mismatched} bytes`, () => {
    const fixture = servedShellFixture();
    const source = path.join(fresh(), "source");
    const envoy = path.join(source, "packages/envoy");
    plantedShellModule(envoy, "example.invalid/served-envoy", "served module");
    const pinned = fresh();
    for (const file of ["go.mod", "go.sum"])
      writeFileSync(path.join(pinned, file), readFileSync(path.join(envoy, file)));
    writeFileSync(
      path.join(pinned, mismatched),
      `${readFileSync(path.join(envoy, mismatched), "utf8")}\n`
    );
    const result = fixture.plan(`${PINNED_SERVED_COMMIT}=${source}=${pinned}`);
    expect(result.exitCode).toBe(1);
    expect(result.stdout.toString()).toBe("");
    expect(readdirSync(path.join(fixture.checkout, "plan"))).toEqual([]);
  });
}
