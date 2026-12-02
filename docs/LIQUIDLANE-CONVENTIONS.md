# LiquidLane conventions

LiquidLane is shared liquidity infrastructure, not a solver. This document is the compact standard for
RFQ, LI.FI, OEV, UniswapX, and any new solver that consumes `LiquidLaneAdapter` state.

## Ownership

| Package | Owns |
|---|---|
| `internal/liquidlane` | adapter/vault/route types, latest-state reads, direct authorization, ids, rate math, and the pending-capacity ledger |
| `internal/liquidlane/snapshot` | common direct/physical inventory, amount-specific fill quote, authorization, and optional gas snapshot composition |
| `internal/liquidlane/strategies` | shared quote/fill tasks and results, canonical fill routes, minimum-output distribution, gas pricing, and fill-plan validation |
| `internal/liquidlane/strategies/greedy` | RFQ-like oracle normalization plus greedy quote/fill allocation and fill economics |
| `internal/liquidlane/strategies/single` | whole-request single-source comparison using the shared task/result contract and greedy calculations |
| `internal/liquidlane/gas` | shared optional Chainlink token/native facts plus neutral acquire/allocate/deallocate/unknown route prediction from current adapter/vault state |
| `internal/liquidlane/discounts` | signed-discount HTTP client, live-offer filtering, route matching, fill-quote construction, and fresh-signature validation |
| `internal/liquidlane/connector` | Merkle-funded connector swaps: recipe route discovery and cache, connector discount framing, recipe assembly, connector inventory, outer-simulation admission, and the RAM spend ledger |
| `internal/solvers/merkle/filler` | Shared runtime of the protocol Merkle fillers ([MERKLE-FILLERS.md](MERKLE-FILLERS.md)): config, single-fill signer lane on the SDK transaction manager, connector discount selection, callback-funded swap flow |
| `internal/solvers/<name>` | cadence, caches, strategy inputs, economics, protocol messages, calldata, and execution |

The generic framework must not know about LiquidLane. Protocol execution is never shared: RFQ, LI.FI,
OEV, and UniswapX use different contracts, signatures, status models, and callbacks. LI.FI and UniswapX
do share the identical LiquidLane route-planning calculation before their local protocol adapters build
those different executions.

## Canonical model

Every route is one-way:

```text
tokenIn -> LiquidLaneAdapter -> tokenOut
```

`tokenIn` is a member of `tokensToRedeem`; `tokenOut` is `adapter.vault().asset()`. External APIs may
use `asset`, `collateral`, or other names, but adapters must map them to `tokenIn`/`tokenOut` before the
facts reach a strategy.

| Type | Meaning |
|---|---|
| `Adapter` | stable adapter, vault, output token, and output decimals |
| `Route` | stable adapter + `tokenIn` + `tokenOut` direction and decimals |
| `Inventory` | latest executable capacity/rate for one route |
| `FillQuote` | latest executable output for one concrete `amountIn` |
| `Auth` | direct caller authorization facts |
| `gas.Snapshot` | adapter-local owner/market-maker acquire balances plus vault-level shared free/withdrawable liquidity |

Core field rules:

- `MaxAssets` is the current output cap in `tokenOut` units.
- Direct inventory `MaxRate` is `getMaxRate(tokenIn)` and already includes `minDiscount`. A `FillQuote`
  derives the same fixed-point fact for its amount from `MaxAmountOut / AmountIn`.
- `Price` is the adapter oracle price read with the inventory, and `Discount` the signed ppm discount of a
  discount route. Discount `MaxRate` is `getMaxRate` at that discount, derived from both; the discounts
  backend lists no rate.
- `GrossAmountOut` is raw `getAmountOut`; `MaxAmountOut` is the executable amount after discount.
- `MinDiscount` is the adapter's current lower bound for a fill.
- `ValidUntil` is an external offer deadline. Inventory does not carry a duplicate read timestamp;
  solvers pass current chain/server time separately with each strategy decision.
- Shared values are copied at constructors and treated as immutable after entering a cache or strategy.

Stable ids are lowercase and content-derived:

```text
route:<chainId>:<adapter>:<tokenIn>:<tokenOut>
capacity:<chainId>:<vault>:<tokenOut>
candidate:<routeId>
candidate:<routeId>:discount:<discountId>
```

`CapacityID`, not `RouteID`, is the accounting boundary. Routes backed by the same vault/output pool are
not independent liquidity.

## Reads and freshness

LiquidLane reads always target RPC `latest` through `chain.Multicall` or `chain.MulticallWithTime`.
Fixed block numbers/hashes are not used for these decision reads.

With a configured liquidity lens, inventory groups token reads by adapter and calls
`getMaxAssetsBatch(adapter, tokensToRedeem)` once per adapter inside the same Multicall as pause,
rate and oracle reads. The lens performs one shared sweep/cascade calculation, applies token limits
against post-sweep account assets, and returns success/capacity in input order for each token. A
failed token remains unavailable without suppressing healthy tokens; a failed or malformed adapter
batch suppresses that adapter. Capacity math stays in Solidity and nothing is cached across calls.
Deploy a batch-capable lens and update the configured address before deploying this solver version,
or upgrade the implementation if the configured lens is a proxy. The existing single-token overload
remains in use for amount-specific fill quotes.

Gas oracle reads batch `latestRoundData`, `decimals`, and Multicall3
`getCurrentBlockTimestamp()` into one `latest` eth_call. Freshness is checked against that returned
block timestamp, not an earlier header or the process clock. This requires no future-skew allowance
and rejects timestamps ahead of the batch block. The shared oracle owns this time read for LI.FI,
UniswapX, and OEV; callers supply protocol decision times separately. `PriceSnapshot.BlockTime`
retains the batch timestamp. OEV requires it to match the timestamp of its unchanged start/end
head before publishing state; this catches a lagging fallback batch without fixed-block calls.
A matching timestamp is not a proof of block identity across different RPC endpoints.

A `chain.multicallAddress` override must implement both `aggregate3` and `getCurrentBlockTimestamp`.
The timestamp sub-call allows failure so an unsupported selector produces an explicit compatibility
error rather than reverting the whole batch. Gas-enabled LI.FI and UniswapX probe it at startup;
OEV validates it through its mandatory initial gas/state read.

Set `gas.nativeMaxAge` and each `gas.tokenUsdFeeds[].maxAge` to the feed heartbeat plus a small,
explicit publication margin. A heartbeat starts an update; inclusion can take additional time.
For example, use `24h5m` for a 24h heartbeat when five minutes is acceptable for that deployment.
Check each feed/network independently; the oracle still fails closed beyond the configured limit.

- Do not use historical block tags or require archive-capable RPCs.
- Batch related calls once per logical read. A single Multicall is internally coherent enough for current
  quoting; separate protocol reads may naturally observe adjacent heads.
- Do not attach an exact block number to latest inventory. Use decision-time chain state, TTLs, and
  protocol deadlines.
- A latest snapshot is an estimate until transaction inclusion. Strategies apply reserve, two-sided price
  movement, minimum profit, gas, and deadline padding. Execution contracts revalidate current rate and
  capacity; where the protocol permits, they clamp to a signed economic floor before reverting atomically.
- Stable metadata (`vault`, asset, decimals, redeemable tokens) may be cached. Mutable inventory is
  refreshed according to solver cadence or immediately before a fill.

Route discovery reads missing input-token decimals in one Multicall and caches successful reads.
A configured route whose decimals cannot be read reports its adapter, token and failure reason.
Within each inventory Multicall, routes on the same adapter share one `paused()` result. Each new
inventory batch reads the pause state again.

The shared reader exposes facts:

```go
ResolveRoutes(ctx, adapters) ([]Route, error)
ReadInventory(ctx, routes, trace ...DropTrace) ([]Inventory, error)
ReadFillQuotes(ctx, routes, tokenIn, amountIn, trace ...DropTrace) ([]FillQuote, error)
ReadGasSnapshot(ctx, routes, trace ...DropTrace) (*gas.Snapshot, error)
ReadAdapterSnapshot(ctx, adapter, filler) (AdapterSnapshot, error)
ReadAuth(ctx, adapters, filler, trace ...DropTrace) ([]Auth, error)
FilterAuthorized(ctx, inventory, filler, trace ...DropTrace) ([]Inventory, error)
FilterAuthorizedRoutes(ctx, routes, filler, trace ...DropTrace) ([]Route, error)
```

Every route, adapter or gas fact a read leaves out goes to the optional `DropTrace` as a `Drop` naming
the failed check; a failed sub-call names its decoded revert (`getMaxAssets reverted: InvalidOracle()`).
Without a trace the reader logs drops at V(1). `ReadAdapterSnapshot` logs every drop at V(1) and puts
those of an unresolved read in its error; a failed `isFiller` or acquire-balance read only leaves the
adapter unauthorized or the balance unset.

Implementation rules:

- Use generated `PackXxx`/`UnpackXxx` helpers and Multicall batches.
- Bound `tokensToRedeem`; reject invalid addresses, decimals, rates, caps, and discounts.
- Fail startup when a configured adapter's stable `vault`, output asset, output decimals,
  `tokensToRedeem` list, or input-token decimals cannot be resolved. Silently running with a partial
  configured adapter or route set is not allowed.
- Treat an unreadable `paused` or authorization result as unavailable.
- Treat an unreadable adapter-local `acquireBalance` as zero for gas prediction. This deliberately
  selects an allocate/deallocate/unknown route with an equal or higher gas budget.
- Skip a bad route without hiding a batch transport error.
- Direct authorization is `filler == marketMaker || filler == owner || isFiller(marketMaker, filler)`.

Block polling is allowed as a refresh trigger. Receipt confirmations and protocol epochs may also use block
numbers. The restriction is specifically against historical state calls and exact-block LiquidLane reads.

Merkle connector settlement can omit result-gated funding payloads before the
swap when idle output-token cash covers the payment at the recipe snapshot.
The solver simulates the complete settlement in order, including every split
leg. An execution rejection retries the full payload with the same signed terms.

## Strategy boundary

The solver normally reads LiquidLane through shared snapshot composition and passes immutable `Inventory` or `FillQuote` facts into the
strategy. The solver owns refresh cadence, cache replacement, transaction submission, and one zero-value-ready
`CapacityLedger` for accepted fills. Strategies receive only its aggregate reservation snapshot; they do not
maintain a second per-order ledger.
Runtime values such as current block time, the txmanager fee cap, and `gas.Snapshot` are also facts. The
shared predictor owns adapter swap route units. Amount-specific RFQ-like protocols normalize inventory
against current per-physical-route `FillQuote`s through `NormalizeOracleInventory`; they never group
oracle prices by output token because the oracle, discount floor, and executable output belong to the
adapter route. Protocol adapters then map those facts into
`strategies.QuoteTask` or `strategies.FillTask`; the selected algorithm returns `strategies.QuoteSolution`
or `strategies.FillSolution`. The `greedy` and `single` subpackages expose pure `SolveQuote` and
`SolveFill` functions using these structures. Strategy implementations, interfaces, and registration
belong to the solvers. The
[single-source algorithm](strategy-plan.md#single-source-selection) selects one candidate for the whole
request from the supplied eligible sources. Its availability in a solver's config is separate from
its ownership in LiquidLane.

`FillSolution` owns copies of selected routes and finalizes their required minimums without modifying
the allocation. The greedy engine ranks
already-priced candidates, enforces one alternative per physical route, solves exact input/output,
splits across route caps, allocates shared `CapacityID` budgets, applies explicit uncovered-input policy,
and, when an optional gas pricing model is supplied, converts a complete LiquidLane settlement gas
estimate into `tokenOut`. RFQ and UniswapX use the same quote engine. RFQ, LI.FI, and UniswapX use the
same fill engine; each then maps the solution into its
own wire response or executor plan. RFQ omits gas pricing, so its configuration and strategy payloads do
not gain gas fields; LI.FI and UniswapX supply gas pricing from their existing runtime facts. Candidate
discovery, protocol output resolution,
webhook DTOs, lifecycle, and calldata remain solver-local. A transaction-level calculation charges
settlement gas once, consumes acquire
balances per adapter, and consumes free/withdrawable liquidity once per shared vault. A strategy may reduce
all three budgets by its existing inventory reserve before route classification so a near-boundary plan is
priced as the next more expensive route. It must not add a standalone full-tx gas estimate for every route.

If the set of reads is itself strategy-dependent, inject a narrow read-only capability such as `Pricing`
or `LiquidLaneState`. Do not inject a signer, tx manager, or unrestricted chain client into the strategy.
The capability must accept `context.Context`, batch calls, return typed facts, and be replaceable by a fake.

Every fill plan crosses the same solver-owned execution boundary, whether it came from the built-in or
webhook strategy. The shared validator resolves every route reference back to a supplied candidate,
canonicalizes adapter/capacity/discount identity, checks amount totals, current output, gas floor, and
pending `CapacityID` reservations, then returns a cloned plan. Protocol deadlines, the executor's fixed
gas envelope, and wire semantics remain solver-local.

Webhook strategies should receive the same facts in their request. A remote strategy may own its own RPC
only when that deployment deliberately accepts different freshness and availability from the local path.

## Discounts and capacity

Direct and signed-discount inventory for the same route are alternative ways to use the same capacity.
Never sum them. `internal/liquidlane/strategies/greedy` encodes the one-candidate-per-route rule for quote and fill
tasks across RFQ, LI.FI, and UniswapX; execution reservations use the shared `CapacityID`.
RFQ requests normalize the backend's pair inventory. LI.FI and UniswapX allocate their complete live
inventory across routes before selecting a pair, so different token pairs share one unreserved vault budget.
Accepted-fill reservations are subtracted once before dividing that budget. RFQ reserves every won order,
not only submitted ones, and subtracts those reservations from both the backend's inventory and its fill-time
reads. Returned quotes are not themselves
reservations, so repeated matches within a pair still require fresh fill planning.
Excess input may be absorbed only into a direct allocation: direct calldata caps output, whereas a signed
discount prices the entire `amountIn` on-chain and cannot honor an off-chain output cap.

The adapter pays a swap in two floored steps: `getAmountOut(amountIn) = floor(amountIn × price ×
10^outDec / (1e18 × 10^inDec))`, then `floor(getAmountOut × (1e6 − discount) / 1e6)`. The discount is the
signed discount of a discount swap, or the adapter `minDiscount` that bounds a direct swap. No single rate
reproduces both floors for every amount, so exact pricing carries the oracle `price` and the `discount`
separately (`liquidlane.DiscountedAmountOut`, with exact minimal- and maximal-input inverses). The inventory
read takes the oracle price from `getAmountOut` at `OraclePriceProbe`, which cancels the decimal scaling,
and fails a route closed when `getMaxRate` does not reproduce it. Quote candidates built from an inventory
with a price use this model; candidates without one keep the fixed-rate model. The backend supplies the
discount, never a rate: its listing carries each discount's ppm, and every RFQ `adapters[]` entry carries
`discount` (the signed discount, or the adapter `minDiscount` on direct entries).

For signed discounts:

The backend supplies explicit `discountPrecision` for both listings and resolved terms,
including older deployments. Native offer and signature parsing requires `1000000`;
missing metadata and connector precision `100000000` cannot enter native pricing or reads.
The configured connector execution path separately requires `100000000`.

1. Treat HTTP `nonce` values as base-10 uint256 strings, parse them into `*big.Int`, and reject hex,
   signs, non-digits, and values wider than 256 bits. The EIP-712 value remains the same uint256.
2. List and validate advertised offers for quote construction, pricing them from the signed `discount`
   and the current oracle price.
3. RFQ legs price from the adapter quote at the order amount and the entry's `discount`; a direct leg uses
   the adapter's current minimum instead when that is higher.
4. Resolve signatures again immediately before fill.
5. Recheck id, adapter, tokens, deadlines, and the signed discount against the current adapter minimum,
   the only discount bound the adapter enforces.
6. Plan and reserve the full payout, `floor(getAmountOut(amountIn) × (1 − discount / 1e6))`, with the
   configured capacity buffer. Fresh signed payouts must cover the selected minimum and fit the reservation.
7. Pass a discount candidate only when the solver's executor can settle `discountSwap` atomically.

Discount discovery, parsing, physical-route matching, exact pricing, advertised fill-quote
construction, and fresh signed-term binding/deadline/output validation are shared. Solvers still own when
resolution happens: LI.FI pre-resolves a bounded candidate set and refreshes adapter state before deciding;
UniswapX plans from `discounts.AdvertisedFillQuotes` and resolves only the selected route;
RFQ receives backend candidates and resolves selected legs.
Generated executor calldata and protocol lifecycle remain solver-local.

Payout rejection errors include the fresh gross output, signed discount, payout, minimum and reservation.
Diagnostic amounts are in token base units, rates use 1e18 precision, and discounts are in ppm;
signatures are not logged.

## Solver profiles

| Solver | LiquidLane usage | Solver-local responsibility |
|---|---|---|
| RFQ | amount-specific quote and fresh fill inventory; narrow pricing capability may read during strategy evaluation | RFQ order lifecycle and Reactor/Executor calldata |
| LI.FI | latest inventory on tick/block refresh; fresh `FillQuote` for each received order | range curves, OIF contexts, exclusivity, `AllowOpen`, and immediate-fill lifecycle |
| OEV | background latest inventory stored by Morpho market id | Morpho discovery, auction pricing, safety haircut, liquidation sizing, bundle/gas/deposit accounting |
| UniswapX | latest inventory either on request or from a short-lived background cache | quote request policy, Reactor orders, Permit2/cosigner rules, auction curve, order status, and fill calldata |

3F does not use LiquidLane and should not be forced through these types. Shared code is justified by the
protocol dependency, not by making every solver look identical.

## Adding another solver

1. Resolve configured adapters into shared routes.
2. Choose latest-state refresh cadence and a stale-data policy.
3. Map shared facts into a small solver-specific strategy input.
4. Account capacity by `CapacityID` and in-flight execution.
5. Keep gas, margin, price movement, auctions, and exclusivity in the strategy.
6. Re-read amount-specific state and protocol status before sending funds-moving calldata.
7. Keep execution, signatures, wire DTOs, and failure state machines in the solver package.

The shared package provides current LiquidLane facts. Solvers decide when those facts are sufficient and
contracts enforce the final executable truth.
