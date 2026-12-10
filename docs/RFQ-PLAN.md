# vault-solver — RFQ Filler solver (plan)

Porting the TypeScript `@symbiotic/rfq-filler` into `vault-solver` as the **`rfq`** solver, following
the framework boundary and conventions in [`../CLAUDE.md`](../CLAUDE.md). 

---

## 1. What the filler does

The RFQ filler is the externally-owned **solver/executor** for Symbiotic RFQ. Unlike the 3F solver
(poll-only, outbound), it is a **request/response server + an order-filling poller**. It is
**poll-only** for order discovery — matching the refactored TS filler, which dropped the `/notify`
push path; orders are found exclusively by polling the backend.

- **HTTP server** — `POST /quote` (backend fans out a swap request carrying the candidate per-adapter
  inventory snapshot in `adapters[]`; the filler prices it, applies a discount, selects the best
  adapter legs, and returns an `amountOut`), `GET /health`, and
  the code-first OpenAPI surface (`/openapi.json`, `/openapi.yaml`, `/docs`). `/quote` validates
  `x-rfq-shared-secret` unless `backendSharedSecretEnv` is set to `"internal"` for a private listener.
  There is **no `/notify` endpoint**.
- **Poller** — every `pollInterval`, `GET /orders?filler=<executor>&orderStatus=open` from the
  backend, then drives each order through `queued → submitting → submitted → {filled|expired|failed}`.
- **Execution** — builds `Executor.fill(Order, protocolSig, Swap[], DiscountSwapInput[], bytes)` and
  sends it; `Reactor` validates and funds the input arrays, then calls `Executor.execute()`.
  Native mode leaves the `Call[]` payload empty because deployed native Executors
  execute the direct and discounted input arrays. Merkle mode separately encodes
  recipe calls for the generic-call Executor. Both then permit Reactor to collect outputs.
  Each input carries its funding **adapter** address. The Executor has one full `fill` entrypoint.
- **State** — in-memory only: `orders` (state machine) and `attempts`.

The `/quote` request inventory (`adapters[]`) still matches the TS `solverQuoteRequestSchema`, but the
solver maps that boundary shape into the shared LiquidLane terms from
[`LIQUIDLANE-CONVENTIONS.md`](LIQUIDLANE-CONVENTIONS.md): `Inventory` is
`adapter + tokenIn + tokenOut + maxAssets + discount` (the discount the adapter takes off the entry's
payout), and RFQ's external `asset` field is the shared `tokenOut`. Pricing leg types are **direct** (`discountId == null`, public adapter rate) and
**discount** (`discountId != null`, a signature-gated private rate negotiated off-chain via the backend
`/discounts` flow). Both are in scope for full parity — discount legs are built in **P3** (§4), after
the direct path is solid; they are sequenced last, not dropped.

All supported `/quote` requests use the backend snapshot: every entry requires
`price` (the undiscounted `1e18` oracle price), `tokenInDecimals`, capacity, discount
and observation block. `asset` / `assetDecimals` describe the payout token; there
are no payout aliases or backend account/recipe hints. Native inventories must
explicitly carry precision `1000000`; connector precision remains `100000000`.
The vendored discount API reports precision in listing and resolution outside the
signed terms; listing retains `collateral` / `collateralDecimals` for payout metadata.

The parser resolves account and recipe identities directly into typed inventory from
the verified startup cache, including statically committed RWA swap permissions,
without quote-time RPC or HTTP reads. The wire request remains unchanged; no identity
strings or repeated route checks are needed after this lookup. Merkle routes must match a unique configured recipe; ambiguous
routes are declined. Award selection uses the same resolver before fresh fill validation.
The backend emits one conservative capacity per connector/discount, taking the lowest
of the requesting solver's applicable recipe alternatives, including zero. It suppresses
connector capacity after a failed recipe read. Configured native adapters resolve their
account metadata at startup even in quote-only mode. Native discount solvers without
an adapter list discover accounts from the discount listing before serving and refresh
new accounts every `pollIntervalMs`, including in quote-only mode. The Run-owned
discovery loop publishes immutable cache maps under an RWMutex; request goroutines
only read them. Invalid discovered metadata skips only its adapter; valid siblings
are cached and unresolved accounts retry next poll. Known identities persist across
refresh failures. Initial infrastructure failures abort startup; later failures retain
the last cache. Configured-adapter startup remains strict. The backend client supports concurrent
execution and discovery requests without mutable per-request state.

The quote stage allocates advertised capacity after shared account/asset reservations
and preserves both contract floors. For Merkle quotes, both default and webhook
decisions must cover the full input within each connector leg’s capacity. Backend pricing
failure excludes that entry;
missing pricing metadata is malformed. Native external, native discounted and connector
discounted quotes have no RPC reader or quote-triggered metadata warming. Native
routes validate payout asset and decimals against cached chain metadata. Unsigned
connector quotes remain unsupported. Fill planning re-reads state and simulates
execution. Deploy the compatibility backend first: it retries only an exact
old-solver rejection of added native snapshot fields. The new solver requires
explicit native precision in quotes, discovery and discount resolution and does
not infer it from an old backend. Removed staged route hints are not reintroduced.
Activate Merkle routes only after the compatible backend and solver are running.

---

## 2. How it maps onto the framework

A new self-contained `internal/solvers/rfq/` implementing `solver.Solver` — no framework edits
(CLAUDE.md modularity rule). The generic layer is reused as-is:

- **`Run(ctx)`** starts the RFQ **HTTP listener** (`/quote` + `/health` + OpenAPI) *and* the poll
  loop, blocking until ctx cancels. The HTTP server is an RFQ-specific concern and lives in the RFQ
  package; the framework's observability server (`:9090`, metrics/health/ready) stays separate.
- **OpenAPI is code-first via Huma**: the request/response structs in `apitypes.go` carry validation
  tags (`enum`/`pattern`/`minimum`/`maximum`/`format:"uuid"`, …) that drive *both* inbound validation
  *and* the generated OpenAPI 3.1 spec served at `/openapi.json` + `/docs`. A schema violation returns
  **422** (Huma/RFC 9457), where the TS Hono/Zod filler returns 400 — same reject, different status
  code; this is the one deliberate external-interface deviation on `/quote`.
- **`/metrics` is served by the framework's shared observability server, not the RFQ HTTP server.**
  Prometheus metrics belong to the generic `internal/observability` layer (one registry, one
  `/metrics` on `:9090`), so the RFQ server doesn't expose its own. Instead the solver **registers its
  collectors on the shared registry** via `deps.Metrics.Registerer()` in the factory: a Huma/HTTP
  middleware records `rfq_filler_http_request_duration_seconds{method,route,status}` (route is
  allowlisted and method is normalized to `GET` / `POST` / `other` to bound cardinality, and the
  histogram's `_count` is the transport request counter).
  After authentication, the quote service returns a typed terminal decision alongside its optional
  response and records exactly one bounded workflow `quote/<outcome>` event; malformed client input is
  `bad_request`, distinct from dependency/strategy `error`. Responses selected for writing additionally record input/output
  atomic-unit volume by asset; neither signal claims a win or fill. Workflow `order_poll/success`
  freshness advances only after a complete successful `listOpenOrders` result has been processed,
  including an empty list; failures retain the previous value. The same backend call is timed by the
  external-operation histogram as the fixed `order_poll` operation: complete polls (including empty)
  are `success`, live failures are `error`, and shutdown-cancelled polls are `skipped`. Order handling
  and fill submission are outside that timer. The framework also registers the standard Go runtime +
  process collectors, so `/metrics` carries CPU,
  memory, goroutines, GC, and FDs. Successful receipts record `fill/success` and token-native amounts;
  transaction failures and pre-admission rejections record `fill/failure` and `fill/not_admitted` without
  amounts. A fill retired because the backend reported the order no longer open records
  `fill/obsolete` only when its retained order history contains no locally signed attempt. RFQ win/fill workflow events, backlog gauges, and the txmanager lifecycle make
  awarded-but-unfinished orders and the quote→fill funnel visible without inventing realized PnL. The
  canonical names, labels, and meanings are in the
  [README metrics table](../README.md#metrics).
- **Quote-server middleware** (outer→inner: body cap → access log → metrics → panic recovery): every
  request gets a generated/propagated `X-Request-Id` (echoed on the response and threaded into the
  handler context so quote logs carry it), an access log line (method/route/status/duration), the
  request histogram above, a 1 MiB inbound body cap, and panic→500 recovery (the recovered panic is logged at
  Error, so it reaches the Sentry sink). The `http.Server` also sets read/write/idle timeouts.
- **Quote timeout** — handler contexts drop server cancellation (`WithoutCancel`), so a canceled quote
  means the backend hung up and logs at V(1). `quoteTimeoutMs` (default 900) sits below the backend's
  `RFQ_SOLVER_TIMEOUT_MS` (1000) so a slow dependency hits our deadline first and logs `quote failed` at Error.
- Backend orders and private discount requests reuse the middleware's context/header ID; background
  calls generate one with the same helper. The transport injects it without changing timeouts or
  retry behavior, and adapter errors retain it through wrapping. The shared discount client accepts
  an HTTP client so RFQ can install its transport without coupling other solvers to RFQ middleware.
  Sentry reads the error's reason/ID and adds the stable reason to the existing fingerprint.
  Backend acceptance/logging of the header is a separate requirement, not proven by client tests.
- **Optional Sentry sink** — when `SENTRY_DSN` (and optional `SENTRY_ENVIRONMENT`) is set, the
  framework tees Error+ log entries to Sentry (a zap core in `internal/observability`), flushed on
  shutdown. Strictly opt-in: unset DSN ⇒ no sink. This is richer than the prior filler, which only
  init'd Sentry for uncaught crashes.
- **Fills use the [shared transaction manager](TXMANAGER-PLAN.md).** RFQ builds `Executor.fill` calldata
  and consumes the manager result. Each request uses the earliest signed-order or selected
  discount/protocol deadline, translated from an observed chain timestamp to wall time after planning, so it
  expires while waiting for admission and abandons pending tracking at the deadline without sending
  another transaction. The next fresh business request can reuse its unused nonce. The request also carries an `Obsolete` check that reads the order's backend view
  (`getOrder`, the source `reconcileTerminalStatus` already uses). `open` keeps the fill alive; `filled`,
  `expired`, `cancelled`, `error`, `unverified` and `insufficient-funds` mean it can no longer succeed, so the
  manager drops the unsigned call or abandons pending tracking early instead of holding the lane until the
  deadline. The backend status covers what an on-chain nonce read cannot (an unfunded swapper, backend-side
  cancellation); a read error or an unknown status preserves the lifecycle.
- **Retries distinguish unsent work from transactions.** Failed pre-submission work with no recorded hash
  may be retried while the order is open. `abandoned`, `nonce_conflict` and `nonce_consumed` mean signed
  execution is uncertain without an owned receipt. It first enters backend reconciliation: a terminal status
  retires the order, while `open` schedules a fresh retry under the order deadline and polling backoff. Missing,
  unavailable or unknown backend status keeps the obligation until its recorded order deadline.
  `maxNonceRetries` defaults to three additional attempts after accepted abandonment or nonce
  consumption; zero disables those retries. Rejected initial `nonce_conflict` results do not spend this
  budget and cannot permanently retire an open order merely because other replicas race its EOA nonce.
  They still require fresh backend-open reconciliation, a poll delay and a fresh open-order listing,
  and stop at the order deadline. The accepted-execution retry budget survives these conflicts and
  re-queuing; retrying clears only the attempted
  hash and runs the full executable-order lookup, chain deadline validation, strategy plan, and discount
  resolution again. Retry waiting counts as an active obligation and reconciles terminal
  backend status; its retained order deadline also expires it locally if backend views disappear or stay
  stale. No retry is scheduled during shutdown or when the order expires before the next attempt.
  If the next retry would fall at or beyond the deadline, keep observing until the actual deadline
  without spending a retry. The final poll checks backend settlement before local expiry.
  Exhausting the signed retry budget stops resubmission but retains bounded backend observation:
  the order remains `nonce_uncertain` with an exhausted flag until terminal backend state or its
  existing deadline. A later indexed peer fill retires it at Info rather than turning it into a
  failed order. `order/nonce_retry_exhausted` counts the first exhausted transition; only subsequent
  evidenced backend or local deadline expiry advances `order/expired_after_nonce_retries`, once.
  Execution-reverted gas estimates, and write-relay simulation reverts the txmanager reports as
  dataless `ExecutionRevertError`s, enter `estimate_reverted` for backend reconciliation before
  severity or retry decisions. Indexed peer completion takes precedence over every estimate error.
  The generated Reactor and Executor bindings decode canonical error payloads: `ExpiredRequest`
  expires the order, while known setup, authorization and input-validation errors
  fail with an Error and failed-fill outcome once. Generic `FailedCall` and
  `SafeERC20FailedOperation` errors are retryable because they do not prove a permanent order defect.
  The decoded revert, with its arguments, remains in reconciliation and exhaustion diagnostics; an
  error the classification does not know (a LiquidLane or connector error, `Error(string)`, a panic,
  an unknown selector or a non-canonical payload) still stays `unknown` but is described by the
  shared decoder rather than logged as a bare `unknown`. The fill request sets `RevertDecoder`, so the txmanager's
  replayed reason for a mined revert names RFQ errors in the result error that every later decline,
  log and stored cause reads. `InsufficientBalance`
  remains fatal: this OpenZeppelin selector means native ETH shortage, distinct from ERC20 or vault
  inventory errors; the solver sends no arbitrary executor calls and accepts only ERC20 outputs.
  Transient, undecoded and malformed reverts can rebuild an eligible open order after polling backoff,
  using an independent unsigned `EstimateRetries` counter
  bounded by the same configured `maxNonceRetries` (default three additional estimates, zero disables).
  Exhaustion fails with Error once; it never spends or resets the accepted-execution retry budget.
  A permanent unsigned failure sets a retired flag so stale open-order listings cannot re-arm it;
  ordinary transient preparation failures retain their existing re-arming behavior. Missing,
  unavailable or unknown backend views retain observation without another estimate until a valid
  view or the existing order deadline. If that deadline ends observation of a known fatal estimate,
  its original cause is retained and logged once at Error with unresolved backend status. The order
  expires locally without a failed-fill metric: absent backend evidence does not establish a failed
  business execution. The final terminal or peer backend view still takes precedence over this diagnostic.
  Transport failures remain errors. A terminal backend decision
  on unsigned work is never re-armed by a stale open-order listing.
  The generated Reactor binding decodes exact `NonceUsed()` revert data before generic estimate
  handling. It retires sending at Info immediately, releases the unused reservation, and never retries
  the order even when the backend still says `open`. The local `nonce_used` state observes the backend
  only until the order deadline to distinguish an indexed fill from explicit nonce invalidation.
  `NonceUsed()` alone is neither successful-fill nor peer-fill evidence.
  Mined reverts also reconcile backend status before choosing the order outcome. Indexed sibling
  completion is recorded as `fill/peer` at Info, while a still-open order can rebuild under the signed
  retry budget. A missing view retains reconciliation; backend completion takes precedence over local
  expiry on the final poll. Reverts themselves do not emit failed-fill metrics or Error alerts.
  Unknown inclusion stays submitted for backend reconciliation without another fill.
  A result wrapping `txmanager.ErrRequestObsolete` is terminal instead:
  the order becomes `obsolete` (never re-armed, even while the backend still lists it open), no retry is
  scheduled, and backend status is reconciled once, which may refine it to `filled`. These protections and retry budgets are in-memory per process;
  an RPC nonce result does not prove an owned fill succeeded or coordinate order/capacity ownership across replicas.
- **Peer fills are terminal completion, with separate telemetry.** `txmanager.Result.Attempts` exposes
  a detached snapshot of every signed initial/replacement hash owned by one lifecycle, including
  rejected initial nonce conflicts. RFQ retains these hashes across fresh retries under the store mutex
  until terminal-order eviction. A backend `filled` response carrying a valid nonzero hash absent from
  that process-local history records one `fill/peer` outcome and an Info log. It adds no successful-fill
  amounts and requires no sender RPC: `peer` means indexed completion outside local tracking, rather
  than proof of a particular sibling or EOA. Missing/malformed/zero hashes still mark the order filled
  without peer attribution. Reconciliation deduplication and attempt ownership are process-local and
  reset on restart; a previous local attempt is never called peer while its history is retained.
- **Receipt observations update metrics only.** Each fill snapshots its metric pointer, token addresses,
  input/output amounts and gross planned surplus into `Request.ObserveReceipt`. The manager invokes that
  hook once per locally retained owned hash for normal inclusion or a late canonical receipt at the
  configured confirmation depth. A successful late receipt records `fill/success`, freshness and amounts,
  including when backend reconciliation already retired the order. It does not change store status,
  reservations, retries or order ownership. Backend `filled` alone never records these local fill metrics.
  Obsolete retirement uses the existing retained signed-attempt history across retries: it counts
  `fill/obsolete` only without owned attempts. A pending abandonment or an unsigned retry made obsolete
  by our earlier fill therefore cannot also be counted as a skip alongside a normal or late success.
  If no owned receipt is observed within the manager's bounds, no local execution outcome is inferred.
- **Completed orders have no later-reorg recovery.** A `filled` record stays terminal in the local store.
  Open-order polling does not recheck its old inclusion or reopen it after a later reorg. The backend's
  terminal order status remains authoritative; txmanager's existing reorg checks run during confirmation.
- **Shutdown joins accepted fills.** RFQ stops new polling and shuts down its quote listener, then waits for
  the poll loop and the submitter to finish. A fill already admitted by txmanager keeps its lifecycle ownership and RFQ
  records the terminal result before `Run` returns; the framework's bounded txmanager drain remains the hard
  stop for an unresolved lifecycle.
- **Quotes follow sender readiness, not lane idleness.** `/quote` preserves pure request validation, then returns
  the normal no-quote `204` before snapshot pricing or strategy work until the sender is initialized
  (`txmanager.Available`). In native execution, a queued or pending fill does not block quoting; its liquidity is subtracted
  through reservations instead. Sender availability is checked again after strategy planning so a pass that observes
  a readiness change is discarded before its response.
- **Won orders reserve liquidity until they finish.** The store owns a `liquidlane.CapacityLedger` keyed by
  order ID. A newly won order is reserved on the poll cycle that first sees it: by the submitter's own plan
  when the submitter is idle, or by the poll loop when the submitter is busy with another fill, so an
  in-flight transaction never delays the reservation and an idle path plans each order only once. The
  submitter always plans again from fresh state right before sending and replaces the reservation. The poll
  loop also applies the order-deadline bound to queued orders, so one that expires while the submitter is busy
  releases its reservation at once. A reservation holds each leg's output per physical vault capacity, whether
  the leg is direct or discounted. Discounts themselves are not held: `LiquidLaneAdapter` checks but never
  consumes a discount's nonce, so one discount can back any number of fills until it is revoked or expires.
  A reservation is released only when the order leaves the active set (filled, expired or failed); a
  nonce retry keeps it, and a failure without a recorded hash that the backend still lists open is
  reserved again when re-armed. Quotes pass every reservation, and fill planning every reservation except the
  order's own, to `AllocateInventoryCapacity`. A confirmed fill records its inclusion block on the order, and
  its spend then outlives the order's terminal status: it is only dropped when the terminal record is swept.
  Every `/quote` adapter snapshot requires its observation block (`adapters[].blockNumber`),
  fill-time direct reads carry the latest header's number read just
  before them, and discount inventory carries the block `listDiscounts` reports for its `maxAssets`. A snapshot read at or after the inclusion block already reflects the fill and does not
  subtract it; one read before it does, even after the backend reports the order filled. Missing capacities
  retain their reservations. A plan leg that matches no candidate fails closed, since its
  liquidity could not be reserved. Whichever path plans an order also records its chain deadline, translated
  to wall time, as the bound on unsigned work, so an order the backend stops reporting expires locally, and
  releases its reservation, once a fill could no longer land.
  The ledger is process-local and does not survive restart.
- **Polling never waits on a transaction.** The poll loop polls, reserves and reconciles. A single submitter
  goroutine sends won orders oldest award first, because the shared nonce lane admits one fill at a time;
  per-order ownership keeps the two from handling the same order. Reservation planning and submission
  planning are serialized by one planning mutex so two won orders cannot claim the same free capacity; quotes
  read the ledger without it.
- **On-chain reads use the shared LiquidLane reader over `chain.Multicall`.** Exact-input pricing is
  route-specific and reads the executable amount after the adapter's current `minDiscount`; adapters
  that produce the same output asset are never collapsed into one oracle observation.
- **Addresses + backend URL come from `solver.config`** (config-is-king); secrets
  (`backendSharedSecret`, the caller key) via `*Env` indirection (`os.Getenv` at point of use).
- **Bindings** for `Executor`/`Reactor` (from the `rfq` build) and `LiquidLaneAdapter`/`UniversalDelegator`/
  `IVaultV2`/`IERC4626` (from a standalone `core-mirror` build) are vendored via `make refresh-abi` +
  `bindings` (two `FORGE_OUT`/`CORE_MIRROR_OUT` sources). The nested `fill`/order ABI is encoded/decoded
  via the generated bindings, never hand-rolled.
- **Signer** — the framework's single EOA is the RFQ **caller** (must be in the Executor's `callers`
  allowlist, added by the owner via `setCallers`).
- **Tracing follows the two pipelines.** An inbound quote continues the backend's trace; each poll cycle
  roots its own. The two are minutes apart and in separate traces, so the quote server remembers each
  served quote's span context by `quoteId` and `handleOrder` links the order span back to it. The
  backend's order list returns a fresh per-response `requestId` and no trace id, so an in-memory map is
  the only join available; if it ever returns the quote's trace id, that replaces the lookup and nothing
  else changes. Spans, attributes, and quote-to-fill links for this solver are specified in
  [TRACING-PLAN](TRACING-PLAN.md) §5–§6.

### Component port map (TS → Go)

| TS (`rfq-filler/src/`) | Go (`internal/solvers/rfq/`) |
|---|---|
| `index.ts` + `server.ts` (Hono) | `solver.go` (`Run`: HTTP server + poll loop) + `server.go` (Huma routes/auth) |
| `api.ts` (Zod schemas) | `apitypes.go` (request/response structs + Huma validation tags) |
| `quote.ts` + `strategy.ts` | `quote.go` + `strategy.go` (quote-server wiring and typed input assembly) + `strategies/` (the pluggable decision layer: `default` = allocation, `webhook` = external decider) |
| `execution.ts` | `execution.go` (poll loop, order state machine, fill; fresh fill-plan production lives in the strategy) |
| `executor.ts` + `reactor`/`contracts.ts` | `order.go` (encode/decode reactor order, `fill` calldata) |
| `backend.ts` + `discounts.ts` | `backend.go` (thin adapter over the generated `api/rfqbackend` client for `/orders`) + shared `internal/liquidlane/discounts` (`/discounts`) |
| `contracts.ts` + `inventories.ts` | `chainreader.go` (multicall adapter/vault reads) + shared `chain` |
| `domain.ts` | `store.go` types + `strategies/types` (RFQ strategy input/output and fill plan) + shared `liquidlane.QuoteCandidate` |
| `config/env.ts` + deployment manifests | `config.go` (typed `solver.config`) |
| `db`/repositories | `store.go` (in-memory orders/attempts) |
| `metrics.ts` | `metrics.go` (collectors on the shared registry) + framework `internal/observability` (`/metrics` — see §2) |

### Pluggable strategy layer

Pricing, discount, and leg-selection are not baked into the solver — they live behind a per-solver
**strategy** interface (`DecideQuote` at quote time, `BuildFillPlan` at fill time), selected by a
`strategy: { name, config }` block. The solver owns transport (HTTP, chain reads, signing,
submission), validates protocol data, and normalizes backend inventory plus current adapter reads into
`[]liquidlane.QuoteCandidate`; the strategy owns only the decision. Two ship in-tree:

- **`default`** — the in-process greedy discount + leg selector. `BuildFillPlan` always decides again
  from current LiquidLane candidates and re-binds the result to the awarded order
  (`tokenIn`/`tokenOut`/`amountIn`, `quotedAmountOut ≥ required`). When aggregate
  adapter capacity cannot cover an exact-input request, it still returns the available `maxAssets` as
  output and assigns the residual input to the final leg, surfacing the shortfall as price impact
  instead of declining the quote.
- **`webhook`** — a transport-only adapter that delegates to an external decider over JSON.
  `BuildFillPlan` re-calls the decider with current candidates and the order's
  `amountIn`/`requiredAmountOut`.

Quote and fill use the same input shape; fill simply supplies freshly normalized candidates plus the
awarded `requiredAmountOut`. Both strategies reuse one `FillPlanFromQuote` structural validation path.
There is no quote-plan cache or default/webhook-specific Executor mapping.

`permissionedTokens` is both the membership set for `tokensToQuote` and, only when that scope is
`permissioned`, a solver-owned hard constraint. The solver sets `RequireSingleRoute` on both quote
and fill snapshots for admitted tokens in that scope. A strategy must choose one candidate that
takes the entire `amountIn`; only direct swaps may absorb excess input with an explicit output cap.
Discount legs must have capacity for their full input. Direct and discount variants of the same
adapter cannot be combined. The default strategy chooses the best fully viable candidate and
declines if none exists. The solver independently rejects any quoted or fill plan whose leg count is
not exactly one, so webhook and fresh fill planning fail closed at the same boundary. The `all` and
`permissionless` scopes retain greedy multi-candidate aggregation.

`minAmountsIn` is a second solver-owned quote gate, independent of the token scope: an optional map of
input-token address → minimum request size in that token's **base units** (decimal string). It is
evaluated in `quoteService.quote` right after the token-scope check and before any adapter filtering or
chain read, so a below-minimum request costs nothing and returns the usual no-quote (`nil, nil` ⇒ HTTP
204). The comparison is strict: `amountIn == min` still quotes. Keys are parsed into `common.Address`,
so configured checksum casing does not matter; values must parse as positive integers (zero, negative,
non-numeric, or a zero/invalid address key is a startup error, as is the same token listed twice in
different casing). Tokens absent from the map have no floor. This is how an RWA input such as HYBOND
enforces a redemption-sized minimum without a per-token code path; inputs whose issuer sets no
minimum, including the deJAAA/deJTRSY deRWA share classes, carry a 1-token dust floor. Covered by
`gating_test.go` (`TestParseConfigMinAmountsIn`, `TestParseConfigMinAmountsInErrors`,
`TestQuoteMinAmountIn`) and `server_test.go` (`TestServer_QuoteBelowMinAmountNoContent`).

The generic strategy pattern and trust model (solver provides raw facts; the trusted strategy is the
brain; the solver only enforces its own structural and safety constraints) are documented once in
[`strategy-plan.md`](strategy-plan.md), shared with every solver. Shared LiquidLane fact conventions
are documented in [`LIQUIDLANE-CONVENTIONS.md`](LIQUIDLANE-CONVENTIONS.md). The concrete RFQ
input/output types (`QuoteInput`/`QuoteOutput`, `FillInput`/`FillPlan`) live in
`internal/solvers/rfq/strategies/types`; the candidate itself is the shared
`liquidlane.QuoteCandidate`.

The RFQ solver is the protocol adapter around the shared LiquidLane reader. It obtains current
amount-specific `FillQuote`s, and `NormalizeOracleInventory` binds each backend inventory entry to its
physical route and derives direct rates from
the executable `MaxAmountOut` (gross `getAmountOut` after current `minDiscount`), then submits normalized candidates to the same `QuoteTask` engine used by
UniswapX. Because the RFQ request carries only output-asset decimals, the solver resolves and caches
`tokenIn` decimals before interpreting either direct or signed-discount rates. It also binds each advertised
adapter to its on-chain vault and asset (using startup-resolved metadata for configured adapters) and rejects
asset or decimal mismatches. Before normalization, candidates sharing the resulting vault `CapacityID`
receive one bounded allocation of that shared output capacity, so a multi-adapter quote cannot promise the
same vault assets twice. At execution the solver repeats the read and normalization from fresh RFQ
inventories. The default strategy
converts those typed candidates into the same `FillTask` used by LI.FI and UniswapX. The tasks explicitly request RFQ's residual-input-as-price-impact
semantics; deterministic splitting, direct/private alternatives, capacity, and output sizing stay inside
the shared engine. RFQ omits its optional gas pricing model, so no RFQ gas configuration or strategy
payload fields are required. The strategy has no chain/logger dependencies and only maps shared
solutions to RFQ response/Executor legs.

Signed-discount HTTP transport, live-offer filtering, and selected-term identity/route/deadline validation
are shared through `internal/liquidlane/discounts`; RFQ keeps its backend candidate policy and executor ABI mapping.
Advertised offers are parsed once into typed addresses, ids, amounts, decimals, and deadlines before
they become `liquidlane.Inventory`; expired or malformed offers fail closed. RFQ keeps only its
executor-specific `discountSwap` calldata mapping.

---

## 3. Configuration (env-agnostic: local / hoodi / mainnet)

One code path; per-environment differences are pure YAML. Sketch of `solver.config` for `rfq`:

```yaml
solvers:
  - name: rfq-filler
    config:
      strategy:                                         # pluggable decision layer (omit ⇒ default)
        name: default                                   #   "default" (in-process) | "webhook" (external decider)
        config: {}
      backendUrl: https://rfq-backend.example
      backendSharedSecretEnv: RFQ_BACKEND_SHARED_SECRET # env var name, or "internal" for private ingress
      listenAddr: ":42073"                              # quote HTTP server (poll-only; no /notify)
      executor:             "0x…"                       # Executor (bot EOA is an authorized caller — setCallers allowlist)
      reactor:              "0x…"
      pollIntervalMs: 3000
      quoteTimeoutMs: 900
      orderLimit: 20
      maxNonceRetries: 3                         # separate signed/transient-estimate retry budgets; 0 disables
      solverMode: external                              # "external" (default) | "internal" — see below
      minAmountsIn:                                     # optional per-input-token floor (base units)
        "0x…tokenIn": "1000000000000000000"             # below ⇒ no quote (204); equal ⇒ still quotes
      adapters:                                         # LiquidLane adapter addresses (whitelist + fill planning)
        - "0x…liquidLaneAdapter"                        # vault + collateral resolved on-chain at startup
```

**`solverMode` — the single internal/external knob (default `external`).** The backend discounts API is
available only to **internal Symbiotic** solvers. The mode controls access to discounts; the configured
adapter list scopes both quoting and filling:

- **`external`** (default — the open-source filler external parties run): **never touches the discounts
  API** — filters discount inventory before quoting, skips `GET /discounts` in fill planning, never calls `POST /discounts` at fill (a surfacing discount
  leg is failed closed). It uses **only its own adapters**, which scope quoting/filling and are
  **required** (no discounts fallback → an empty list is rejected at startup). Before starting HTTP or
  polling, every configured adapter must directly authorize the executor through `owner`, `marketMaker`,
  or `isFiller`; startup fails otherwise and emits a structured error with mode, executor, configured
  adapters, and the underlying authorization reason.
- **`internal`**: uses **public discounts** (`GET`/`POST /discounts`). Its optional `adapters` scope both quotes and fills
  and add permissioned inventory to fill planning. With no list, it discovers native adapters from discounts.
  Direct and signed-discount candidates are **deduped** (`discountInventories` drops a discount whose adapter is
  already in the configured/permissioned set).

These behaviours are derived from mode and the configured adapter list — no redundant config fields. `Config` exposes
`usesDiscounts()` (native internal mode or Merkle configuration) and `restrictsToAdapters()`
(either mode with configured adapters). `buildServices` wires the same configured adapter scope
to quotes and fills; the execution path is chosen from local native/Merkle configuration. Covered by
`discounts_disabled_test.go`, `config_test.go`
(`TestParseConfig_SolverMode`), and `solver_test.go` (`TestBuildServices_WhitelistWiring`).

The signing key is the framework `signer` (the caller EOA); `chain.rpcUrl/chainId` select the network.
The per-quote adapter inventories arrive in the `/quote` request body (`adapters[]`); the `adapters`
list serves two purposes:

- **Adapter whitelist** — both quoting and filling are scoped whenever `adapters` is non-empty,
  in either mode. Non-configured adapters in a `/quote` request are dropped (none left ⇒ 204),
  and their discounts are ignored before any native adapter resolution at fill time.
  An internal filler without a configured list discovers only offers explicitly marked with native
  precision `1000000`. Connector metadata cannot select the native path or override local routing.
- **Fill planning**: it bounds the candidate adapter universe the fill-time multicall scans
  (direct inventories are whitelisted by construction).

---

### Composed ERC-20 destinations

The Ethereum native internal RFQ solver can opt in through `kyberSwapRouting`,
or select `lifiRouting` for a rollback. The solver accepts one provider per
deployment and uses that provider in both quote and fill paths. The backend
supplies adapter inventory in its collateral units and retains the requested
destination as the quote's `tokenOut`. The configured triple selects the
collateral. The native strategy prices and reserves it with full input coverage
and an unchanged adapter or discount leg. The solver returns the executable
route floor as the final-token bid in `amountOut`, its validated final-token
estimate in `estimatedAmountOut`, and the numeric percent as `slippageTolerance`.
Ranking and signing use the bid. Public quotes list the estimated `amount`,
signed `minAmount`, and share in `bps` for each paid recipient in
`aggregatedOutputs`. Public quote requests can specify `outputs[].portionBps`
with up to two decimal places. The backend allocates these shares in whole
base units and returns the remainder to the primary recipient. Direct quotes use
the signed minimum as the estimate. Composed quotes also report
`slippageTolerance`. The backend passes optional
`maxSlippageBps` for initial manual quotes or `minimumAmountOut` when refreshing
a composed quote for order creation. The latter is the sum of the originally
signed final-token outputs.

KyberSwap's same-chain API queries `/ethereum/api/v1/routes` and sends its
opaque route summary to `/ethereum/api/v1/route/build` with the Executor as
sender and recipient. The requests share a context timeout and use the configured
client ID and gateway key. Pass explicit slippage in basis points on every
build, including zero. KyberSwap initial quotes use the user's manual setting
or the pair's `autoSlippageBps`, with 5 bps for USDC → USDT in the example.
Requotes and fills with a signed minimum cap the build tolerance at the price
movement the fresh estimate permits and at 500 bps. The solver validates the
estimate and executable minimum in the pinned MetaAggregationRouterV2
calldata, along with the configured call target, exact ERC-20 input, output
token, recipient and settlement assumptions.

LI.FI uses one bounded parallel `/v1/quote` request per configured exchange.
It validates the tool, call target, spender, selector, route-wide slippage
commitment, token amounts and recipient before comparing each atomic floor.
LI.FI Auto omits `slippage` and caps the returned commitment at 500 bps.
Manual quotes send the explicit limit and validate the returned commitment
against it. With a signed minimum, exchange quotes must clear that minimum.
The highest valid minimum wins and ties follow configuration order. A timeout
or invalid route eliminates its exchange. When several routes clear the signed
output, simulate the complete Executor call from the solver signer in rank
order and advance to the next route when preflight fails.

Before filling, resolve fresh Liquid Lane legs and obtain calldata for their
planned payout against the signed minimum. The signed protocol and swapper
terms preserve the final asset, recipient, minimum and deadline. The native
Executor first runs the adapter swaps. It grants the router exact settlement
allowance, executes the route and clears the allowance. The Reactor transfers the
required final output after the callback. The transaction manager estimates gas
over the complete fill and is the only sender. Its submission window is bounded
by the earliest of the order deadline, discount expiry and local route TTL.
Route preparation failure retries while the award remains open. A market move
can leave the new route below the signed floor even when Liquid Lane has
settlement capacity. Mined failures use the standard reconciliation and bounded
retry rules.

The Reactor needs prior ERC-20 approval from the swapper. The first configured
pair uses the hosted KPK native solver's mF-ONE → USDC inventory and routes to
USDT. Enabling it requires matching backend and solver configuration.

## 4. Build phases

All phases below are committed scope. Phasing is about sequencing and reviewable increments, not
dropping features.

0. **(done)** Vendor RFQ ABIs: `Executor`/`Reactor` from `../rfq/out`, and `LiquidLaneAdapter`/
   `UniversalDelegator`/`IVaultV2`/`IERC4626` from a standalone `core-mirror` build →
   `api/bindings/rfq/` + `api/bindings/{delegator,vaultv2,erc4626}`. CGO-free build holds.
1. **(done) Quote path** — `config.go`, bindings, backend snapshot pricing with locally cached
   routes, `strategy` pricing + discount + leg selection (direct legs), Huma HTTP server (`/quote`,
   `/health`, `/openapi.json` + `/docs`, shared-secret auth), in-memory store. Unit-tested (pricing
   golden numbers, config, httptest server).
2. **(done) Execution** — backend client (`/orders`), **poll-only** loop + order state machine
   (`queued→submitting→submitted→{filled|expired|failed}`), reactor-order decode + `Executor.fill`
   (mixed overload, golden selector test) via the shared txmanager (revert→failed), attempt tracking,
   signed-order filler/deadline/output terms as the execution source of truth with fail-closed backend
   envelope consistency checks,
   and on-chain **fresh fill planning via a single multicall** over the configured per-vault adapters
   (adapter views + `marketMaker`/`owner`/`isFiller` authorization filter). Direct legs only.
   Unit-tested (state machine with fakes, backend httptest).
3. **(done) Discount legs** — backend `/discounts` (`resolveDiscount` + `listDiscounts`),
   discount-swap encoding (`IReactorDiscountSwapInput` from the resolved signed discount) wired into
   `Executor.fill`, discount-aware strategy selection (legs price off the adapter quote at their discount), and
   discount inventories in fill planning. Direct + discount fills now match the TS filler. Unit-tested
   (discount-leg selection, discount fill resolves + encodes). Native advertised-offer parsing rejects
   missing, connector, or unknown discount precision before adapter resolution; mixed backend listings preserve
   valid native candidates. Resolution also requires explicit precision matching the configured execution path.
4. **(done) Adapter whitelist** — port of TS filler PR #54: quoting/filling restricted to the
   configured `vaults[].adapter` set (originally `adapterWhitelistEnabled`; now auto-enabled by
   a non-empty `adapters` list in either solver mode — see §3),
   fill-time discounts filtered by the same set, and a guard that fails the order when a
   backend-resolved discount's adapter differs from the quoted strategy leg's adapter (no tx is
   sent; a still-open order is re-armed and re-evaluated next poll, matching the TS lifecycle).
   Unit-tested (whitelist build/filter, config flag + zero-address rejection, factory wiring, quote
   200/204 paths incl. disabled toggle, fill-time discount filter, mismatch → failed order with no
   tx).
5. **(done) Permissioned-scope single-route constraint** — when `tokensToQuote` is `permissioned`,
   quote and fill inputs use one candidate instead of aggregation, and the solver rejects multi-leg
   strategy/webhook outputs before publication or calldata construction. Input beyond that route's
   output capacity is absorbed as price impact, matching the other exact-input scopes. Cold fill
   planning applies the same constraint. Unit-tested across scope gating, permissionless aggregation,
   single-route capped output, webhook rejection, and fresh planning.
6. **(done) Abandoned-transaction recovery** — reconcile backend status after tracking is abandoned,
   then allow bounded RFQ retries after one poll interval and a fresh open-order poll. Every retry
   revalidates the executable order and builds new calldata with fresh discount signatures. No EOA
   cancellation transaction is sent. Regression tests cover fresh retries, budgets, expiry, unknown
   statuses, obsolete-result precedence, reservations and shutdown.
   Exhausted retries retain backend reconciliation without resubmitting, so later peer fills and
   evidenced expirations remain observable until the existing deadline. Rate alert rules and their
   tests live under `alerts/`; central monitoring groups sibling observations by sender EOA.
7. **(done) Nonce-race recovery** — either uncertain nonce result without an owned receipt reconciles
   backend status before retrying. Initial conflicts use polling/deadline bounds without spending
   `maxNonceRetries`; accepted unknown results retain that budget. Regression tests cover more than four
   initial conflicts, terminal/unknown backend states, fresh open polling and rebuilt calldata, backoff,
   local deadline expiry and preservation/exhaustion of the accepted-execution retry budget.
8. **(done) Estimate-revert reconciliation** — reconcile business state before choosing severity.
   Generated Reactor/Executor error decoding expires `ExpiredRequest` and fails known setup
   errors with Error once. `FailedCall`, `SafeERC20FailedOperation`, unknown and malformed reverts get
   a separate bounded `maxNonceRetries` estimate budget; permanent unsigned failures cannot re-arm
   from stale open listings. Tests cover canonical/malformed payloads, peer precedence, missing-view
   recovery, independent retry budgets,
   deadline expiry, fresh external-operation recovery and log/metric severity; normal preparation
   failures still re-arm.
9. **(done) Reactor nonce-used decoding** — retire known consumed order nonces without waiting for
   backend indexing, release reservations and observe terminal backend evidence without resubmission.
   Tests cover exact/short/unknown payloads, stale and missing views, invalidation and deadline bounds.
10. **(done) Peer-fill reconciliation** — retain every locally signed initial/replacement/retry hash
   and count a backend-confirmed non-local fill once as `fill/peer` at Info, without local success
   amounts. Regression tests cover older local attempts, repeated reconciliation, malformed hashes,
   initial nonce-conflict identity and replacement hashes at ordinary/forced-shutdown delivery.
11. **(done) Mined-revert reconciliation** — reconcile RFQ business state before classifying a reverted
    fill; retain backend observation or eligible bounded retries without expected-race Error alerts.
    Tests cover peer/older-own fills, terminal and missing status, reservation retention, severity and
    backend completion on the deadline poll.
12. **(done) Late receipt metrics** — immutable receipt observers record successful owned fill metrics
   without reopening backend-terminal orders or changing reservations/retries. Normal and late observations
   share the manager's bounded process-local hash deduplication; reverted receipts record no fill amounts.
13. **(done) RPC-free quotes** — price native external/direct, native discounted and connector
   discounted entries from backend snapshot metadata and verified cached account/recipe identities.
   Local reservations preserve shared liquidity and exact rounding. Discover unconfigured native
   accounts outside requests, isolate invalid identities and retry them. Remove quote-triggered
   metadata warming; retain fresh fill checks and complete settlement simulation. Unit/race and
   canonical Anvil checks cover these boundaries.

**Fill reads are multicall-batched**: amount-specific fill strategy evaluation uses the shared
per-route fill-quote batch (`paused`, `getMaxAssets`, `getAmountOut`, `minDiscount`), while inventory
refresh uses (`paused`, `getMaxAssets`, `getMaxRate`) — each adapter's `vault` and collateral `asset` are resolved once at startup (from
`adapter.vault()` / `vault.asset()`), not re-read per fill plan, so there are no per-read round-trips.

---

## 5. Open items / prerequisites

- **KyberSwap composed rollout** — provision `KYBERSWAP_API_KEY` for the gateway,
  configure the hosted KPK native solver and enable the matching backend triple
  after the UI and backend support the composed quote estimate and slippage.
- **Pareto AA_FalconXUSDC activation** — the token-agnostic RFQ implementation supports the
  18-decimal mainnet tranche `0xC26A6Fa2C37b38E549a4a1807543801Db684f99C` through the existing
  permissioned, single-route path. The bounded Symbiotic `ParetoOracle`
  (`0xba833D6288aC591BFffbeD16909B8B824e7fA9F2`) and the Pareto account factory/implementation
  (`0xa47cE86c304e251198F1a318c569e5217b694e1F` /
  `0xE54219880a1296D028CcD7B3d5a34c65fb0B7CAB`) are deployed and verified. The rfq-backend and
  rfq-frontend mainnet entries are enabled, and vault-solver-deploy includes the token in
  `permissionedTokens`, its one-token floor (`1000000000000000000`) in `minAmountsIn`, and the target
  adapter `0x59CDDE0D345c0eE6ED453FE7d3fb365Fe0721E85` on the first mainnet solver instance.

  The remaining activation is on-chain: the adapter's `accounts(token)` is still zero, so its owner
  must call `addTokenToRedeem` before the solver can route this tranche. The configured executor
  `0xD6fABB653a586FdB4a6FE7946fecC6688e9E0d59` is not currently the adapter owner, market maker, or a
  delegated filler. The deployed `internal` profile can execute through a live signed discount; a
  direct route additionally requires the adapter owner to authorize that executor. No dedicated
  per-token solver process or protocol branch is required.

  Deployment status for this item lives here rather than in the README, which `AGENTS.md` reserves
  for the external operator-facing runtime and configuration surface.

- **Authorized caller of the `Executor`** — the bot EOA must be added to the Executor's `callers`
  allowlist (owner-only `setCallers`) before fills land (onboarding
  prereq, analogous to 3F's offer-signer). Document; do not grant from the bot.
- **Per-environment inputs needed to run**: backend base URL, `Executor` / `Reactor` addresses, the
  LiquidLane adapter address list (`vaults`; adapter whitelist + fill planning — each adapter's vault and
  collateral are resolved on-chain at startup; with the whitelist enabled an empty list declines every
  quote), the backend shared secret, and the caller key (last two via env). Hoodi addresses are known
  from the TS deployment manifest; local from the rfq-integration local-stack deploy.
- **RPC**: a primary `chain.rpcUrl` plus optional `chain.rpcFallbackUrls` (HTTP(S), tried in order
  when the primary is unavailable). Fallback is implemented in the generic `internal/chain` layer as a
  barebones viem-style HTTP transport that fails over on transport/5xx/429 errors only (never on a
  JSON-RPC error such as a revert), so read paths inherit it unchanged. Broadcasts and startup nonce
  reads use one non-fallback endpoint: `chain.writeRpcUrl` when configured, otherwise the primary.
  An explicit write endpoint is chain-ID checked against the active read chain. Read endpoints are
  operator-configured (no hardcoded public-RPC lists), de-duplicated, and must all target that chain.
  A single non-HTTP `rpcUrl` keeps the plain dial; HTTP(S) uses the bounded transport even with one endpoint.
- **Pricing follows the TS greedy port for all inputs** — permissioned inputs additionally use the
  single-route constraint above. A richer quoting strategy is a later follow-up (mirrors the
  3F pricing TODO), or an operator can plug their own via the `webhook` strategy (see the strategy
  layer below).
- **Leg pricing** — the adapter pays a swap in two floored steps: `getAmountOut` floors
  `amountIn × price × 10^outDec / (1e18 × 10^inDec)`, then the discount floors again (the signed discount
  of a discount swap, or the adapter `minDiscount` bounding a direct swap). An overstated direct
  payout reverts in the adapter. An overstated signed-discount payout can leave the Executor short
  of the output the Reactor must transfer. RFQ has no `priceBufferBps`. Every
  `adapters[]` entry therefore carries `discount` instead of a rate: the signed discount on discount-backed
  entries and the adapter `minDiscount` on direct ones; fill-time discount inventory takes the signed
  discount from `/discounts`. Native fill planning reads the oracle price and the order-sized
  `getAmountOut` in one multicall and checks that they agree. When the token decimals make a price
  probe impossible, the order-sized result identifies the integer price directly. Fill sizing,
  payout and webhook validation then use the adapter's two floors at each leg's input amount.
  When a direct leg absorbs remaining input, it reprices that final amount and caps the output
  at the capacity left after the other legs' reservations.
  A signed discount below the adapter's current minimum is dropped, since the adapter reverts it.
  A direct leg prices at the
  higher of its entry's discount and the current minimum. The field is required and replaces `maxRate`, so
  this solver and symbioticfi/rfq-backend#403 deploy together.
- **Quote latency** — `/quote` is synchronous in the backend's fan-out and performs no RPC calls.
  Price, decimals, capacity, discount and observation block come from its authenticated backend
  snapshot; account/recipe identities come from the verified local cache. Pricing and reservation
  allocation are local, including the two contract floors. Optional token metadata warms only
  outside requests. Fresh chain reads and full settlement simulation remain at fill time.

### Parity with the current TS filler

**Status (verified against the current TS `rfq-filler` working tree): functional parity plus the
permissioned-scope single-route constraint described above.** The
pricing/sizing/leg-selection math, the `Executor.fill` selector + nested tuple encoding, the backend
endpoints actually used (`GET /orders` ×3 query shapes, `GET /discounts`, `POST /discounts` resolve),
and the fill-time RPC read/authorization set are all 1:1. The Go port adds a few **fail-closed
hardenings the TS filler lacks** — an order-deadline check before fill, a strategy↔order
`tokenIn`/`tokenOut`/`amountIn` binding, txHash validation on reconcile, a single-entry guard on the
batch discount-resolve shape, a conservative discount-leg rate that cannot out-predict the adapter's
nested rounding (§5), and TTL eviction of stale terminal orders (TS maps grow unbounded).
A few **intentional, non-fund-moving divergences** remain, by design:

- **Quote-time oracle revert** — a reverting `getAmountOut` makes the Go quote *skip that asset and
  price the rest* (multicall `allowFailure`), whereas the TS filler throws and fails the whole quote.
  Go is "price what you can"; revisit if strict all-or-nothing quoting is wanted.
- **Validation status code** — Huma returns **422** on schema violations vs the TS filler's **400**
  (see §2). The reject is identical; only the code differs.
- **Backend base-URL prefix** — the generated client embeds the spec's `/api/v1` prefix, so the Go
  `backendUrl` is the backend **host root**; the TS filler's base URL already includes the path. Set
  each deployment's `backendUrl` accordingly (mismatch ⇒ 404 on every backend call).
- **Internal discounts path** — the discounts API is internal-only and served under `/api-internal/v1`
  (orders stay on `/api/v1`). The backend publishes it as a separate document at
  `/api/v1/openapi-internal.json`, vendored as `openapi/rfq-backend-internal.openapi.json` and
  generated into `api/rfqbackendinternal`, so the shared discounts client calls the internal paths
  directly. RFQ uses it through `internal/liquidlane/discounts`; LIFI reuses the same client and
  validation for its discount-backed fills. Covered by httptest assertions.
- The `{adapter, tokenToRedeem}` discount-resolve selector exists in TS types but is unused by
  execution (both sides resolve by `discountId`); Go omits it. Cosmetic.

- **Poll-only** — the `/notify` push endpoint was removed from the TS filler; the Go port has no
  `/notify` route, no wake channel, and `source` is always `"poll"`.
- **Backend field names** — the backend's executable order view emits **`protocolSignature`** (not
  `signature`); `backendOrder.ProtocolSignature` decodes that key. Discount payloads use **`adapter`**
  (not `vault`): `discountTerms`/`discountListItem` parse `json:"adapter"`; the on-chain
  `Discount.vault` slot is then filled from that adapter address (positional binding name unchanged).
  A wrong tag here silently zero-fills and breaks every fill, so these are pinned by tests.
- **Fill-time discount filter** — native recovery first accepts only native discount domains:
  `discountPrecision` must be `1000000`, including for older native adapters. Missing, connector (`100000000`),
  and unknown domains are rejected per offer before any `adapter.vault()` read, so they cannot abort
  native fills from a mixed backend listing. It then keeps discounts where the adapter is whitelisted,
  `tokenToRedeem == tokenIn`, and the adapter is not already permissioned; the `asset == tokenOut`
  check is left to the strategy evaluator (no extra collateral pre-filter). Connector execution remains
  owned by the configured Merkle recipe path.
- **Adapter whitelist** — the configured `adapters` set scopes both quotes and fills in either mode.
  This deliberately tightens the older TS recovery behavior: an internal filler with configured adapters
  no longer searches unrelated advertised venues. Internal fillers with no list retain native discount
  discovery, filtered by explicit precision before on-chain resolution. External mode still requires
  adapters and direct authorization; internal mode can use signed discounts without direct authorization.
  The fill-time resolved-discount ↔ strategy-leg adapter equality check remains unconditional:
  mismatch fails the order before submission; an open order can be re-evaluated on a later poll.
- **`requestId`/`quoteId`** carry `format:"uuid"` to mirror the TS `z.uuid()` inbound validation.
- **Validation status code** — Huma returns **422** on schema violations vs the TS filler's **400**
  (see §2). The reject is identical; only the code differs.
- **LiquidLane adapter.** Each adapter belongs to one vault. Reads are `paused()`,
  `vault()`, `marketMaker()`, `isFiller(marketMaker, filler)`, `getMaxAssets(tokenToRedeem)`,
  `getMaxRate(tokenToRedeem)`, and `getAmountOut(tokenToRedeem, amountIn)`.
  Collateral is `IERC4626(vault).asset()`; authorization is `marketMaker()` /
  `owner()` / `isFiller()` == executor. The bindings come from a standalone
  `core-mirror` build (`CORE_MIRROR_ABIS`). The swap-side `ILiquidLaneAdapter` (RFQ)
  and read-side `LiquidLaneAdapter` (core-mirror) ABIs remain separate.
- **`Executor.fill`.** `swapInputs` are `(address adapter, (recipient,tokenIn,amountIn,
  amountOut) swap)[]` and `discountSwapInputs` are `(address adapter, (discount{tokenToRedeem,…},sig,
  protocolDeadline), protocolSig, recipient, amountIn)[]`. The golden test pins selector `0x2b137442`.
- **OpenTelemetry.** Ported as fleet-wide tracing; see [TRACING-PLAN](TRACING-PLAN.md). The TS
  filler's unused `@opentelemetry` deps were never the reference; the backend's devkit setup was.

### Backend OpenAPI spec (vendored)

The RFQ backend serves its spec at `/api/v1/openapi.json` (hono-openapi, generated at runtime). It is
vendored at `openapi/rfq-backend.openapi.json` as the contract-of-record the `rfqbackend` client is
generated from, and refreshed with `make refresh-rfq-openapi` (`RFQ_OPENAPI_URL=...`).

- Regenerate both documents from the matching backend source via its
  `createOpenApiDocument` and `createInternalOpenApiDocument` exports, or refresh them
  from a backend running that source. The daily drift check compares the vendored
  documents with the URLs registered in `hack/schema-sources.json`.
- vault-solver `stage` vendors the rfq-backend `stage` contract, while `swap.symbiotic.fi` serves
  rfq-backend `main`. Since symbioticfi/rfq-backend#430 (recipes, `recipeExecutor`,
  `discountPrecision`, read here since #221) the two differ, and prod also has solver discounts
  (symbioticfi/rfq-backend#450) that backend `stage` does not. Both registry entries carry an
  `expectedDrift` digest of today's prod documents, so the daily check stays quiet only while prod is
  unchanged. Once rfq-backend `stage` is promoted, re-vendor from the live URLs, regenerate both clients and
  remove the entries.
- **Generated Go client (`api/rfqbackend/`).** The spec now carries `components` schemas with `$ref`s
  (the earlier hono-openapi all-inlined limitation is fixed), so the client is generated with the Java
  **openapi-generator** (`make refresh-rfq-client`) — the only generator that ingests this OpenAPI 3.1
  spec (`oapi-codegen`/kin-openapi and `ogen` both reject its numeric `exclusiveMinimum` + `type:[…,null]`
  unions; see the Makefile note). `backend.go` is now a thin adapter that calls the generated client and
  projects its models into the solver's internal domain rows. Two deliberate carry-overs: the generated
  client embeds the spec's `/api/v1` path prefix (so `backendUrl` is the host root), and the
  `ResolveDiscountResponse` `anyOf` union is consumed via its single shape (the batch shape is accepted
  only when it contains exactly one entry — fail closed). `apitypes.go` is unchanged: it is the filler's
  own inbound `/quote` server contract (Huma validation tags), not a backend-client type.

### Discount HTTP correlation

Discount publish, listing and resolution bodies contain only discount data. The
backend's existing request ID is carried in `X-Request-Id`, including on errors;
it is not duplicated in a JSON `requestId`. The shared discount client reads the
header into its diagnostic `RequestID` field. There is no fallback to a body ID.
Public and internal clients are regenerated from the matching backend OpenAPI
specifications when this contract changes. Deploy these generated clients with
the backend header-only contract so resolve-union decoding no longer requires the
removed body field.

Merkle connector acquisition is owned by `internal/solvers/merkle/rfq` over the shared `internal/liquidlane/connector` core, as described in [RFQ-MERKLE.md](RFQ-MERKLE.md). The backend uses an optional `recipeExecutors` list for each connector: absent means native adapter; present means connector. It estimates capacity from recipe reads and checks current roles with batched RPC calls, without scanning historical block ranges or fetching curator permission trees. Advertised maxAssets is a read estimate; exact ordered funding and settlement are validated by the solver's complete outer fill simulation. It supplies `maxAssets`, price, token decimals and discount precision in quote inventory; account and recipe identities stay internal to backend capacity filtering and local solver caches. The solver chooses native behavior from local `adapters` configuration or Merkle behavior from local `recipeExecutors`; configuring both fails startup. Merkle mode derives each payment connector from its committed recipe and shares the existing Merkle fill component. Overlapping recipes use one account/asset capacity within each quote, and awards select a configured executor with the matching connector and RWA. The solver resolves account and a unique compatible executor from its startup cache, including pinned RWA swap permissions, without quote-time I/O. Multiple compatible cached recipes are declined. Backend quote and liquidity capacities use the minimum across applicable recipe alternatives; failed capacity reads suppress the connector. Pending signed work holds the signer fence; confirmed fills persist account/asset inclusion watermarks that reject older quote snapshots (see RFQ-MERKLE.md). The Merkle execution path reads the unchanged original recipe from `SetRecipe` only at the executor's known publication block, fetches the existing permission tree, verifies current roles and simulates the complete outer RFQ fill. It uses the shared chain reader without a separate publication indexer URL. The recipe commits one signed swap with the awarded amount and payment as inputs 0 and 1; no capacity metadata or embedded proofs are added. Include that asset's original issuer grants when redemption is required; route failures never fall back to custody.

Conditional connector discounts use an `LLTR` nonce header with a 16-bit tier
count and a 16-bit tier index starting at one. The RFQ backend derives the gross
oracle bounds from the published recipe and includes them in quote inventory.
The solver converts the inclusive lower and exclusive upper cutoffs to input
limits at the snapshot price, then prices them through the existing route and
shared funding constraints. Resolution sends the configured recipe executor.
The solver compares the returned hash to the active recipe and verifies the
gross payout of the actual leg before it assembles and simulates the swap.
When a strict greedy split leaves input uncovered and a route has a minimum
input, the solver searches up to 1,024 candidate choices for a feasible split.
It can decline a feasible split if that search reaches its budget first.

Full Merkle RFQ deployments poll and reserve queued awards while the SDK transaction
manager signs and reconciles the single in-flight fill. Queued payouts reduce quote capacity by
funding account and output token. On submission, the prepared spend replaces that award's
estimate. The quote path requires a ready manager and a completed reservation refresh
within the last two minutes. Preparation uses a separate deadline. Both phases reuse
complete split pricing reads while the observed block and connector listings match.

Quote-only Merkle deployments use that same startup discovery and require `curator.url`
for read-only permission access. Initialization errors abort startup; there is no separate
backend-list discovery or retry loop. Quote-only construction skips the fill signer and sender
after creating the permission source, so quotes and fills share the same permitted routes.

### Optional token log metadata

RFQ shares the existing chain metadata cache. Startup warms tokens from trusted
configuration and resolved adapters asynchronously under the cancellable solver
lifetime context. A quote never schedules metadata work, including after a positive
decision. Missing metadata remains unknown and cannot change quoting or pair
metric eligibility.

### Coarse transport metrics and pair events

RFQ means this repository's Symbiotic `rfq-filler`, not UniswapX RFQ. The shared
`solver_bot_quote_results_total{solver,result,reason}` counter records one completed HTTP result.
Huma validation locations still map passively to deterministic bounded reasons; API validation,
auth order and trading decisions are unchanged. No token identity/amount histogram or quote amount
workflow series is exported. Token-address fill amount counters are removed;
fill quantities remain structured logs while bounded fill counts/freshness keep their existing semantics.

`quote result` remains a planner decision. `quote response returned` is emitted after a successful
200/nonempty/error-free HTTP write, independently of Prometheus being enabled. Failed writes and
panics cannot produce that return event. A successful planner decision is not proof of a write.
`quote awarded` remains the backend assignment observation. A new `quote award pair verified` event
records the directed pair and order/quote/chain identity after the existing fill planner validates
exact current candidates and input policy. One flag in the existing TTL-owned order record suppresses
repeat observations; no extra RPC, history cache or execution decision is introduced. This event needs
no prior quote log for pair attribution. Consumers must deduplicate deployment/chain/order identity
and distinguish assignmentObservedAt from later verification time. Early refusals before candidate
validation remain unscoped; this does not establish that a configured pair is unsupported. Policy,
adapter/request inventory and existing candidate validation remain the trading authorities; the
added proof is diagnostic only. Arbitrary unproven token/amount detail is omitted. Missing validation,
sampling and retention prevent complete totals. Fills remain separate.

The stage dashboard templates are deliberately retained unchanged; their token/pair metric consumers
need separate migration. No new database, RPC lookup for rejected arbitrary tokens, dashboard-query
harness or dashboard publication is introduced.

Supported directed pair aggregates use `solver_bot_pair_events_total`, separate from the coarse
HTTP total. Final HTTP result, verified award (existing order-record flag), and successful owned
mined receipt boundaries are preserved. Configured adapter directions are optionally resolved once
in the background into an immutable slice; until available, current validated candidates remain the
proof. This never delays serving or adds arbitrary input RPCs. Policy gates direction observations;
zero liquidity does not invalidate a resolved structural route. No counter reset, learned request
registry or token cap is introduced. Cardinality follows supported route history × fixed outcomes,
not quote IDs/count. Replica-local award observations are not globally unique economic wins.

### Rejection reasons

Every quote decline, fill skip and order failure names the check that failed and the values it
compared, in its log line, its span decline and the order's `LastError`. Inventory dropped before
the strategy (pair mismatch, discount offer filters, adapter quote and discount checks, connector
checks, no unreserved capacity) is recorded on a per-plan `inventoryDrops` trace: each drop logs
at V(1), and the plan keeps counts by reason plus the last drop with its values. A fill whose
strategy fails appends a summary to its failure reason:
`(<n> configured vaults, <a> of <r> direct inventories authorized, <d> discount inventories
[(list discounts failed: <err>)], <c> candidates from <i> inventories, dropped: <reason> x<k>, ...;
last: <decline with values>)`. A `listDiscounts` failure no longer silently empties the discount
set; it shows up in that summary while the fill proceeds on direct inventory. Quote-path declines
name only configured adapters, never unproven request tokens.

### Per-vault Merkle authority

Merkle RFQ recipes may name a per-vault OpenZeppelin AccessManager as their caller.
The RFQ integration groups discovery by the authenticated on-chain caller and uses
SDK `recipes.RouteExecution` to require an immediate RFQ Executor grant and wrap
execution. The entire Reactor fill remains the simulation and admission boundary.
This changes no generic framework, native adapter path, recipe bytes or permissions.
The implementation and focused authorization tests are complete; deployment and
operator role grants remain explicit setup steps.
