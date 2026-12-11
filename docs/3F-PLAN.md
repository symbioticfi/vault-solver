# vault-solver — Implementation Plan (v0)

> A Go service that monitors a configured selection of Symbiotic vaults and runs a
> pluggable **solver** strategy against them. The first (and currently only) solver
> implementation is the **3F Bridge Facilitator** off-chain bot. The repository is
> structured so additional solver implementations can be added later without
> touching the generic framework.

This document is the source of truth for the build. It captures the agreed scope,
architecture, and decisions. See `3F_BRIDGE_FACILITATOR_INTEGRATION.md` (sibling
repo root) §4 for the functional blueprint of the 3F solver.

The native MerkleAccount API-key PUSH workflow is a separate `threef-merkle` solver,
with 1..256 recipe executors, one shared sender and one broker/default maker. See [THREEF-MERKLE.md](THREEF-MERKLE.md).
It does not use this adapter solver's discovery, signatures or liquidity strategies.

---

## 1. Scope

- **In scope:** the off-chain Go bot, serving **multiple `BridgeFacilitatorAdapter`s** — auction
  discovery, **per-auction multi-adapter coverage**, offer pricing/sizing/signing (signed payloads),
  on-chain reads for liquidity, position reconciliation, and redemption.
- **Out of scope:** the on-chain `BridgeFacilitatorAdapter` (Solidity, consumed via generated ABI
  bindings) **and its 3F onboarding**. In the new model each adapter is deployed and registered with 3F
  **as a facilitator by its own vault creator**, who then sets this solver's signer as the adapter's
  **EIP-1271 signer**. The bot registers nothing with 3F and holds no API key.
- **Target networks:** Ethereum mainnet (`chainId 1`) by default; 3F Sepolia dev
  (`chainId 11155111`) requires explicit API, RPC and contract configuration.

---

## 2. Confirmed decisions

| Topic | Decision |
|---|---|
| Language / toolchain | **Go 1.26** (module declares `go 1.26`; toolchain auto-fetch) |
| Logging | **`logr.Logger`** interface throughout, backed by **zap** via `zapr`; only `main` wires the backend |
| Metrics | Prometheus (`/metrics`); `logr` keeps the logging dependency swappable |
| License | _TBD — not yet added_ |
| Contract bindings | **abigen over vendored ABIs** in `api/abi/` (ABIs copied from `forge build` output, not hand-curated). `make refresh-abi` re-vendors from a Foundry `out/` dir; build stays hermetic off the committed ABIs. |
| API client | **openapi-generator (Java)** over a vendored OpenAPI snapshot in `openapi/`. `make refresh-openapi` re-pulls the live spec. |
| Adapter scope | One solver serves adapters from exactly one source: an explicit `adapters` list when present, otherwise a dynamic set discovered from a configured on-chain `IAdapterFactory`. Factory enumeration has a hard 2,000-entity limit and returns an error above it. The snapshot is refreshed before every auction-discovery pass; either source is filtered by `offerSigner`, non-zero vault, and non-zero asset. Per auction every eligible adapter offers the **full requested amount** within its own capacity; adapters bid independently and never split an auction between them. **1 adapter per offer, no aggregation within an offer** (a single offer is never split across adapters). |
| Persistence | **Stateless + periodic on-chain resync.** No DB. Open requests come from enumerating `adapter.requests(i)` (per adapter); redemption readiness from `canWithdraw()`; auctions/offers from the 3F API. Optional live-log subscription is a latency optimization only, never on the critical path. |
| Key management | Env/file private key behind a pluggable **`Signer`** interface (KMS/remote-signer can be added later without touching call sites). This key is the **EIP-1271 signer every served adapter trusts** (each adapter's owner sets it on-chain): it signs offers with `maker = adapter`, and the adapter's `isValidSignature` authorizes them. The same EOA is the tx-sender for `multicall(finalizeRequest…)` (via the shared `txmanager`). |
| Multi-solver shape | 3F logic fully encapsulated in its own package; a name→factory **registry** selects the impl from config. A **shared `txmanager`** owns on-chain sending so solvers never race on nonces. |

---

## 3. Why view-only monitoring is sufficient

Everything the bot needs is reachable from view functions + the 3F API:

| Need | Source | Type |
|---|---|---|
| Open request count | `adapter.requestsLength()` (single read) | on-chain view |
| Open request set | `adapter.requests(i)` enumerated `0..requestsLength()-1` | on-chain view |
| Per-request valuation | folded into `adapter.totalAssets()` (values each request's PT/YT live) | on-chain view |
| Funding headroom | `adapter.getMaxAssets()` (min(limitOf − totalAssets, withdrawable), 0 if sweep pending) | on-chain view |
| Redeem trigger (loan ready) | `IVaultController(request).canWithdraw()` across the enumerated `requests(i)` | on-chain view |
| Offer won / consumed | next `requests(i)` resync | on-chain view |
| Auction discovery + offer status | `GET /v1/auction`, `GET /v1/offer` | 3F API (off-chain) |
| Redemption completion | successful owned `multicall(finalizeRequest…)` receipt; `redeem/success` counts submitted requests | self-observed |

Trade-off accepted: view-only loses *latency* (learn of consume/repay on the next
poll tick) and *historical analytics*. Neither matters for 3F — funding pull time is
known hours ahead, repayments land 24h–30d+ out, and there is no sub-second deadline.
No historical event indexer, no DB.

---

## 4. Repository layout

```
vault-solver/
├── cmd/vault-solver/                # bootstrap: config → chain → signer → solvers → txmanager init → run
├── internal/
│   ├── config/                    # env + YAML loader; per-instance VAULT SELECTION; two-stage solver decode
│   ├── chain/                     # GENERIC eth client primitives (Dial, ChainID). Solver-specific
│   │   │                          # reads (e.g. vault/adapter liquidity) live in the owning solver.
│   ├── signer/                    # Signer interface + local (env/file key) impl  ← pluggable
│   ├── txmanager/                 # SHARED nonce-serialized tx sender  ← shared infra
│   ├── solver/                    # generic Solver interface + registry + engine (solver-agnostic)
│   ├── solvers/bridgefacilitator/ # ALL 3F-specific logic, encapsulated
│   │   ├── solver.go  config.go  apiclient.go  auctionview.go  offercache.go
│   │   ├── offer.go   eip712.go  chainreader.go  redeemer.go  strategy.go
│   │   ├── strategies/            # pluggable decision layer:
│   │   │   ├── registry.go        #   package strategies — registry/factory
│   │   │   ├── types/             #   OfferInput/OfferOutput + Strategy interface
│   │   │   ├── default/           #   in-process default strategy (owns sizing/selection)
│   │   │   └── webhook/           #   external-decider adapter
│   ├── observability/             # logr+zap setup, prometheus, /healthz /readyz
│   └── version/
├── api/
│   ├── abi/                       # vendored *.abi.json (copied from forge build)
│   ├── bindings/                  # abigen output (committed), grouped per integration:
│   │   ├── 3f/{adapter,request,vaultcontroller,whitelist}/  # 3F-specific
│   │   ├── adapterfactory/         # shared IAdapterFactory registry surface
│   │   └── vaultv2/                # shared Symbiotic core, reused by every integration
│   └── threef/                    # openapi-generator (Java) output (committed)
├── openapi/3f-bf.openapi.json     # vendored OpenAPI snapshot
├── config/{3f,rfq,redstone-oev}.example.yaml   # one annotated example per solver
├── deploy/{Dockerfile,docker-compose.yml}
├── .github/workflows/ci.yml
├── .golangci.yml  Makefile  go.mod  README.md  .gitignore
```

---

## 5. Shared infrastructure

### 5.1 `txmanager` — nonce-serialized sender

3F packs redemption calldata with `adapter.PackMulticall(finalizeRequest…)`, submits it to the shared
manager and consumes `txmanager.Result`. Admission, nonce ownership, fee policy, replacements,
confirmation and shutdown are defined in the [transaction manager plan](TXMANAGER-PLAN.md).

`abandoned`, `nonce_conflict` and `nonce_consumed` are expected unknown-execution results; their terminal
result does not prove a successful redemption. The next normal redemption poll reads `canWithdraw` again and constructs a
fresh batch; completed requests are excluded. This account-level recovery does not coordinate signed
offers, offer counters or capacity promises across independent processes; see the [replica plan](REPLICA-PLAN.md).

Each redemption's `Request.ObserveReceipt` captures only the metric pointer and capped submitted batch
size. Normal successful inclusion and a late canonical successful owned receipt at the configured
confirmation depth record the same `redeem/success` count and freshness through the manager's bounded
process-local hash deduplication. Late observations do not rescan requests or update backlog/active-state
gauges. The current metrics do not report realized loan gains or losses; the vendored `FinalizeRequest`
event contains only the finalized request address.

Reverts are decoded with the 3F adapter, adapter factory, lens and VaultV2 ABIs (`reverts` in
`chainreader.go`): failed multicall reads, the redeem gas estimate, and a mined redeem revert, which the
request's `RevertDecoder` lets the txmanager replay and name. Every reader sub-call sets `AllowFailure`,
because a required sub-call that fails makes Multicall3 replace its revert with `Multicall3: call failed`. 3F API rejections name the field and value
that failed validation, never the response body, URL or key.

An occupied local transaction lane pauses new 3F commitments: offer
discovery exits before chain/API planning, and lane readiness is checked again immediately before each
`createOffer`. Existing offer tracking, auction reconciliation, and redemption continue so contention does
not block recovery work.

> The **offer signer** (EIP-712, off-chain) and the **tx sender** are distinct protocol roles, but the
> current framework backs both with the same `Signer`/EOA. txmanager owns only the on-chain nonce.

### 5.2 `solver` — generic interface + registry

```go
type Deps struct {
    Chain     *chain.Client
    TxManager *txmanager.Manager
    Signer    signer.Signer
    Log       logr.Logger
    Metrics   *observability.Metrics
    ReportFatal func(error)
}

type Solver interface {
    Name() string
    Run(ctx context.Context) error
}

type Factory func(raw yaml.Node, deps Deps) (Solver, error)
```

A `registry` maps name→`Factory`. The 3F package self-registers in `init()`; `main`
blank-imports it (`_ ".../solvers/bridgefacilitator"`) — the only line referencing 3F.
Adding a future solver is a register + config switch, no framework edit. Solvers require txmanager by
default; an externally submitted integration can implement `RequiresTxManager() bool` and return false,
so an external-only process does not initialize or start the nonce lane.

---

## 6. Configuration & per-offer adapter selection

Two-stage decode keeps solver config encapsulated. The generic layer reads only
`solver.name` to pick the impl and keeps `solver.config` as a deferred `yaml.Node`;
the chosen solver decodes it into its own typed struct.

Schema refresh, drift monitoring, the annotated example and opt-in live checks use production
3F by default. API adapters combine the configured origin with the generated schema's default
server path (`/v1`); the schema owns endpoint paths.

```yaml
chain: { rpcUrl, writeRpcUrl?, chainId, rpcFallbackUrls? } # HTTP(S) endpoints
signer: { keyEnv: SOLVER_PRIVATE_KEY }     # the EIP-1271 signer every served adapter trusts
txManager: { confirmations: 2, maxFeeGwei, broadcastTimeoutMs, replacementIntervalMs, pendingTimeoutMs, shutdownTimeoutMs, horizon }

solvers:
  - name: 3f-bridge-facilitator             # ← registry key: selects the impl
    config:                                  # ← opaque to framework; typed by the 3F package
      apiBaseUrl: https://bf.3f.xyz
      strategy:
        name: default                        # default local strategy, or webhook
        config: {}
      adapterFactory: "0x…factory"             # used when adapters is omitted; max 2,000 entities
      # adapters:                               # optional exclusive override; factory is not queried
      #   - "0x…adapterA"
      redeem: true                            # optional (default false: no redeem loop)
      redeemBatchSize: 10                     # optional (default 10)
      httpTimeout: 30s                        # optional
      intervals: { discover: 5m, redeemPoll: 5m, reconcile: 15m }
```

`apiKeyEnv` and the single `adapter`/`vault`/`exposure` keys are **gone**: there is no API key, and each
adapter's **vault + collateral are resolved on-chain** (`adapter.vault()` / `vault.asset()`) and its
**per-request caps are read on-chain** (`minYieldPerRequest` — kept in exact ppm for the offer floor
check and sent as ppm on the webhook wire (the webhook derives bps itself if it needs it);
`minAssetsPerRequest`; `maxAssetsPerRequest` — set via `setLimitsPerRequest`) — config carries the
adapter factory plus an optional exclusive adapter list. When `adapters` is present, the solver resolves
only those entries and does not query the factory. When it is omitted, the solver reads
`totalEntities()` + `entity(i)` for every registry entry on startup and before each discovery pass, then
resolves every candidate. A reported count above the hard 2,000-entity limit returns an error. A
factory-backed deployment may start with a successful empty snapshot and keep running; an
explicit-list configuration still fails startup if none of its adapters validate. A later whole-refresh
RPC failure preserves the last-known-good snapshot; a successful refresh replaces it, so signer changes
remove and can later re-add an adapter. Before every offer pass the solver reconciles its live-offer
cache against the 3F API (per adapter): it re-lists each adapter's live offers and replaces that
adapter's cache wholesale, so coverage reflects offers made out of band — a manual re-offer, a second
instance, or a server-side cancellation — and it never double-offers an auction it already covers. A
`SUCCEEDED` offer stops being live once the adapter's on-chain `requests[]` lists its request contract:
the loan is funded, so `getMaxAssets` and `requestsLength` already account for its principal and slot
and it must not reserve them a second time. A `SUCCEEDED` offer the chain does not list yet stays live. An adapter's offer that 3F
has not accepted yet (status `SUBMITTED`) is re-evaluated every pass against the budget it would free and
the adapter's current parameters: when capacity has grown since it was placed (another of its auctions
cancelled or expired, more fundable liquidity) and it can now cover more of the request, or its price no
longer matches the adapter's `minYieldPerRequest` (a raised floor the live price fails, or a lowered floor
that leaves it above the new target), the solver re-posts the offer with the new terms, signed with the
live offer's own nonce so `POST /v1/offer` updates that offer (3F confirmed an update is keyed on the same
`auctionId`, `maker` and `nonce`) and the Request contract, which consumes at most one offer per maker nonce,
can never fund both the old and the new signature. Only a `SUBMITTED`
offer's nonce is ever reused, and when 3F lists several unexpired offers on one auction the open one is
the one kept, so a funded or minting sibling cannot hide it. It shrinks an offer only
for an auction that solves sooner (below), and leaves accepted offers alone. Liquidity goes to the auction that solves first (SYM-1022):
the strategy is one plan per pass, worked out per adapter as if none of the adapter's open offers
were listed. It sizes the auctions by `solve_start_time`, earliest first, then those with no solve
start, then those already solving, and the adapter reserves each result before the next auction is
sized. Equal solve starts go by auction ID: an order that never changes cannot move liquidity back
and forth. An open offer whose auction solves within `solveStartLock` (default strategy config,
default 5m) or is already solving is left as it is, its principal committed like an accepted
one's: a re-post that close could race the solve. The lock replaced the minimum gap between solve
starts the issue first asked for (2026-12-07): keeping an allocation inside a gap needs the plan
to track what every open offer holds, and the gap was there to keep re-posts away from the solve,
which the lock does directly. An offer is reduced only when an auction sized before it got a new
or larger offer: liquidity reading short or a lowered limit never reduce it by themselves (a loan
the chain already counts can still be listed live for a pass, which counts it twice). The plan is then compared with the open offers: more
principal or a stale price is a re-post, a displaced offer is re-posted smaller. A shrunk offer
is an ordinary re-post: the smaller principal, the return a new offer of that size would carry
(floor plus partial-consumption margin inside the auction bounds, checked by `ValidateYield` in the
strategy and again by the solver before signing), signed under the live offer's nonce so 3F
replaces it and the Request contract can consume only one of the two signatures. 3F resizes
an existing offer down in an update as it does up (confirmed 2026-12-08). The smaller principal is
also capped at the adapter's current `maxAssetsPerRequest`, so every re-signed offer passes
`onRequestConsumed` as a new one would (size limits, `minYieldPerRequest`, expiration). The chain
does not revoke the larger signature: it stays consumable under the same nonce until it expires or
one of the two is consumed, so 3F replacing it off chain is what frees the liquidity, as with a
cancel. If it were consumed it is still bound by the adapter's own limits and allocation. The offer is cancelled
instead only when nothing is left for it, the rest is under the adapter's `minAssets`, or no valid
price exists at that size. A request slot moves the same way: an open offer the plan may resize
does not count against `maxConcurrent` until its own auction is sized, so at the limit an earlier
auction takes the slot and the later offer is cancelled, a slot having no smaller size to keep.
As with liquidity, an adapter over its limit for any other reason cancels nothing. The solver cancels through `POST /v1/offer/cancel`, signed per adapter
with the `CancelOffer` EIP-712 type like the offer listing. A reallocation is one pass: the solver sends the plan's cancels, then
its smaller re-posts, then every other offer. Nothing is promised twice because an adapter whose
cancel or smaller re-post failed gets no further offers in that pass; they were sized on it.
An accepted offer, or one whose auction
solves within the lock, is never changed, an auction already solving is bid on only with what the
others leave, and an auction with no solve start ranks after those that have one. One whose solve start is set but is not an RFC 3339 time is dropped with the incomplete auctions, logged at error: it is not bid on, and an open offer on it stays as listed and committed. The webhook strategy receives `solveStart` per
auction and cannot return cancels. The
1-2 minute poll is authoritative and always surfaces our own just-submitted offers, so any pair not in
the fresh listing is gone and dropped (no local record is kept between passes). Funding headroom is the adapter's own
`getMaxAssets()` (it folds in the delegator's per-adapter `limitOf`, the vault's `withdrawable`, and
any pending sweep), so the bot reads no separate sleeve cap. Concurrency is the contract's
`MAX_REQUESTS` constant (50), mirrored as a bot const. A signed offer's `expiration` is anchored to the
auction's `solve_start_time` plus a configurable `offerExpiryBuffer` (default 2h), never earlier than
`now + buffer`, so the offer stays valid across the whole solve window regardless of when it is signed
(not a fixed TTL from wall-clock).

### Per-auction adapter coverage and strategy split

Each discover tick lists open auctions (public, unauthenticated), then for each auction lets every
eligible adapter offer the **full requested amount** within its own capacity, in a single pass:

1. **Solver-owned snapshot** — the solver lists auctions, reconciles its live-offer cache against the
   API and reads each configured adapter's liquidity/exposure in Multicall, prunes the cache, and builds
   a compact strategy input.
   The input contains only raw facts — adapter snapshots (liquidity and on-chain caps), normalized
   auction snapshots, and the live offers the solver already holds. It does not include raw generated
   API DTOs, and the solver computes no capacity, joins, or candidate scoring.
2. **No solver-side decisions** — the solver does not size offers, join adapters to auctions, filter
   eligibility, or rank anything. It provides raw adapter caps and auction facts; the strategy owns
   every decision (sizing, collateral/live-offer/min-yield eligibility, ordering, and cross-auction
   budget accounting) built from those facts.
3. **Strategy decision** — the strategy interface is `DecideOffers(ctx, OfferInput) (OfferOutput, error)`,
   where `OfferOutput` carries the offers to post, the open offers to cancel and the skip reasons
   (`type OfferOutput struct { Offers []OfferExecution; Cancels []OfferCancel; Skips []OfferSkip }`).
   The selected strategy receives:

   ```go
   type OfferInput struct {
       Now        time
       Adapters   []AdapterSnapshot
       Auctions   []AuctionSnapshot
       LiveOffers []LiveOffer
   }

   type AdapterSnapshot struct {
       ID            string
       Adapter       address
       Vault         address
       Collateral    address
       Fundable      uint256 // getMaxAssets()
       OpenCount     int     // requestsLength()
       MaxAssets     uint256 // maxAssetsPerRequest, 0 = reject-all
       MinAssets     uint256 // minAssetsPerRequest, 0 = disabled
       MinYieldPpm   uint256 // minYieldPerRequest in ppm — exact on-chain floor (also sent on the webhook wire)
       MaxConcurrent int      // MAX_REQUESTS
   }

   type LiveOffer struct {
       AdapterID string
       AuctionID int64
       Principal uint256 // decimal string on the webhook wire
   }
   ```

   It returns ordered execution offers:

   ```go
   type OfferExecution struct {
       AuctionID      int64
       Request        address
       Maker          address
       Principal      uint256
       ExpectedReturn uint256
       Reason         string  // optional, strategy-supplied context
   }
   ```

   The default local strategy: size auctions by solve start, earliest first, filter adapter eligibility (collateral
   match, no live offer for the pair, the auction max rate can reach the adapter's `minYieldPerRequest`),
   compute each adapter's capacity from its raw caps, order by available capacity (largest first), and
   size each adapter's offer to `min(capacity, amountRequested)`. Adapters are independent makers: one
   adapter's offer, live or new, never shrinks another's on the same auction. Commitments are tracked per
   adapter across the pass, initialized from live offer principals and slots, including auctions absent
   from the current listing. Each
   offer is **priced at the higher of the auction minimum and the adapter's `minYieldPerRequest` floor plus a partial-consumption margin** of
   `max(2, ceil(principal/1e6))` base units (~1 ppm). A floor-exact offer reverts `TooLowYield` whenever
   the keeper consumes it partially, because `consume()` pro-rates the return with floor division while
   the floor check rounds up (mainnet tx `0xc637…8386`: 30,000.035 USDC at the 190 ppm floor consumed at
   29,946.365238 delivered one base unit under the requirement). The margin guarantees any consumption of
   at least half the offer — and, above 2e6 base units of principal, anything down to the 1e6-unit ppm
   quantum — clears the floor for any ppm value and token scale. When the margin would exceed the
   auction's max rate but the max rate itself clears the floor, the offer is priced at the max rate
   (keeping the margin that fits); a pair whose floor exceeds the max rate is skipped. The submission
   loop re-checks every strategy's offers (default and webhook) against the exact `minYieldPerRequest`
   and auction bounds before signing. 3F requires at least a quarter of the lowest ramp APR but only
   exposes the current maximum. Both native and Merkle solvers conservatively use `maxRate / 4`
   as the minimum. This can exceed the true minimum as the ramp increases. Missing or invalid rates
   cannot be priced. The minimum return rounds up; the maximum rounds down.
   From 3F's APR switch (23 Oct 2026) `maxRate` is an annual rate and every auction carries
   `rateBasisSeconds` (a year for new auctions, the old settlement delay for ones created before);
   `expectedReturn` covers that basis, so both auction bounds are scaled by `basis / year`
   (`types.ExpectedReturn`, `types.ValidateYield`). A response without the field is pre-switch and keeps
   the per-term pricing; a negative field skips the auction.
   The on-chain `minYieldPerRequest` floor is compared to the raw `expectedReturn` exactly as the
   contract does, so on annual auctions it is an APR floor and must be set as one. `rateBasisSeconds`
   is on the webhook wire too.
   Capacity is `min(min(getMaxAssets, maxAssetsPerRequest), fundable − committed)` gated by the
   concurrency and `minAssetsPerRequest` limits; `maxAssetsPerRequest` is an always-active ceiling (`0`
   means no capacity). A `webhook` strategy posts the same JSON input to an external decider; big
   integers are decimal strings and unknown response fields are rejected.
4. **Side effects** — the solver treats the strategy as trusted. It does not replay or revalidate the
   returned execution offers against caps. It uses the `auctionId` to recover the raw auction EIP-712 domain,
   signs the returned execution offer, submits `createOffer`, and records the live-offer cache only
   after a successful submit. Strategy output cannot set nonce or signature.

**Tracing.** Each discovery pass roots its own trace, and every offer the strategy returns gets its own
auction span beneath it. Because 3F lists every auction in one response and decides for all of them in
one call, the listing and decide stages are siblings of the per-auction spans rather than children of
one. Because the API discards the created offer id, a submitted offer's span is remembered under **two**
process-local keys: `req:<adapter>:<request address>`, the only identifiers present both at offer time
and on the settlement path, which reads an adapter's Requests on-chain (the adapter is included because
one Request can take offers through several adapters), and `auction:<adapter>:<auction id>`, which is what the
API's offer listing reports. One redeem links back to every offer it finalizes, so it is the one caller
that resolves several keys at once and records a `link_miss` per key that missed.
Spans, attributes, and quote-to-fill links for this solver are specified in
[TRACING-PLAN](TRACING-PLAN.md) §5–§6.

---

## 7. Make-driven codegen

| Target | Action |
|---|---|
| `make tools` | install pinned `abigen`, `golangci-lint` (OpenAPI uses the Java openapi-generator, downloaded on demand) |
| `make refresh-abi` | copy ABIs from `FORGE_OUT=` (jq-extract `.abi` from `out/*.json`) into `api/abi/` — manual |
| `make refresh-openapi` | curl the live spec → `openapi/` — manual |
| `make bindings` | `abigen` over `api/abi/*.json` → `api/bindings/*.go` |
| `make openapi-client` | Java openapi-generator over the vendored spec → `api/threef/` |
| `make generate` | bindings + openapi-client |
| `make lint` / `test` / `build` / `docker` | golangci-lint; `go test -race -cover ./...`; build; image |

Generated code is committed (hermetic build); refresh targets regenerate from upstream
on demand. ABIs required: `ThreeFAdapter` and `IAdapterFactory` (from core-mirror),
`IRequest`/`IVaultController`, `IWhitelist`, `IVaultV2`.

---

## 8. Build phases

Prerequisite (done). **`ThreeFAdapter` contract** — core-mirror's `src/contracts/adapters/ThreeFAdapter.sol`, ABI vendored here from the core-mirror Foundry build. This is what the bot binds against (it replaced rfq's `BridgeFacilitatorAdapter`).

0. **(done)** Scaffold + tooling — module, layout, Makefile, `.golangci.yml`, CI, README, version pkg. (LICENSE not yet added.)
1. **(done)** Codegen pipeline — ABIs vendored from `../rfq/out`; OpenAPI snapshot; `bindings` (one pkg/contract) + `openapi-client`; committed.
2. **(done)** Core infra (solver-agnostic) — config (two-stage decode), chain primitives, signer, **txmanager (+5 tests)**, solver interface/registry/engine, observability, bounded graceful shutdown.
3. **(done)** 3F solver (encapsulated) — signed-payload API client, offer sizing (now owned by the strategy layer: `getMaxAssets` headroom + per-request caps; Request authorization is the on-chain 3F whitelist), EIP-712 offer signing **+ golden-hash + apitypes parity test**, reconcile + redeemer (poll `canWithdraw` over `requests(0..requestsLength()-1)` → `multicall(finalizeRequest…)` → txmanager), exposure / no-over-commit guards. Deltas tracked in §10.
4. **(done)** Packaging + verification — README/config docs; Sepolia-dev e2e (offers won + redeemed live); multi-stage non-root distroless Dockerfile + compose (`deploy/`, ~20 MB static CGO-free image).
5. **(done) Adapter-as-facilitator + signed payloads + multi-adapter.** The new model (§1, §2, §6),
   implemented across the `bridgefacilitator` package:
   - **Dropped the API key + offer-address.** `listOffers` is now a per-adapter **signed** query (EIP-712
     `GetOffers` in an `Authorization: Bearer` header); `createOffer` sends no `x-api-key`. Removed the
     key-gen, `apiKeyEnv`, and the `ensureOfferAddress`/`setOfferAddress` onboarding. Onboarding (deploy
     adapter → register with 3F → set this signer as EIP-1271 signer) is the vault creator's job.
   - **Dynamic adapter sources + ERC-1271 offer-signer check.** When `adapters[]` is present it is the
     exclusive source; otherwise `adapterFactory` is enumerated at startup and each discovery tick, with
     a hard 2,000-entity limit that returns an error for a larger reported count. Every candidate's
     vault/collateral is re-resolved, and offer-signer authorization is validated via the adapter's own
     ERC-1271 `isValidSignature` (**not** an address match): a one-time payload is signed with the solver
     key at startup and validated against each adapter, so an adapter is kept iff its `offerSigner`
     authorizes our key — our EOA *or* an EIP-1271 contract signer; the probe is reusable across ticks.
     Successful snapshots replace the active set, whole-refresh failures retain the last-known-good set,
     and a factory-backed deployment may validly idle with zero eligible adapters. Explicit-list startup
     retains its fail-closed behavior. The live-offer cache is reconciled against the API before every
     offer pass, so out-of-band offers (manual re-offer, another instance, server-side cancellation)
     count toward coverage and are never double-offered. An open offer is re-posted when the adapter's
     capacity has grown since it was placed or its `minYieldPerRequest` changed.
   - **Per-auction multi-adapter offers** (§6): every eligible adapter offers each auction's full
     requested amount within its own capacity through the configured trusted strategy. Offer dedup, coverage, exposure, redeem, and reconcile all run per adapter.
   - Tests: strategy registry/default selection, default strategy eligibility/sizing, webhook wire shape, per-(adapter,auction) dedup and top-up, `liveCoverage`, `reconcileAdapter` wholesale replace (API-authoritative), signed `listOffers` httptest, `resolveAdapters` (incl. the ERC-1271 `isValidSignature` offer-signer probe + unauthorized-drop)
     Multicall round-trip, EIP-712 `GetOffers` golden + apitypes cross-check. The `GetOffers` type string
     and the signer's live-API acceptance are pinned by env-guarded live tests (§9).

---

## 9. Open items to confirm during implementation

- **Signed-payload API contract** — confirm with 3F the exact request shape for creating *and listing*
  offers without an API key: how a list request is authenticated/scoped to an adapter (the signed payload),
  and that 3F verifies offer creation via the adapter's EIP-1271 `isValidSignature`.
- Filtering to adapters our key is authorized to sign for is settled: the adapter's ERC-1271
  `isValidSignature` probe (§8), reused across factory-discovery ticks.
- Mainnet `RequestWhitelist` address and prod API base URL — operational onboarding inputs supplied by
  3F; the bot discovers adapter instances from their factory and does not configure the whitelist itself.
- Go module path (`github.com/symbioticfi/vault-solver` placeholder) — adjust to the real org.

---

## 10. Pending / deferred items (post-Phase-3)

Tracked TODOs and known gaps — each a scoped follow-up; none block release.

**Deferred features / known gaps:**
- **(done) Exposure / risk params are on-chain.** The per-request caps (`minYieldPerRequest` in ppm, `minAssetsPerRequest`, `maxAssetsPerRequest`) live on the `ThreeFAdapter` and are read per-adapter via Multicall each discover tick (`chainreader.go`); the bot no longer carries config exposure caps. Funding headroom is the adapter's own `getMaxAssets()` (folds in the delegator `limitOf`, vault `withdrawable`, and pending sweep), and the concurrency cap is the contract's `MAX_REQUESTS` constant — neither is a separate adapter read. Trust-minimized + curator-governed, as planned.
- **Multi-maker offers.** An auction's ask receives **one independent single-adapter offer per eligible adapter** (each sized to the full request within that adapter's capacity), but a **single** offer is still funded by one adapter. Splitting one offer across several makers (true aggregation) is deferred — needs multi-maker offer support on-chain.
- **Re-pricing live offers on rising yield.** An auction's `maxRate` can climb over time, so an auction infeasible now (below an adapter's `minYieldPerRequest`) becomes feasible later — handled, since infeasible auctions are never negatively cached and each pass re-evaluates. But a live offer placed at an earlier, lower rate is **not** re-priced upward while it stays live just because `maxRate` rose; an open offer is re-posted (at the current rate) only when the adapter can cover a larger principal or its `minYieldPerRequest` changed.
- **(done) Dynamic adapter discovery.** When `adapters` is omitted, every entry in the configured
  `IAdapterFactory` is enumerated at startup and before each discovery pass, subject to a hard 2,000-entry
  limit that errors above it. When `adapters` is present, only that explicit list is used. Either source
  is filtered to adapters whose non-zero vault/asset resolve and that authorize this solver's signer via
  the adapter's ERC-1271 `isValidSignature` (**not** an address match; EOA or contract signer).
- **Custom offer pricing/scoring.** The default local strategy bids at the auction's current `maxRate`
  and sizes by `getMaxAssets` headroom plus adapter per-request limits. Operators that need spread,
  risk-adjusted target rate, time-in-auction, or competing-offer logic should replace it with a local
  custom strategy or the built-in `webhook` strategy. The strategy returns principal and expected
  return; the solver only signs and submits the returned offer.
- **Solve-order follow-ups (SYM-1022).** A reallocation is done in the discovery pass that sees
  it, so `intervals.discover` only bounds how soon a new auction is noticed. No minimum amount is required before an offer is shrunk for an earlier
  auction. 3F resizes an existing offer up or down (confirmed 2026-12-08); the larger signature staying
  consumable on chain until the smaller one replaces it is not treated as a risk. A refused re-post is logged and the offer stays as it is.
  Webhook strategies cannot return cancels.
- **Chain transport** — HTTP(S) RPC only. The unused `chain.wsUrl` option and WebSocket/IPC RPC path were removed; reconcile/redeem remains poll-based.
- **Resolved: pre-sign redeem estimation budget.** `redeem` still submits without a request
  deadline or supplied gas limit. The shared manager now bounds initial estimation and its fallback
  by one finite read budget; an unsigned timeout returns before the lane admits new work
  ([TXMANAGER-PLAN §3](TXMANAGER-PLAN.md#3-configuration-and-time-budgets)).

**Testing and observability:**
- **Integration coverage.** `bridgefacilitator` unit coverage is ~16% — pure logic (EIP-712 golden+parity, default-strategy capacity/caps, config) is covered; the HTTP/on-chain paths (apiclient, chainreader, redeemer, Run loop) need an httptest-backed API mock + a simulated/forked chain backend.
- **Metrics.** The shared bounded workflow families report `offer/{success,error}`,
  `fill/success` and `redeem/success` events. A fill is an auction whose offer the 3F listing
  newly shows `SUCCEEDED`; the first listing after start only records the funded offers, so a
  restart counts nothing old. Token-address amount counters and their asset budget are removed;
  `offer submitted` logs retain exact atomic principal/expectedReturn, adapter and request identity.
  They do not establish deposit-token/decimal identity or exhaustive volume. The unchanged stage
  dashboard still consumes retired amount metrics and needs a separate migration.
  `solver_bot_workflow_observed_items{solver="3f-bridge-facilitator",view}` reports installed valid
  targets, offers, active requests, and redeemable requests; matching observation freshness
  distinguishes current zeroes from retained last-known-good state. Each
  complete authoritative `active_requests`/`redeemable` observation also maintains a process-local
  non-empty-since timestamp. It is retained across later complete non-empty and incomplete observations,
  cleared by an authoritative empty snapshot, and resets on process restart; it is intentionally not
  called an oldest-request age because the contract views do not expose that transition time. Its initial
  zero is ambiguous with an authoritative empty state and must be read with the matching freshness. Each
  complete target refresh publishes freshness, including a successful empty snapshot. Adapters with
  a confirmed zero offer signer, vault, or asset are excluded without making discovery incomplete;
  an entirely unconfigured set therefore produces an authoritative empty snapshot. A partial
  per-adapter read still installs the safe resolved runtime subset, but retains the previous target
  count and freshness; while that parent snapshot is non-authoritative, the derived `offers`,
  `active_requests`, and `redeemable` views also retain their last-known-good counts and freshness.
  Whole-batch discovery/read failures retain both runtime and metrics. Each redeem pass scans every
  adapter once and immediately reuses that adapter's bounded ready set for calldata, so the first send
  does not wait for unrelated scans and no Multicall reads are doubled. Only a complete all-adapter pass
  advances the aggregate observation after the sends. Malformed sub-call data withholds
  freshness while valid ready requests are still redeemed best-effort.
  Malformed live-offer status, expiration, or amount likewise withholds
  offer-view freshness and stops new offer submission until commitments are complete. The generic external-operation histogram times the fixed
  `target_refresh`, `offer_refresh`, `active_request_refresh`, and `redeemable_refresh` read phases.
  Complete (including empty), partial/last-known-good, shutdown-interrupted, and failed passes map to
  bounded `success`, `degraded`, `skipped`, and `error` outcomes. Offer strategy execution and API
  submission are outside `offer_refresh`; redemption sends are outside `redeemable_refresh`, so these
  dependency timings never absorb transaction latency. Successful API offers retain their structured
  principal/expectedReturn logs. Event freshness accompanies successful offers and redeem batches;
  transaction outcomes, in-flight requests, gas, and replacements
  remain sourced from txmanager. The API does
  not attribute consumed offers to this solver, so no speculative 3F “wins” or realized-yield counter
  is exposed. Exact names and labels are in the [README metrics table](../README.md#metrics).
