# CLAUDE.md — working agreement for this repo

This file is the source of truth for how code is written here. Read it before making changes.
It applies to AI agents and humans alike. `AGENTS.md` is a symlink to this file.

## Purpose

`vault-solver` is a Go service that monitors a configured selection of **Symbiotic vaults** and runs a
pluggable **solver** strategy against them. A "solver" is an off-chain integration with some external
protocol that sources or prices liquidity on top of a Symbiotic vault adapter.

The first implementation is the **3F (Grunt) Bridge Facilitator**. The repository is explicitly
structured so additional integrations — **RFQ, Redstone/OEV, and others** — can be added *without
touching the generic framework*. Keeping that boundary clean is the single most important design goal.

See the per-solver plans under `docs/` (`docs/3F-PLAN.md`, `docs/RFQ-PLAN.md`) for the architecture,
decisions, and the live TODO lists (§10).

## The modularity rule (most important)

Two layers, and code lives in exactly one:

- **Generic framework** (integration-agnostic, shared by every solver):
  `internal/{config,chain,signer,txmanager,solver,observability,version}` and `cmd/`.
  Nothing here may know about 3F, RFQ, Redstone, or any specific protocol.
- **Integration packages** (fully self-contained): `internal/solvers/<name>/`
  (today `bridgefacilitator/`). All protocol-specific logic, types, ABIs usage, pricing, and config
  live here.

**Shared protocol code** used by ≥2 solvers lives in its own shared package or generated binding — e.g.
Morpho's math in `internal/morpho/`, generated Morpho GraphQL bindings in `api/morphographql`, or neutral
contract bindings like `api/bindings/liquidlane/adapter` / `api/bindings/erc4626` (shared by redstone-oev +
rfq). Hand-written domain adapters stay inside the solver that owns the workflow unless a second solver
actually reuses them. Neutral, protocol-agnostic helpers (config parsing, etc.) live in their own small
helper package — `internal/parse`.

To add a new integration (e.g. `rfq`):
1. Create `internal/solvers/rfq/` implementing `solver.Solver` (`Name()`, `Run(ctx)`), with a
   `Factory(raw yaml.Node, deps solver.Deps) (Solver, error)`.
2. Self-register in `init()` via `solver.Register(Name, factory)`; blank-import the package from `main`.
3. Put generated bindings under `api/bindings/<name>/...` (the existing 3F bindings are under
   `api/bindings/3f/`; shared Symbiotic core stays in `api/bindings/vaultv2/`).
4. Decode your own config from the deferred `solvers[].config` YAML node — no framework edits.

If you find yourself adding an `if integration == "3f"` branch or a protocol-specific field in the
generic layer, stop — the abstraction is wrong. Generalize the mechanism instead of special-casing.

## Configuration: always file-driven

- **All configuration comes from the YAML config file** (and, at runtime, from the upstream API).
  Do not hardcode addresses, URLs, chain IDs, rates, intervals, or limits in Go. The bot is started
  with `run --config <path>`; there is no other source of operational config.
- Config lists solvers under `solvers:` (one or more, at most one per type). The generic layer decodes
  only `chain`, `signer`, `txManager`, `observability`, and each `solvers[].name`, and keeps each
  `solvers[].config` as an opaque `yaml.Node` (two-stage decode); each solver decodes that node into
  its own typed, **validated** struct in `parseConfig`. All solvers run in one process and share the
  chain client, signer, and the single nonce-serialized `txManager` — which is why multiple solvers on
  one EOA never race on nonces.
- **Prefer values from the upstream source over constants.** When the 3F API (or any integration's
  source of truth) provides a value — e.g. the EIP-712 domain `name`/`version`/`chainId` — read it
  from there; use an in-code constant only as a *fallback* when the source omits it, and say so.
- Non-secret env interpolation (`${VAR}`) into the YAML is supported via `os.ExpandEnv`. **Secrets are
  never interpolated into the config struct.** They are referenced by env-var *name* (`keyEnv`,
  `passphraseEnv`, `apiKeyEnv`) and read with `os.Getenv` at point of use, so dumping/logging config
  can never leak them. New secret-bearing config must follow the same `*Env` indirection.

## Go style (modern Go 1.27)

- Toolchain is pinned: module declares `go 1.27`, builds run `GOTOOLCHAIN=go1.27.5`. Match it.
- **Errors:** use `github.com/go-errors/errors` — `errors.Errorf("...: %w", err)` (NOT `fmt.Errorf`;
  `forbidigo` enforces this) and `errors.New` for sentinels. Wrap with `%w` and add context at each
  boundary; compare with `errors.Is`/`errors.As`. Return errors, don't log-and-continue silently —
  a swallowed error is a bug. `panic` only for genuine programmer errors (e.g. a `mustPack` of a
  static, known-good ABI call), never for runtime/IO failures.
- **Logging:** `logr.Logger` everywhere (backed by zap, wired only in `main`). Info level for
  operational events; `V(1)` for debug detail. Structured key/values, not formatted strings. Every line
  names the integration it serves: with one configured solver `main` stamps the root logger with
  `solver=<name>` (shared components such as `txmanager` included); with several, each solver's
  `deps.Log` is stamped instead and the txmanager stamps each request's lifecycle logs from
  `Request.Solver` (set it to the package `Name` at every `txmanager.Request{}` site) plus `label`.
  Each solver also uses `deps.Log.WithName(Name)`. The Sentry sink tags events with
  `solver`, `logger` and `label`, puts the logged error in the title, and groups on (solver, message),
  so `log.Error` lines only for conditions that should page; expected skips go to `V(1)`.
  Where a context cancel (shutdown, reconnect, client disconnect) leaves nothing half done, log with
  `observability.ErrorUnlessCanceled` so the cancel drops to `V(1)` while deadlines stay at Error.
  A failure that a loop retries on its next attempt (a poll, a refresh, a reconnect) goes through
  that operation's `observability.Retries`: `Fail` logs at Info until the operation has failed
  consecutively for two minutes, then once at Error; `Ok` on success ends the streak. Call `Ok` only
  after an attempt that really succeeded, never for a pass that had nothing to do. Where one
  iteration mixes such reads with one-shot work, mark the reads with `observability.Retryable` and
  log the result with `Observe`. Per-target reads use `observability.KeyedRetries`; set `Interval`
  for loops slower than about a minute.
  Never route one-shot errors (a fill, a broadcast, a reorg) through it: those reach Sentry every time.
  **Log through `observability.Log(ctx)` wherever a context is in hand** — the context stores the
  *base* logger and `Log` returns it stamped with the current span's `trace_id`/`span_id`, memoised
  per span. To narrow the logger for a scope, store it with
  `observability.WithLogger(ctx, log.WithValues(...))` and pass that context down. Never store an
  already trace-stamped logger: `Log` stamps at retrieval, so storing a stamped one duplicates the
  keys and pins the wrong `span_id`.
- **Rejections name the exact failed condition (required, every solver, native and Merkle).** Every
  quote decline, fill skip and order failure must log, and carry in its decline reason or returned
  error, the check that failed and the values it compared (e.g. `fill output 167384002691 is below
  required amount out 167384002692`). Never collapse distinct conditions into a generic message
  ("not available", "no viable strategy", "not fillable"), and never return `(nil, nil)` from a
  decision function to mean "rejected": return an error or reason that says why. The shared
  LiquidLane solvers record their declines on `strategies.DecisionTrace`, which is debug-only; a
  caller left without a solution wraps its trace with `RecordDeclines` and puts the last decline in
  its reason, so the cause reaches production logs with debug off. A contract revert is part of the
  reason: every `eth_call`, gas estimate, simulation or failed multicall sub-call that reverts must
  be decoded before it is logged or returned, so the reason reads `InvalidDiscount()` or
  `"ERC20: insufficient allowance"`, never a bare `execution reverted`. Pass the error through a
  `chain.RevertDecoder` built from the integration's contracts (`liquidlane.RevertDecoder(...)` for
  the LiquidLane solvers). `chain.RevertData` extracts the payload from an RPC error; a failed
  multicall sub-call's `ReturnData` goes to `Describe`. Set `AllowFailure` on sub-calls whose revert
  matters: Multicall3 replaces a required sub-call's revert with `Multicall3: call failed`.
- **Tracing:** spans are started at I/O boundaries, loop ticks, and pipeline stages through
  `observability.NewTracer`. End every span from a `defer` over a named error return, and record
  expected skips with `observability.Decline` plus `end(nil)` rather than an error status. Span names,
  attribute keys, and the linking rules live in `docs/TRACING-PLAN.md`.
- **Context:** thread `context.Context` through all I/O (RPC, HTTP, tx). Respect cancellation; never
  `context.Background()` deep in a call path.
- **Concurrency:** shared on-chain sending goes through the single `txmanager` (nonce-serialized) —
  solvers build calldata and submit a request, they never send transactions directly and never race
  on nonces. Document the goroutine/locking model of any new shared state (see the `apiClient`
  "single Run goroutine" note).
- Keep functions at one altitude, prefer small pure helpers (they're the easily-tested seams),
  table-driven tests, and accept interfaces / return concrete types. Run `golangci-lint` (below) and
  fix findings rather than suppressing them; a `//nolint` must be specific and carry an explanation
  (`nolintlint` requires both) — and is a last resort, not a shortcut.

## Testing, linting, formatting — required for every change

Nothing merges red. Before considering a change done, all of these must pass:

```
GOTOOLCHAIN=go1.27.5 golangci-lint run --fix   # make format — formats + lints + autofixes
GOTOOLCHAIN=go1.27.5 go build ./...
GOTOOLCHAIN=go1.27.5 go test -race -cover ./...  # make test
GOTOOLCHAIN=go1.27.5 golangci-lint run            # make lint — must report 0 issues
```

- **Unit-test all new logic.** Pure logic (pricing/sizing, EIP-712 digests, config parsing/validation)
  must have table-driven tests. EIP-712 signing has golden + `apitypes` parity tests — keep them green
  and extend them when you touch the digest. HTTP/on-chain paths should be tested against an
  `httptest` server / a simulated or forked chain backend.
- Generated code (`api/bindings/**`, `api/threef`, `api/rfqbackend`) is committed for hermetic builds;
  regenerate via the `make` targets, never hand-edit (see **Code generation** below).

## Code generation: vendor the source, then generate

We never hand-write the boilerplate for talking to a contract or a third-party HTTP API. Instead we
**vendor the upstream interface artifact into the repo and generate typed Go from it.** This keeps the
bot's view of an external surface honest (it comes from the source of truth, not a hand-transcription
that silently drifts), keeps the build hermetic (generated code is committed, so a clean checkout
builds with no network/toolchain surprises), and turns an upstream change into a reviewable diff.

Three instances of the same pattern — **vendor → generate → commit, regenerated only via `make`:**

- **Contract bindings (ABI → abigen).** Vendor the ABI JSON under `api/abi/` (from a `forge build`
  out-dir; `make refresh-abi` extracts `.abi` from the build artifacts of `ABIS`/`CORE_MIRROR_ABIS`),
  then `make bindings` runs `abigen` per contract into `api/bindings/<group>/` (one package per leaf
  dir so shared ABI structs don't collide). Leaf contracts use **abigen `--v2`** (`BINDINGS_V2`): it
  emits typed, backend-free `PackXxx(args) []byte` / `UnpackXxx(data) (T, error)` helpers, and the
  on-chain read paths build their Multicall3 sub-calls and decode the returns through those — so a
  renamed method or changed signature in a refreshed ABI breaks the build at the call site instead of
  panicking at runtime. **Never reintroduce stringly-typed `abi.Pack("method", …)`/`abi.Unpack` in
  solver code** — use the generated `Pack`/`Unpack` (or `TryPack` for the error-returning variant).
  Multicall3 is v2 like every other binding: `chain.Multicall` builds its sub-calls with the generated
  `PackAggregate3`/`UnpackAggregate3` pure helpers and does its own `eth_call`. An ABI that can't be
  sourced from a build (e.g.
  Multicall3, or a minimal hand-pruned `UniversalDelegator` whose full ABI has an abigen-hostile
  overload) is hand-vendored into `api/abi/` with a comment saying why — still generated from, never
  hand-bound.
- **API clients (OpenAPI spec → openapi-generator).** Vendor the spec under `openapi/` (`make
  refresh-*-openapi` pulls it), then `make refresh-{3f,rfq}-client` runs the **Java openapi-generator**
  (via `hack/openapi-generator-cli.sh`, which downloads the pinned jar on demand — needs a JRE) into
  `api/<client>/`. `OPENAPI_GENERATOR_VERSION` is pinned and is the **floor**: it must ingest the spec
  (e.g. 7.12.0 for an OpenAPI 3.1 spec with numeric `exclusiveMinimum` / `type:[…,null]` unions, which
  `oapi-codegen`/kin-openapi and `ogen` reject). The recipe strips the generator's non-package cruft
  (its `go.mod`/docs/test/etc.), keeping only the Go client so it joins the main module.
- **Internal API surfaces get their own client.** The RFQ backend serves discount listing/resolution on `/api-internal/v1` and publishes that document from the public prefix, so it is vendored (`make refresh-rfq-internal-openapi`) and generated separately (`make refresh-rfq-internal-client` → `api/rfqbackendinternal`). Generate from the surface's own spec rather than rewriting paths at runtime: the client then addresses the real endpoints, and the spec is drift-checked like any other.
- **GraphQL clients (schema SDL + operations → genqlient).** Vendor the upstream schema SDL under
  `api/graphql/<name>/` (`make refresh-morpho-graphql-schema` pulls Morpho's live schema), keep named
  operation documents under `operations/`, then `make refresh-morpho-graphql-client` runs pinned
  `genqlient` into `api/<client>/` and emits `operations.json` for review/safelisting. The generated package
  is the shared binding; hand-written adapters that parse generated response types into domain types live in
  the owning integration until reuse proves they belong elsewhere.

**Every new integration registers its schema for drift detection.** `hack/schema-sources.json` is the
registry of every vendored contract-of-record; `hack/check-schema-drift.py` diffs each entry against its
live source daily in CI (`.github/workflows/schema-drift.yml`) and **fails when a schema file under
`openapi/` or `api/graphql/*/schema.graphql` is not registered**, so a new integration cannot silently
escape monitoring. When you vendor a schema, in the same change: add the `make refresh-<name>-openapi`
(or `-schema`) target that pulls it, add the `make refresh-<name>-client` target that generates from it,
and add a manifest entry naming the live `url`, the `fetch` mode (`json`, `scalar-html`, `docusaurus-html`, `graphql`,
`text`), and the `refresh` command to run when it drifts. Use `mode: "manual"` when there is no public
endpoint to diff (RedStone's zod, shared privately); the checker skips those but keeps them listed so the
gap is recorded rather than rediscovered. When the vendored copy is knowingly out of step with its live
source (it tracks an upstream branch that is not deployed yet), add `expectedDrift: {reason, liveDigest}` to the
entry; `liveDigest` comes from `python3 hack/check-schema-drift.py --digest <name>`. Only that exact live
state is silenced: any change upstream, or the copies matching again, reports drift so the entry is revisited.
Spec URLs live in the `Makefile` as `?=` variables so they can be overridden per environment.

**Generated clients are deliberately tolerant of upstream drift**, because a third-party API adding or
removing a field must not blank a whole feed (3F dropping `cadence` from one nested schema stopped the
auction feed entirely). `OPENAPI_TOLERANT_PROPS` passes `disallowAdditionalPropertiesIfNotPresent=false`
(unknown fields are kept in `AdditionalProperties` instead of erroring). `enumUnknownDefaultCase` stays
off: it would replace an unknown enum value with a placeholder and hide the real value from the
"unknown status" errors that reveal a rename. The generator has no flag for the other case —
a required property upstream has since removed — so `hack/openapi-relax-client.py` strips those checks
after generation (and the strict decoder from the few schemas that declare `additionalProperties: false`,
which the flag does not reach); it runs automatically from the `make` recipes and fails if the generator's
template text stops matching. It deliberately leaves `oneOf`/`anyOf` variants strict, because the
generator discriminates between them by seeing which variant fails to decode.
The flip side: a required scalar the upstream drops now decodes as `""` or `0` instead of failing, and the
generated `Get*Ok()` accessors cannot tell (they only report absence for optional and nullable fields).
Code that acts on a required field must validate it where it is read and log at error when it is
missing, the way the 3F offer reconcile and the RFQ order status reconcile do.
Tolerance is not a substitute for noticing: the daily drift check is what surfaces the change, and a
source that cannot be fetched counts as drift rather than a skipped check.

Rules for every generated surface: the vendored artifact (ABI/spec/schema) is the **contract of record** — when upstream changes,
re-vendor + regenerate in the same change rather than patching generated Go. The integration code wraps
the generated client/binding behind a thin adapter so generated types (nullable pointers, response
wrappers) stay contained at the boundary and don't leak into solver logic. Reach for this pattern
**whenever a new integration needs to call a contract or a typed HTTP API** — add the `make` target and
commit the generated output; don't hand-roll request/response structs or `abi.Pack` calls.

## Security

Write defensively; this bot holds a signing key and moves funds.

- **Never commit or log secrets.** Private keys / API keys come from env-var-named config fields and
  are read at point of use. `.gitignore` and `.dockerignore` exclude `.env*`, `*.local.*`, key files —
  keep it that way. The only place a secret may appear in logs is a deliberate `V(1)` debug line, and
  that must be documented as such (and disabled for production).
- **Validate all external input** — config, API responses, and on-chain reads. Treat nullable API
  fields as nullable (the generated types use pointers for a reason); never deref without a nil check.
  Bound anything that drives funds (per-request / sleeve / concurrency caps) and fail closed.
- **Keys stay behind the `Signer` interface** so a KMS/remote signer can replace the local key without
  touching call sites. The offer-signing key and the tx-sending EOA are distinct roles.
- Honor protocol/API quirks already encoded here (e.g. the 3F API requires **lowercase** address
  strings; the EIP-712 domain pins `chainId = 1`). Don't regress them.
- Build/ship the hardened image: `CGO_ENABLED=0` static binary on **distroless nonroot** (`deploy/`).
  No shell, no root, minimal surface.
- Prefer the standard library and already-vendored deps; adding a dependency is a deliberate decision
  (supply-chain surface). Run `make tidy` and keep `go.sum` honest.

## Commits — semantic titles

Commit titles follow [Conventional Commits](https://www.conventionalcommits.org):
`type(scope): summary`.

- **type** — one of `feat`, `fix`, `refactor`, `docs`, `test`, `chore`, `build`, `ci`, `perf`.
- **scope** — the area touched, lowercase: the solver or subsystem (`rfq`, `3f`, `oev`,
  `strategy`, `config`, `deps`, `bindings`, …). Optional but preferred.
- **summary** — imperative mood, lowercase, no trailing period
  (`feat(rfq): route quotes through pluggable strategies`, `fix(3f): bound 3F API calls with an HTTP timeout`).
- Breaking changes: append `!` after the scope (`refactor(rfq)!: …`) and explain the break in the body.
- Keep the title under ~72 chars; put detail, rationale, and any plan-sync note in the body.

## Branches and pull requests

- **Open PRs against `stage`**, the default branch. A branch stacked on another feature branch may target
  that branch instead.
- **`main` only receives `stage`**, through the promotion PR opened by the `sync-stage` workflow
  (Actions → sync-stage → Run workflow). A push to `main` deploys to production.
- **Never open a PR with `main` as the head.** Merged head branches are auto-deleted and only the
  default branch is exempt, so merging one deletes `main`.

## Keep the docs in sync — required

Two audiences, two docs, kept current **in the same change** as the code:

**Plans** (`docs/*-PLAN.md`, plus the cross-cutting `docs/strategy-plan.md` and `docs/TRACING-PLAN.md`)
are the source of truth
for **internal architecture, design decisions, and the live TODO list** — write for a future
maintainer.

- **Whenever you change the high-level architecture or a design decision** — a new layer or boundary,
  a changed data flow, a new/removed integration, an interface or external-contract change, a
  deliberate deviation from an upstream reference — **update the relevant plan in the same change.**
- **Whenever the TODO work changes** — an item is started, finished, dropped, or added — **update the
  TODO list (§10 of the relevant solver plan)** so it always reflects reality.
- A code change that alters architecture/design but leaves a plan stale is **incomplete**.

**README** (`README.md`) is the **external, user-facing** entry point — write for an operator or
integrator running the bot, not a maintainer of it. Keep internal design out of it; keep runtime and
integration surface in it.

- **Whenever you change something a user observes or configures** — a new or renamed CLI flag or
  subcommand, a config knob or its default, a new/removed solver or a change to what a solver does, a
  new strategy or integration surface, quickstart/build/run steps, or requirements — **update the
  README in the same change.**
- A user-facing change (flag, config field, solver capability) that lands without a README update is
  **incomplete**.

If a change is purely internal (a bug fix or refactor with no design impact and nothing a user
observes), neither doc needs an update — use judgement, but err toward recording anything a future
reader or operator would be surprised to discover.

## Quick reference

- Run gate: `make format && make test && make lint && go build ./...`
- Add an integration: new `internal/solvers/<name>/` + `solver.Register` in `init()` + bindings under
  `api/bindings/<name>/` + a `solvers[]` entry. No framework changes.
- Config is king: if it varies by deployment, it belongs in the YAML, not in code.
- Keep the docs current in the same change: architecture/design or TODO changes update `docs/*-PLAN.md`;
  user-facing changes (CLI flags, config knobs, solver/strategy capabilities) update `README.md`.
- Commit titles are Conventional Commits: `type(scope): imperative summary` (e.g. `feat(rfq): …`).

## Merkle runtime

Merkle integrations use the independently versioned SDK transaction manager shared
with merkle-executor. Native integrations keep `internal/txmanager` and its existing
behavior. Hosts explicitly start the transaction lifecycle selected by the solver.
Each solver process is configured with its own signer as a trusted deployment assumption.
Merkle planning and signing share `txManager.maxGas`; SDK state remains in RAM only.
