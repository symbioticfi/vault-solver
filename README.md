# Vault Solver

A Go service that monitors a configured selection of [Symbiotic](https://symbiotic.fi) vaults and
runs a pluggable **solver** against them. A solver is a self-contained integration with an external
protocol that sources, prices, or routes liquidity on top of a Symbiotic vault adapter; the bot
handles discovery, pricing/signing, on-chain reads, reconciliation, and settlement for it.

The framework is **solver-agnostic**: each integration lives in its own package, registers itself,
and is selected by config — adding one never touches the generic engine. The available integrations
are listed under [Solvers](#solvers).

> **Status:** early build. Engineering guidelines: [`CLAUDE.md`](./CLAUDE.md). Per-solver scope,
> architecture, and roadmap live under [`docs/`](docs).

## Architecture at a glance

- **`cmd/vault-solver`** — process bootstrap: flags, logging, signal-driven shutdown.
- **`internal/solver`** — generic `Solver` interface, registry, and engine.
- **`internal/solvers/<name>/`** — one self-contained package per integration; all protocol-specific
  logic lives here.
- **`internal/{config,chain,signer,txmanager}`** — solver-agnostic infra: two-stage config, vault /
  Multicall3 reads, a pluggable signer, and a nonce-serialized transaction broadcaster that shares
  one unresolved signed lifecycle across solvers.
- **`api/`** — committed codegen: contract `bindings/` (abigen) and protocol API clients, each
  refreshable from upstream.

State is intentionally minimal — positions, liquidity, and readiness are read from on-chain views and
the relevant protocol API on each tick; no database.

## Solvers

Solvers are listed in config under `solvers:` — one or more, **at most one entry per solver type**.
Every solver shares the chain client and signer. Native transaction-sending solvers share the single
nonce-serialized `txManager`. Merkle integrations use the SDK manager described below; deploy each
solver process with its own signer. Solvers whose
settlement is submitted externally do not start it. Each entry's `config` block is typed and validated
by its own solver. Adding a solver touches **no** framework code — see the recipe in
[`CLAUDE.md`](./CLAUDE.md).

Sharing is deliberately process-scoped. Deploy solvers that use a different signer, read-RPC set, or private
write endpoint as a separate process with its own config subset and txmanager. Assign each scrape target a
unique Prometheus `instance` (and optionally a stable `lane` target label). The transaction manager always
reads the latest mined account nonce before every new send, including when
[independent processes use the same EOA](#independent-processes-with-the-same-eoa). They can compete at
the same nonce; nonce handling does not coordinate their liquidity or off-chain commitments.

| `solver.name` | Integration | Docs | Example config |
|---|---|---|---|
| `3f-bridge-facilitator` | 3F (Grunt) bridge-loan auctions | [plan](docs/3F-PLAN.md) | [yaml](config/3f.example.yaml) |
| `threef-merkle` | Native 3F PUSH offers and guarded Merkle mints | [plan](docs/THREEF-MERKLE.md) | [yaml](config/threef-merkle.example.yaml) |
| `rfq-merkle` | Awarded RFQ orders through Merkle recipes | [plan](docs/RFQ-MERKLE.md) | [yaml](config/rfq-merkle.example.yaml) |
| `rfq-filler` | Symbiotic RFQ quoting + order filling | [plan](docs/RFQ-PLAN.md) | [yaml](config/rfq.example.yaml) |
| `redstone-oev` | RedStone OEV liquidations | [plan](docs/OEV-PLAN.md) | [yaml](config/redstone-oev.example.yaml) |
| `lifi-samechain` | LI.FI same-chain intents over LiquidLane | [plan](docs/LIFI-PLAN.md) | [yaml](config/lifi.example.yaml) |
| `uniswapx-filler` | UniswapX V2 RFQ quoting and LiquidLane filling | [plan](docs/UNISWAPX-PLAN.md) | [yaml](config/uniswapx.example.yaml) |
| `lifi-merkle` | LI.FI same-chain intents through Merkle recipes | [plan](docs/MERKLE-FILLERS.md) | [yaml](config/lifi-merkle.example.yaml) |
| `uniswapx-merkle` | UniswapX V2 RFQ quoting and filling through Merkle recipes | [plan](docs/MERKLE-FILLERS.md) | [yaml](config/uniswapx-merkle.example.yaml) |
| `iris` | IRIS fixed-rate solver quotes signed by a Merkle account | [plan](docs/IRIS-PLAN.md) | [yaml](config/iris.example.yaml) |

The Merkle 3F solver retries uncertain offer submissions with the original nonce and terms.
New offers use random positive 63-bit nonces to fit 3F's off-chain storage.
Unconfirmed nonces wider than 64 bits are cleared when no matching API offer exists.
Definite initial rejections release the intent; accepted or still-uncertain submissions remain tracked.
When a recipe caps the mint principal, the solver applies that cap to the combined
bids for each request. The optional Base integration batches ready deliveries and mint
deposits in `send` mode. See
[remote-chain requirements](docs/THREEF-MERKLE.md#other-chains).

All solvers expose a pluggable
**strategy** — the built-in `default` or an external `webhook` you run; see
[Strategies](#strategies).

### 3F Bridge Facilitator — `3f-bridge-facilitator`

Acts as a Bridge Facilitator in **[3F (Grunt)](https://3f.xyz)**'s bridge-loan auctions, on top of one
or more Symbiotic `BridgeFacilitatorAdapter`s. 3F auctions the right to front a bridge loan; this solver bids on behalf
of its adapters, funds the loans it wins just-in-time, and permissionlessly redeems repaid loans back
to the vault with yield.

It holds no API key: each adapter is registered with 3F by its vault creator, who authorizes this
solver's signer as the adapter's offer signer — directly (an EOA) or via an EIP-1271 contract signer —
so offers are authorized by signature alone. Design, config,
and roadmap: [`docs/3F-PLAN.md`](docs/3F-PLAN.md). When `adapters` is present, the solver operates only
on that explicit list. Otherwise it discovers all entries of the configured on-chain `IAdapterFactory`,
refreshing before each auction-discovery pass with a hard 2,000-entity safety limit; a larger reported
count is an error. Either source is filtered to non-zero vault/asset targets that authorize this
solver's signer (validated via the adapter's ERC-1271 `isValidSignature`). An empty factory is valid and
is polled until eligible adapters appear. Example:
[`config/3f.example.yaml`](config/3f.example.yaml).

### RFQ Filler — `rfq-filler`

Named mainnet instances are configured in `vault-solver-deploy`, using this same
`rfq-filler` integration. Presto is `vault-solver-presto` (`symbiotic_presto` in RFQ
backend); its executor and single adapter are set in that repository's mainnet
deploy matrix. A new instance does not require a new solver type in this application.
Public solver IDs use `symbiotic_<name>`; workloads, services, and Vault paths use
`vault-solver-<name>`.

An externally-owned solver/executor for **[Symbiotic RFQ](https://symbiotic.fi)**, on top of per-vault
`LiquidLaneAdapter`s. It runs a `POST /quote` server that prices swaps for the RFQ backend and a poller
that fills the orders it is awarded, settling on-chain through the adapter. Each quote is bounded by
`quoteTimeoutMs` (default 900, below the backend's 1000 ms solver timeout) so a slow dependency is logged
as a failed quote rather than dropped as a backend disconnect.

Quote inventory describes each adapter's payout token with `asset` and
`assetDecimals`, separately from the RWA's `tokenInDecimals`. `discountPrecision`
is explicit for native adapters (`1000000`) and connectors (`100000000`).
Account and recipe identities come from local configuration and verified chain metadata.

It runs either in `external` mode (the open-source filler; quoting and filling scoped to the operator's
own adapters) or `internal` mode (Symbiotic-internal; adds the private discounts flow). The caller EOA
must be an authorized caller of the RFQ `Executor` (its `setCallers` allowlist, granted by the owner).
`backendSharedSecretEnv` names the environment variable used to verify the `x-rfq-shared-secret`
header on `POST /quote`. Set it to `"internal"` when the quote port is restricted by private network policy.
Native mode uses the deployed Executor callback that executes its swap arrays before any configured
conversion calls. Native fills size and validate each leg at the adapter's
current rounded payout. A direct leg can take remaining input with its payout capped at
the available capacity. Strategy quote declines include their reason in the solver logs.
Merkle mode uses the generic-call Executor and
encodes its recipe calls explicitly. Keep each deployment on its matching mode;
upgrading the solver does not require replacing native adapters or Executors.
On Ethereum mainnet, a native internal solver using the default strategy can enable
`kyberSwapRouting` for configured RWA, settlement, and destination token triples.
The [annotated configuration](config/rfq.example.yaml) shows mF-ONE → USDC → USDT
for the hosted KPK solver. Enable the same triple on the backend. Direct USDC
quotes use the existing Liquid Lane path.

Set `apiKeyEnv` to the environment variable that holds the KyberSwap key and
configure the production gateway `https://api.kyberswap.com/swap`. The two
routing requests share `timeoutMs`. Set it below `quoteTimeoutMs` and keep the
backend solver and auction timeouts above both. The example uses 2500 ms for
routing, 3000 ms for the solver quote and 3500 ms for the backend. The public
rate-limited endpoint is available for local fork tests. [KyberSwap EVM API](https://docs.kyberswap.com/developer-guide/aggregator-api/aggregator-api-specification/evm-swaps)

For a composed quote, the solver returns the executable final-token minimum as
`amountOut` and the route estimate as `estimatedAmountOut`, both in token base
units. `slippageTolerance` gives the tolerance as a percentage. Initial quotes
use a manual `maxSlippageBps` when supplied, including zero. KyberSwap Auto uses
the pair's configured `autoSlippageBps`. The USDC → USDT example uses KyberSwap's
recommended 5 bps for stablecoin pairs. [KyberSwap slippage guidance](https://github.com/KyberNetwork/kyberswap-mcp/blob/main/src/utils/slippage.ts)

The Executor receives the settlement token and uses an exact router allowance.
The Reactor delivers the signed final output in the same transaction. The user
needs sell-token approval to the Reactor before signing. The solver gets a
fresh route against the signed minimum during order creation and on every fill
attempt, including after a restart. KyberSwap derives the build tolerance
from the current estimate and checks the actual calldata minimum before use.
The solver retries unavailable, expired or underpriced routes while the signed
order remains open. A revert rolls back the redemption and conversion.

Operators can select LI.FI by replacing `kyberSwapRouting` with `lifiRouting`.
LI.FI Auto uses the provider's tolerance, bounded at 500 bps. Manual quotes
check the provider's committed tolerance against the requested cap. Configure one to
eight `lifiRouting.exchanges` entries with a pinned target, spender and function
selector. The legacy single-exchange fields still work. The solver queries the
configured exchanges in parallel and checks eligible routes in minimum-output
order. [LI.FI exchange allowlist](https://github.com/lifinance/contracts/blob/main/config/whitelist.json)

External mode also fails startup unless that executor has direct `owner`/`marketMaker`/`isFiller`
authorization on every configured adapter; the fatal startup log includes the executor, configured adapters,
and underlying authorization error.

Configure `rfq-filler` with the existing `adapters` list for native
pricing and fills, or with `recipeExecutors` for Merkle connector pricing and fills.
Setting both fails startup. The Merkle mode uses `curator` for permissions and keeps pending execution in RAM.
One award can use multiple connectors, with capacity shared by funding account and asset.
Each recipe uses the connector's full rounded payout, which must cover the signed
order output together with the other legs.
A Merkle filler keeps polling for awards and reserving their payouts during signing and
confirmation. It quotes against the unreserved balance and can send independently
validated awards together for inclusion in one block. Each award owns its spend
reservation and its transaction receipt.
Quoting starts after the first completed reservation refresh and pauses if it goes stale for
two minutes. Fill preparation has a separate timeout.
`quoteOnly: true` still requires `curator.url` to discover permitted routes at
startup and serves quotes independently of the fill transaction manager. See its
[configuration](config/rfq-merkle.example.yaml) and [runbook](docs/RFQ-MERKLE.md).
Configured native `adapters` scope both quoting and filling in either solver mode.
Native discount discovery requires `discountPrecision: "1000000"`; missing or other
precision values are rejected. The backend supplies this metadata for older adapters too.
Connector discounts require precision `100000000` and the configured Merkle path.
Conditional connector discounts apply a single signed tier to the gross oracle
value of the entire leg. Each configured cutoff is the last amount in its tier.
All tiers share the connector's existing funding capacity. Exact-output quotes
can use the first eligible input in a later tier if the cutoff leaves a gap in
payouts.
[Sepolia setup](docs/SEPOLIA.md) identifies the shared basis and the actual
curator-created instances required before starting a solver.
They preserve backend signature bytes, including ERC-1271 wallet signatures.
The committed permission must admit the supplied calldata length and signature
framing, and the complete outer fill must simulate successfully. Existing Curator
templates with fixed 65-byte fields require compatible permissions for other lengths.
It consumes awarded `/orders` and signed backend terms without aggregating adapter liquidity.
The solver derives the payment connector and execution caller from its locally configured
RecipeExecutor. If its caller is an OpenZeppelin AccessManager, that manager must grant
the RFQ Executor immediate access to the recipe's execution selector. The solver then
routes the callback through the manager and simulates the complete RFQ fill; missing
or delayed grants reject the route. Direct RFQ Executor callers also remain supported.
Both the dedicated approval instruction and ordinary ERC-20 approval calls are supported.
Discovery authenticates the current permission tree before resolving the latter's token,
spender and Input1 amount binding.
The backend advertises its capacity estimate from recipe reads, without an executor in
its quote request. The solver applies current policy budgets and shared reservations.
Recipes keep their original format: the SDK retrieves publication bytes at the
executor's single `recipeBlock`, while call data and Merkle proofs come from the
curator permission-tree service.
Filling verifies the current commitment and permissions, then simulates the complete outer
settlement to check ordered funding and actual payment before admission. Missing executors or
invalid capacity fail closed. Each recipe handles one asset and includes its issuer calls when
redemption is required.

For the complete current frontend RWA catalog, export its recipe test matrix and run
`LL_RECIPE_MATRIX_PATH=/tmp/liquid-lane.json go test ./internal/liquidlane/connector`.
This checks payment discovery and SDK assembly for every exported asset and native-redemption
variant, with account cash and optional synchronous funding. Live liquidity and issuer
eligibility remain execution-time requirements.

When `tokensToQuote: permissioned`, admitted inputs are never aggregated: the selected strategy must
use one candidate route. Other scopes keep the existing multi-route behavior.
`minAmountsIn` adds an optional per-input-token floor on request size (base units, decimal strings):
a request below its token's minimum is not quoted (HTTP 204), while an amount equal to the minimum
still quotes; unlisted tokens have no floor.
Pareto's mainnet `AA_FalconXUSDC` tranche (`0xC26A…f99C`) uses this existing generic path and needs no
token-specific solver code. The production deployment config already includes it in
`permissionedTokens` with a one-token `minAmountsIn` floor. A solver instance can route it only after
its configured LiquidLane adapter has onboarded the token. Execution also requires either direct
`owner`/`marketMaker`/`isFiller` authorization or a live signed discount in internal mode.
Mainnet mGLO (`0x1DD91a111606382B77A917633ED90feAf25E0F76`, 18 decimals) uses the same path:
include it in `permissionedTokens` and set `minAmountsIn` to `"1000000000000000000"` (one mGLO),
matching the RFQ backend. The corresponding mainnet RFQ, LI.FI and UniswapX profiles live in
`vault-solver-deploy`. Routing requires the configured adapter's mGLO account to exist; issuer
greenlisting of that account is also required for redemption. Prices and account factories remain
on-chain configuration, with no token-specific addresses or pricing logic in the solver.
When an exact-input request exceeds the advertised adapter capacity, the default strategy caps the
quoted output at the available `maxAssets` instead of declining in every token scope; the excess input
is reflected as worse execution price and price impact. Awarded orders are planned again from current
LiquidLane state at fill time; the solver does not retain quote-time route plans.
RFQ keeps quoting while fills are queued or pending. As soon as a won order is polled, its planned output
is reserved against the vault capacity it spends, including capacity reached through a discount. Quotes and
later fill plans subtract every reservation until the order expires or fails; an order the backend stops
reporting expires locally at its own deadline. The backend supplies the block an adapter's `maxAssets`
was read at (`adapters[].blockNumber` on `/quote`); a confirmed fill is subtracted only from snapshots older
than its inclusion block, for a few hours after the order is filled, and never from newer ones, which
already reflect it. Every `/quote` adapter entry carries `discount` (ppm): the signed discount on
discount-backed entries, the adapter `minDiscount` on direct ones. Quotes and fill plans price each leg as
the adapter pays it at the order amount, `floor(getAmountOut(amountIn) * (1e6 - discount) / 1e6)`. The
required `blockNumber` also accompanies each private discount listing. Fills are still
sent one at a time on the shared nonce lane. While a fill is pending, the solver checks the order's backend
status: once the backend reports it no longer open (filled, cancelled, expired, unfunded or failed), the fill
stops being tracked without sending another transaction, and the order is retired without a retry and
counted as `fill/obsolete` only if this process has no signed attempts for the order. Otherwise,
owned receipt observation decides whether to count success, including a late fill that made a retry
obsolete. When the backend confirms a fill with a transaction hash outside this
process's initial, replacement and retry attempts, RFQ records `fill/peer` once and logs at Info.
This means a fill completed outside local tracking; it does not attribute the transaction's sender.
Peer outcomes add no local successful-fill amounts. Missing or invalid backend hashes still retire
filled orders without claiming a peer fill. Attempt history is local and is lost on restart.
The next fresh request can reuse its unused nonce. Reservations are local to the process and are not restored
after a restart.

All supported `/quote` paths use the backend's `price` (undiscounted oracle
price scaled by `1e18`), `tokenInDecimals`, `maxAssets`, and observation block.
Configured native adapter accounts and Merkle routes come from the verified startup
cache. Merkle mode selects exactly one recipe matching the connector, RWA and payout
token; multiple matches are declined. The backend supplies one conservative capacity
per connector/discount, bounded by every applicable recipe alternative.
Neither `account` nor `recipeExecutor` is a backend request field.
The native adapter's vault and the connector's account identify shared reservations.
Native external, native discounted, and connector discounted quotes make no RPC
calls, including metadata warming, and preserve the contract's two rounding steps.
Native solvers without an adapter list discover accounts at startup and refresh
new accounts every `pollIntervalMs` outside requests, including in `quoteOnly` mode.
Unresolved routes decline until cached; background failures retain known accounts.
Missing pricing metadata rejects the request. Awarded orders still use current
state, authorization checks, and complete-fill simulation. Connector quotes require
a signed discount; unsigned connector quotes are unsupported.
Deploy the compatibility backend before this solver. The backend retries the
native legacy envelope only after an older solver rejects the added snapshot
fields, preserving native quotes during the upgrade. This solver requires explicit
discount precision in quotes and signed-discount responses; an older backend
without those fields is not supported. Enable Merkle routes only after both are
updated. Keep the previous indexer database until the new backfill passes the
backend cutover gate.
Design, config, and roadmap:
[`docs/RFQ-PLAN.md`](docs/RFQ-PLAN.md) · example
[`config/rfq.example.yaml`](config/rfq.example.yaml).

### RedStone OEV — `redstone-oev`

The callback supports signed generic exits, including Merkle recipes, while retaining its native
Liquid Lane exit. The built-in strategy selects native exits; webhook strategies can supply recipe
calldata. Actual Morpho repayment and profit checks remain mandatory.


An off-chain bidder for **[RedStone Atom OEV](https://docs.redstone.finance/docs/oev)** auctions. When a
price update makes a **[Morpho Blue](https://morpho.org)** position liquidatable, RedStone runs a
sub-second WebSocket auction for the right to be the liquidator; this solver bids, and on winning, its
signed payload is bundled atomically with the price update and the liquidation. Morpho borrower discovery
queries the configured chain.

On settlement it liquidates the position and exits the seized collateral through a single Symbiotic
`LiquidLaneAdapter`, realizing the spread and paying its bid. It signs and bids but never submits the
settlement transaction — RedStone's auctioneer does. The solver config owns the RedStone Executor,
LiquidLane adapter, and callback address; the selected strategy owns the callback-specific
`operationData`. Operators can set `maxBidWei` as a per-auction spend ceiling over any strategy; it is
required for the external `webhook` strategy and optional for the built-in `default`. The common `gas:`
block is optional, and its shared oracle facts are passed to the selected strategy. The built-in strategy
uses them for after-cost economics; without them, it selects gross-profitable bundles while retaining the
signed gas-price cap and native funding checks. When `gas:` is configured, startup requires a feed for the
resolved adapter loan asset and a readable initial oracle snapshot. Design, config, and roadmap:
[`docs/OEV-PLAN.md`](docs/OEV-PLAN.md) · example
[`config/redstone-oev.example.yaml`](config/redstone-oev.example.yaml).

### LI.FI Same-Chain Intents — `lifi-samechain`

A same-chain LI.FI Intents solver for LiquidLane-backed RWA → underlying routes. It publishes standing quotes
from current adapter liquidity with optional gas accounting and receives matched, already-opened escrow orders over the
LI.FI WebSocket feed. On startup and reconnect it catches up active matches through `GET /orders` before
publishing quotes; while disconnected it suspends renewal and retries withdrawal of known curves
until the order server acknowledges removal.
LiquidLane inventory readers use the configured lens's `getMaxAssetsBatch` once per adapter in a
single latest-state multicall. Deploy a lens exposing that API and update the configured lens address
before rolling out this solver version. An existing lens proxy can instead upgrade its implementation.
`orderServer.wsReadTimeout` (default `60s`) bounds feed inactivity; data and ping/pong traffic
renew the deadline. Silent connections cancel their work and reconnect, with readiness restored after
the new connection completes recovery. `orderServer.wsWriteTimeout` (default `10s`) bounds pong writes.
Both values must be positive. After REST recovery completes, WebSocket closes 1000/1001/1005/1006/1012/1013 are logged at Info.
Earlier disconnects and other errors remain Error; reconnect backoff resets only after recovery. Before each fill it
rechecks the canonical order status, adapter state, configured gas cost, and strategy decision, then atomically claims
the input, redeems it through LiquidLane, and fills the output via
`LiquidLaneLifiExecutor`. The solver encodes explicit transfer/swap calls; the callback also accepts
recipe calls without version dispatch. Capacity reserved by already-submitted fills is deducted from both later fill
decisions and standing quotes until those transactions complete. Each token pair advertises its allocated share of
available capacity when several pairs share one vault; accepting a fill reserves its shared `CapacityID`
and immediately refreshes every affected quote. The reservation remains until the shared tx manager returns a
terminal result under the [shared confirmation policy](docs/TXMANAGER-PLAN.md#5-receipt-polling-and-confirmation).
Pre-sign or definitive broadcast failures release the reservation without a receipt. Before
signing and after a receipt sweep without a valid receipt, the tx manager rechecks the LI.FI order status.
An observed `Claimed` or `Refunded` then abandons tracking instead of retaining liquidity until
`pendingTimeoutMs`; the next fresh request can reuse the unused nonce. `None`, an unrecognized status, or an unavailable status read
leaves the current lifecycle unchanged and is retried, so a lagging latest-state RPC does not abandon a fresh fill.
When a submission returns `abandoned`, `nonce_conflict`, or `nonce_consumed`, the worker immediately
rechecks the on-chain order. Claimed or refunded orders retire without local fill-success metrics;
still-open orders and unavailable status reads enter a bounded, replay-coalescing retry queue.
Retries use fresh order status, liquidity, strategy decisions and calldata with exponential backoff
from 250 milliseconds to 5 seconds, bounded by the order deadline captured at admission. They do not
require another feed delivery or reconnect. The queue appears as `stage="nonce_retry"` in backlog metrics;
stopping intake clears these unaccepted retries while already-admitted fills drain.
Orders
that the built-in strategy proves fillable without, but blocked by, pending reservations enter a bounded FIFO
without blocking later deliveries. The worker retries them after every reservation release and returns a still-
blocked order to the tail. During startup/reconnect recovery, quote publication remains suspended until each
recovered order leaves the FIFO, either resolved or returned to the recovery sweep. Overflow drops the newest
retry. A webhook `null` decision and an order-specific `400`/`422` fill rejection stay terminal; other
strategy failures get at most three attempts per order during each recovery session. On graceful
shutdown the solver keeps the feed alive while it expires active curves with the configured order-server HTTP
timeout, then stops accepting orders and waits for already-accepted fills until completion or the finite process
hard stop.
If a newly opened order reaches the feed before the RPC endpoint exposes its deposit, the worker retries the
status-`None` read with bounded exponential backoff capped at 5 seconds until the 30-second window or earlier
order deadline. The final scheduled read is clamped to 250 milliseconds before that boundary. Duplicate
deliveries are coalesced during the wait; claimed and refunded statuses retire the order, while unknown
statuses report a retryable Error for recovery. Stopping intake drops these unaccepted retries immediately.
The published quote ladder is not replayed at fill time: the
solver greedily rebuilds the best current route plan, and redeemed output above the order requirement remains
executor surplus. The default strategy trims an uneconomic range prefix to the first input whose conservative
floor yields a positive output, then prices the published suffix by running the shared LiquidLane exact-input
quote solver at both endpoints. It caps the lower of the two endpoint rates by that floor for interior route
transitions, rounding, and, when configured, worst-case route gas.
`strategy.config.rangeCount` sets the geometric curve resolution (default `8`, maximum `16`).

Omitting LI.FI's `gas:` block disables gas accounting in quote/fill decisions and skips gas-state and
Chainlink reads; the tx manager still prices and pays the actual transaction gas.

The executor contract is the registered LI.FI solver account. It is registered once through EIP-1271 using
a caller signature bound to the executor's EIP-712 domain (`hack/lifi-register-executor.sh`; startup fails until
the API key lists the executor), appears as `exclusiveFor` in quotes, and calls the
settler's direct finalise path. The framework signer is an authorized executor caller and transaction sender;
fills do not carry a per-order `AllowOpen` signature.
The owner manages callers, while ERC-1271 validates domain-separated registration signatures against the
current callers.

Our deployment convention is one LI.FI API key per registered executor contract. LI.FI can register
multiple accounts under one key, but this deployment deliberately does not share a key across executors.
All processes using one executor therefore share its API key and LI.FI reputation; active/active operation
also requires external order coordination. The API key, executor owner key, and caller transaction key are
distinct credentials.

Only on-chain escrow orders are supported; gasless Compact, Permit2/3009, Dutch auctions, and future-order
scheduling are out of scope. Dutch (`0x01`) and exclusive Dutch (`0xe1`) orders are ignored at order-feed
admission and logged as unsupported. Fully valid feed orders routed to another origin or output chain are
expected noise and logged at info; malformed identifiers and operational failures remain errors.
`solverMode: external` serves direct filler-authorized adapters.
The separate `lifi-merkle` solver runs the same quoting and order intake and settles orders through
a Merkle-funded connector on the SDK transaction lane, one fill at a time. It is configured with `recipeExecutors`
and `curator` and has no `adapters`, `solverMode` or `gas` settings; `lifi-samechain` rejects those two fields. See
[Merkle fillers](docs/MERKLE-FILLERS.md) and the [configuration](config/lifi-merkle.example.yaml).
`solverMode: internal` also enables signed private discounts through the shared backend. `tokensToQuote` uses the same `all`,
`permissioned`, and `permissionless` scopes as RFQ; permissioned inputs must execute through one physical
route. The order-server REST/WS endpoints are explicit required config. When `gas:` is configured, each
Chainlink feed has its own required max age. The default strategy evaluates bounded geometric exact-input ranges across
available capacity. See the plan for settlement, pricing, concurrency, and onboarding details:
[`docs/LIFI-PLAN.md`](docs/LIFI-PLAN.md) · example
[`config/lifi.example.yaml`](config/lifi.example.yaml).

The opened-order settler must report `governanceFee() == 0`. The solver checks this at startup and again for
every admitted order. Startup fails closed; at runtime an unreadable or non-zero fee skips the order with an
error log before planning or submission.

The implementation is ready for the opened-order path. The next live E2E requires deploying the current
executor build, registering it with LI.FI, and granting it filler authorization on the target adapter.

### UniswapX Quoter + Filler — `uniswapx-filler`

An Ethereum-mainnet UniswapX solver backed by LiquidLane routes. It serves the RFQ `POST /quote`
webhook, polls the Uniswap order API for exclusive and public V2 orders, resolves
their Dutch amounts from current chain time, and fills executable orders through a configured
`LiquidLaneUniswapXExecutor`. The solver encodes explicit transfer/swap calls in plan order.
The executor uses the same owner-managed caller list as the RFQ executor and
remains the Reactor-facing filler. Before serving traffic, the solver validates executor bytecode, finds the
tx-sending EOA in the executor's indexed `callers` list, and, in external mode, checks every configured
route's direct authorization. While a fill is pending, the solver checks the order's status in the Uniswap
order API: once the order is filled, cancelled, expired or unfunded, tracking is abandoned and the order
is retired without a retry or a breaker failure. `fill/obsolete` counts only orders with no local
signed attempts; orders with owned attempts leave success accounting to receipt observation.
Failures log the relevant executor, caller, or adapters and the underlying
reason before startup returns. The executor ABI has no Reactor getter, so matching the configured Reactor to
the deployed immutable remains a deployment assertion. `solverMode: external` is the default, requires a
non-empty `adapters` list plus direct authorization, and forbids the discounts block. `solverMode: internal`
requires that block; direct routes are authorization-filtered from each snapshot while valid signed-discount
routes remain usable. `discounts.baseUrl` supports HTTP for backends within local infrastructure, as in
RFQ and LI.FI, as well as HTTPS. `orderServer.baseUrl` still requires HTTPS outside loopback. In internal
mode `adapters` is optional: a non-empty list scopes quotes and direct fills, while fill-time signed-discount
recovery may use any adapter advertised by the backend. Without a list the solver quotes and fills
discount-only. The separate `uniswapx-merkle` solver runs the same quoting and order intake and settles
orders through a Merkle-funded connector on the SDK transaction lane, one fill at a time. It is configured with
`recipeExecutors` and `curator` and has no `adapters`, `solverMode` or `gas` settings; `uniswapx-filler` rejects
those two fields. See
[Merkle fillers](docs/MERKLE-FILLERS.md) and the [configuration](config/uniswapx-merkle.example.yaml). Every fill is simulated again immediately before submission. The wall-clock anchor for
a fill is captured before reading chain time, so RPC and planning latency consume the order's remaining
validity instead of extending it.

Quote refusals include a stable `reason` in structured debug logs and
`solver_bot_quote_results_total{solver="uniswapx-filler",reason="…"}`. Examples are `unsupported_protocol` (including `v3`),
`unsupported_chain` (either requested chain differs from the configured chain), `unsupported_type`,
`missing_ids`, `invalid_outputs`, and `invalid_address`. Existing amount, pair-policy, blocker and
snapshot reasons remain available. Local planning can report `no_matching_routes`,
`insufficient_capacity`, or `gas_exceeds_output`; an unexplained or mixed strategy refusal remains
`strategy-declined` in logs (`strategy_declined` in metrics). Metric reasons use `snake_case`;
existing log and workflow values remain unchanged. `quoteServer.httpTimeout` bounds strategy execution as well as HTTP handling; the earlier caller
deadline or remaining snapshot lifetime can shorten it. Snapshot validity uses both wall and chain time,
and is checked again before publishing. Expiry (including equality) and cancellation decline with HTTP 204.
Strategy failures remain HTTP 503 / `strategy_error`, semantic declines remain
empty HTTP 204, and malformed bodies remain HTTP 400 / aggregate outcome `invalid`. Missing
`requestId` retains the existing breaker-notification/400 handling. The existing workflow metrics
and aggregate workflow outcomes are unchanged; Coarse HTTP result labels contain fixed solver/result/reason values; supported pair observations use a separate counter.
This adds diagnostics only: quote protocols remain `v1`/`v2`, and order ingestion/settlement remains
`Dutch_V2`.

Set `strategy.name: single` to use the local UniswapX [single-source strategy](#strategies).
It uses the same pricing config as `default` and the normal sources allowed by `solverMode`.
The solver prefers the quoted source at fill time, then tries alternatives covering the awarded output.
Fresh signed terms and simulation validate the chosen source before submission.

The optional `quoteServer.selectionTtl` (default `10m`) and `quoteServer.maxSelections` (default `4096`)
bound the in-memory source preferences. Eviction or restart causes fresh selection from the signed order.
Once the order is known, the preference applies only through its exclusivity deadline; later fills select afresh.
Quotes do not reserve capacity. Single-source fills retain the default strategy's configured price
buffer but do not require additional output to repay gas; the sender pays gas and fee caps still apply.
The existing `default` retains its configured gas-coverage requirement for fills.

The quote path uses a refreshed on-chain inventory snapshot so it stays within Uniswap's
response deadline. Each request is priced once for its concrete amount: the strategy returns one
`amountIn`/`amountOut` pair after price buffer and, when configured, estimated fill gas, with no precomputed
ladders, amount ranges, or quote-time route reservation. Omitting the entire `gas:` block disables gas
accounting in both quote and fill decisions and skips gas-state and Chainlink reads. The tx manager still
prices and pays actual transaction gas, so that cost is then subsidized by the solver. Uniswap deliberately
makes indicative and hard RFQ requests
indistinguishable, so the solver echoes `quoteId` but does not guess the phase. Fill planning reserves
selected capacity before signature resolution, simulation, and transaction admission for all strategies
(`default`, `single`, and `webhook`). Quoting continues during planning, queueing, and confirmation;
source fallback replaces the reservation. Until a plan installs its reservation, its capacity remains
quotable. Pending reservations conservatively reduce every source limit in the same vault/output token.
A subsequent fill can wait for the preceding transaction and miss its admission or exclusivity deadline;
see [fill capacity and retries](docs/UNISWAPX-PLAN.md#fill-capacity-and-retries).
Transaction completion invalidates cached inventory before releasing its reservation; quoting resumes
after a latest-state refresh. Unsubmitted attempts release capacity without invalidating inventory.
A quote is returned only if inventory, reservations, and blocking conditions remain unchanged during
calculation. Quoting fails closed during startup warmup, stale or unknown exclusive-order delivery,
an unavailable nonce lane, an active Uniswap `blockUntilTimestamp`, or the configured local fade breaker. A claimed order is requeued before chain reads,
signed-discount resolution, calldata construction, or preflight before the transaction sender is ready. A txmanager
result rejected before the worker lifecycle does not count toward the local fill breaker and is reported as
`solver_bot_txmanager_admission_rejections_total{label="uniswapx-fill"}` rather than a terminal fill
failure. `GET /ready` exposes that state and
also returns not-ready when the latest snapshot has no quotable inventory. The `503` body stays generic
because the quote port is published to the order provider; the failed check is logged as `not ready`
with a `reason` at debug level;
`GET /health` and its probe-friendly alias `GET /healthz` remain liveness-only.

Every valid exclusive order assigned to the executor is tracked through `decayStartTime`. After that
deadline, tracked hashes are reconciled in batches against the order API and canonical transaction receipts.
A successful on-chain fill at or before the deadline clears the obligation, including another filler's soft
override. A fill by any filler only after the deadline—including our executor—or any known non-filled
terminal state for an obligation observed live or recovered after a runtime poll gap opens the separate
local fade breaker, matching Uniswap's
[fade definition](https://developers.uniswap.org/docs/liquidity/uniswapx/filling/faq#fade-mechanics).
An already-terminal miss found only by initial startup history reconciliation is logged and terminalized
without opening a fresh local breaker.
An order the API still reports `open` stays pending for `orderServer.openGrace` (default `30s`) past
the deadline to absorb API lag, with exclusive quoting paused, then counts as missed. Set `openGrace` above
the worst status lag you observe: a timely fill still shown `open` after it costs one `breaker.window`.
If terminal status or receipt time cannot be established, quoting stops without opening the breaker until
reconciliation succeeds.
The upstream `/orders` endpoint returns only the newest 50 rows and no longer paginates. A full 50-row open
snapshot is processed but treated as incomplete; exclusive quoting and readiness stay blocked. Recovery
filters the newest all-status snapshot locally and clears the unknown state only when that snapshot reaches
the configured lookback cutoff.

In internal mode, advertised LiquidLane routes are resolved on-chain and checked against their advertised
asset and decimals, current physical capacity, adapter minimum discount, token policy, and configured
gas feeds. Configured adapters scope quoting when present; UniswapX fill-time discount recovery remains
unrestricted. A selected discount is resolved again immediately before simulation and
encoded as a typed `discountSwap`; its adapter, token, output floor, signatures, and expiry window are
checked fail-closed. Quotes and fills price every leg as the adapter pays it: the oracle price read with
the inventory and the signed discount (or the adapter minimum for direct routes), floored in the adapter's
order. The discount listing carries no rate. With `priceBufferBps: 0`, an exact-input quote equals the
payout, and the fill reserves and resolves exactly it.

The order API key is required and read indirectly through `orderServer.apiKeyEnv`. Uniswap's public quote
contract specifies source-IP allowlisting rather than an application header, so restrict the quote endpoint
to the published Beta/production source IPs at the ingress. The order API URL must use HTTPS except for
loopback development servers. Each V2 order carries its swapper-authorized cosigner; the solver verifies its
cosignature directly, so there is no static cosigner setting to rotate. Exclusive V2 polling is mandatory
while the quote server is enabled; public V2 filling remains independently opt-in. Legacy V1 limit orders
are not supported. The generated order client follows upstream order-service spec version 2.0.0 and decodes
the current `DutchV2OrderEntity`, including nested `cosignerData`, `cosignature`, and `createdAt`.
Native-asset outputs are currently declined because the supported LiquidLane routes settle ERC-20 vault
assets.
Exact-input and exact-output Dutch auctions are supported. Exact-output quotes directly size enough input
for the requested output, buffer, and gas. For both order types, output above the order requirement remains
on the executor. If a Dutch exact-output input grows between planning and execution, the executor consumes
the planned route input and retains the positive input difference as filler surplus. The Reactor atomically
enforces the order's aggregate outputs. Multiple outputs are supported when every output uses the same
ERC-20; mixed-token outputs fail closed because one
LiquidLane route produces one vault asset. Quote webhook protocols `v1` and `v2` are accepted, while V3
orders and secondary-DEX routes are not supported. Design,
config, onboarding, and deployment prerequisites:
[`docs/UNISWAPX-PLAN.md`](docs/UNISWAPX-PLAN.md) · example
[`config/uniswapx.example.yaml`](config/uniswapx.example.yaml).

### IRIS Solver — `iris`

Answers the [IRIS](https://docs.iris.credit) RFQ coordinator for one Merkle account, which is
the registered IRIS solver. The account signs quotes through ERC-1271, so there is no quote
signing key: each firm quote is presigned on-chain by the account's offer recipe before it
is returned, and Iris pulls the bond from the account at `take`.

- Markets are not configured. Each `recipeExecutors` entry is one market's offer executor,
  created in the curator UI (Automations, IRIS). The solver reads the market (tokens, venue,
  payload hash, BLM, bond LLTV, overdue terms) and its limits (principal cap, tenor cap, APR
  floor) from the recipe. Morpho market payloads are read from `morpho`. Every executor must
  serve `account` through a caller (the vault's AccessManager, or the signer) that admits
  the signer. A paused executor, or one whose recipe is not an offer program, is logged and
  left out while the other markets keep quoting. Every `refreshInterval` the solver
  re-reads each executor's account, caller, recipe hash and block and the account root in
  one call, and rediscovers markets only when one changed.
- `POST /quote` tries the markets whose caps admit the request cheapest first. Each is
  priced from the `pricing` table (raised to the market's APR floor). The bond equals the BLM
  requirement, and the Iris allowance must cover it and every quote still open. The solver
  simulates the recipe (which draws any bond shortfall from the curator's funding venues) for
  the passing markets, sends the cheapest
  that passes, and returns the quote once the receipt shows the digest is valid. Iris uses
  the SDK's default fee policy. Firm requests wait within their response budget. Compatible
  calls share a multicall and independent calls use consecutive nonces in one target block.
  Identical in-flight requests share their attempt. The signature field is 65 zero bytes.
- Merkle senders use the SDK's mainnet builders and access-list comparison. They read
  nonce, funding and receipts through `rpcUrl`. Set `chain.bundleRelayUrls` to replace
  the built-in routes and `chain.bundleAuthKeyEnv` for a persistent authentication identity.
  Built-in delivery adds one Flashbots Protect Fast and MEV Blocker Fast attempt for
  fresh standalone sends without a business deadline or fixed target. Flashbots has a
  two-block cap. MEV Blocker Fast exposes no block cap.
- `POST /quote/indicative` returns the same terms unsigned, after the same checks and a
  simulation of the signing recipe within `txManager.maxGas` (nothing is sent), all in one RPC batch. Declines are `404` with a
  `reasons` entry, such as `no_market`, `above_market_limits`, `rate_above_max_fixed_rate`
  (with the rate), `insufficient_bond_allowance` or `insufficient_bond_balance`.
- The quote deadline must reach the coordinator about 120 s ahead, so the solver dates it
  from the slot the signature targets (`timing`), sends the signature at once, holds the
  response if it lands early, and declines a quote mined in a later slot. If the next
  slot is too close, Iris waits for a new block before choosing the signing slot and
  bundle target. `submitLead` must be shorter than `blockTime` and cover route and simulation
  RPCs as well as propagation. Iris declines signatures that miss their submission slot
  without sending them (`slot_missed`).
  Iris checks canonical inclusion in the signing block and rechecks the block hash and
  account signature before replying. Retries with the same request ID and loan terms
  reuse a confirmed quote while its deadline is still fresh. The coordinator timeout must
  cover `timing.responseBudget`.
- `server.authHeader` and `server.authValueEnv` are required, because every firm request
  costs gas. Put the same header in the IRIS registry entry's `headers`.
- Metrics: `iris_quote_requests_total{kind,outcome}`, `iris_quote_duration_seconds{kind}`, and
  `iris_quotes_taken_total`: Iris `Take` events naming the account as solver, read each refresh
  from the process start on.
  `GET /ready` on the quote server is `503` while the transaction manager cannot accept the
  signature (not yet started, its nonce held by a strict send, or its queue full); `GET /healthz`
  is liveness only.

Design and open items: [`docs/IRIS-PLAN.md`](docs/IRIS-PLAN.md) · example
[`config/iris.example.yaml`](config/iris.example.yaml).

### Strategies

The solvers split protocol plumbing (reads, signing, submission — fixed) from the
**decision** — how to size, price, and select — which is a pluggable *strategy*, chosen in config:

- **`default`** — the built-in in-process strategy for that solver.
- **`single`** — the local UniswapX strategy that selects one source for the entire request.
  It chooses the highest final output for exact input, or the lowest required input for exact output,
  including configured quote buffer and gas costs. A better price with insufficient capacity is rejected;
  the strategy does not combine sources to cover the request. Each source can use the vault's available
  capacity up to its own limit, after inventory reserves and pending fills.
- **`webhook`** — delegates each decision to an **external HTTP service you run**: the solver sends it
  the raw facts as JSON and executes the validated plan it returns, so your service owns the logic.
  LI.FI and UniswapX own separate strategy contracts and independently reject returned fills that exceed
  current capacity or do not cover the order plus configured gas. UniswapX delegates each concrete quote to
  `POST /decide-quote` and each current fill plan to `POST /decide-fill` under the configured webhook URL.

The single-source calculation is shared in LiquidLane; the strategy and its configuration belong to
UniswapX. RFQ and LI.FI reject `strategy.name: single` at startup.
Each solver controls its eligible sources, order requirements, and execution. Selecting `single` changes
how liquidity is chosen within that source set.

This is the seam for customizing a solver without forking. Contract and trust model:
[`docs/strategy-plan.md`](docs/strategy-plan.md).

The native `txManager` serializes native transaction-sending solvers on one EOA. While a transaction is queued
or active, UniswapX declines new quotes, LI.FI retires standing curves, and 3F stops new offers;
reconciliation continues. RFQ keeps quoting and accounts for pending fills through reservations; it stops
only while the nonce lane is unavailable. Pending calls receive ordinary fee bumps at the same nonce.
At the request deadline, pending timeout or a terminal business-status check, the manager abandons active tracking
and releases the local lane. It remembers the unused nonce and last signed fees so the next freshly planned
order can replace that call, with both fee fields increased by at least 12.5% under the configured ceilings.
Each pending receipt RPC has its own timeout and does not block lifecycle timers. Initial gas
estimation and stalled-call re-estimation each use one budget of at most 5 seconds, including fallback,
and honor earlier request deadlines. Caller cancellation after admission retains the lane until the
manager returns the actual outcome. Canonical confirmation checks a fixed numbered witness; normal
head advancement does not restart the proof. Zero depth reuses the verified inclusion receipt;
invalid receipt status or log identity cannot confirm a request.

Configure `maxFeeGwei` for every transaction-sending process. For native solvers, `pendingTimeoutMs`,
`broadcastTimeoutMs` and `shutdownTimeoutMs` bound pending tracking, submission and shutdown.
The manager remains alive while solvers drain accepted work; orchestrator SIGTERM grace must cover both
solver preparation/drain and manager shutdown. A timeout does not guarantee that a signed call cannot land.

After `abandoned` or `nonce_consumed`, a separate passive observer checks known signed hashes without
occupying the nonce lane or sending transactions. A canonical receipt at the configured confirmation depth
updates successful fill amounts/counts, 3F redemption counts, and actual gas/fees. Reverted late receipts
update costs only. The original request outcome and order retry/state handling stay unchanged.
`lateReceiptTimeoutMs` defaults to 600000 (ten minutes) after lane release; `lateReceiptMaxHashes` defaults
to 1024. Both are positive, with zero selecting the default. The hash cap also separately bounds local
receipt deduplication and ancestry caching. Observation expiry, capacity eviction, shutdown or restart can still miss late metrics;
there is no durable or cross-process deduplication. Late-receipt and dropped-hash metrics expose this coverage.

Every call is priced for inclusion in the next block at the lowest spend:
- The fee cap is the exact EIP-1559 base-fee bound over the next `horizon.maxBlocks` blocks (default 6,
  about 1.8× the next base fee). The charge is still base fee plus tip; the cap sets how long the
  transaction stays valid and the balance a node requires before accepting it (gas limit × cap).
- The tip stays at `horizon.tipFloorGwei` (0.02 gwei) while recent blocks have room for the transaction,
  rises to `horizon.fullBlockTipGwei` (0.1) after one full block, and follows the market reward (clamped
  to 0.2–15 gwei) only during a run of full blocks.
- Gas is estimated against the next block (`eth_estimateGas` with block overrides on the read RPC); an
  RPC that rejects the overrides falls back to a latest-state estimate with wider headroom.
- A pending transaction is repriced on block evidence, not on a timer: when its cap is about to lapse
  or during a run of full blocks. When it keeps missing blocks that had room, it is re-estimated and
  replaced with a larger gas limit if it outgrew its own, otherwise rebroadcast unchanged; a small fee
  bump follows only after two rebroadcasts. `replacementIntervalMs` only paces a fallback bump while fee
  history is unreadable.

`tipGwei` was removed; a config that still sets it fails to load. Every `horizon.*` knob and default is
listed in the [transaction manager plan](docs/TXMANAGER-PLAN.md#4-fees-replacements-and-abandonment).

Defaults, fee headroom, request/result semantics, nonce recovery and internal ownership are documented
in the [transaction manager plan](docs/TXMANAGER-PLAN.md). Integration-specific deadline and capacity
rules remain in each solver's plan.

### Independent processes with the same EOA

Run, for example, three independent processes with the same existing signer and solver config.
Canonical nonce reconciliation is always active for transaction-manager users, including a single
process. The processes do not know each other's identities or count and require no database, shared
writable file, leader or coordinator. Each actively tracks one signed lifecycle locally. The chain
determines which transaction consumed a nonce; it does
not reserve a nonce for a process, so concurrent sends and fee replacements can compete.

Keep the existing full YAML config and select its confirmation depth and fee ceiling:

```yaml
txManager:
  confirmations: 2
  maxFeeGwei: 50 # choose a finite positive ceiling for your deployment
  # retain the existing timeout and horizon settings
```

Each process reads `eth_getTransactionCount(address, "latest")` from the write endpoint before preparing
each new request, then keeps that nonce through estimation, the final status check and signing. A sibling
fill mined during preparation cannot move this request's calldata to the next nonce. Fresh business work
uses the next unconsumed nonce, even after
a restart and even when a private relay counts an expired call as pending. The account advances to the
next nonce after a transaction is mined; fresh requests do not queue higher nonces behind unmined work.
Use a write RPC that serves current mined account state. Private pending visibility is not required
for nonce selection.
After an owned receipt reaches its requested canonical confirmation depth, the process remembers the
next nonce as a local minimum. A temporarily lagging write RPC cannot make it reuse that confirmed nonce;
successful and reverted receipts both consume it. The minimum resets on process restart.
Sends remain serialized locally. There is no database, shared file, leader election, replica identity,
or feature flag.

Two replicas can still select the same nonce. An initial `nonce too low` or
`replacement transaction underpriced` response returns `nonce_conflict` and releases the local lane
immediately. Rejected initial fees do not create or raise a remembered fee floor. After the nonce
cooldown, the next request reads mined state and fresh market fees again. The manager does not cancel
the competing transaction or automatically replay the old calldata at a new nonce. Solvers recheck protocol/backend
state before retrying an order. RFQ and UniswapX use their polling retries; 3F rebuilds from its next
redemption scan; LI.FI immediately rechecks on-chain status and retries eligible orders through its
deadline-bounded timer queue without requiring redelivery or reconnect.

An underpriced response starts a cooldown for that nonce across all fresh local requests, including
other queued orders. The manager waits up to `horizon.blockTimeMs` (12 seconds by default), checking mined
state at its polling cadence, and resumes immediately when the account nonce changes. The request
deadline and manager context bound this wait. An underpriced replacement of an owned transaction
abandons tracking at Info for protocol reconciliation. It retains signed hashes and the previous
accepted or transport-uncertain fee hint, without escalating from the rejected replacement's fees.
An abandoned call's fee hint lasts at most `pendingTimeoutMs` after it is remembered. Fresh sends and
profitability quotes discard it sooner if its required bump cannot fit the global ceiling, then use
fresh market fees within their ceilings. A request with a lower fee ceiling skips the hint for that
send and preserves its original expiry, so a later affordable request can still replace the pending
call. A dropped obsolete call cannot pin the process to stale fees until restart; a relay that still
holds a higher-priced call may reject that fresh attempt.

Accepted or transport-uncertain broadcasts keep their exact signed hashes and ordinary receipt,
confirmation and fee-replacement policy. Abandonment returns an unknown execution result; solvers
reconcile business state before retrying. Before replacement, a higher mined account nonce
stops further broadcasts. If all owned hashes are absent, the manager can return `nonce_consumed` without
a receipt. Neither nonce outcome proves that our order executed or that another replica won.

Reorg checks run while a transaction is being confirmed. Completed RFQ and UniswapX orders use their
existing terminal records and deduplication caches; there is no completed-order watcher or automatic
reopening after a later reorg.

The bot sends no cancellation transactions. Recovery requires a fresh eligible business request;
until then the old call may remain pending. Restart loses signed hashes and fee hints, but fresh work
still targets the lowest unconsumed nonce and uses fresh market fees. Rejected bids do not progressively
discover an unknown pending call's fee floor. It can execute once fresh fees meet the relay's replacement
policy, the old call is dropped, or the account nonce advances. An unknown pending call's fees may exceed
an order's budget or the global ceiling; bounded solver deadlines can also expire before a replacement is accepted. Replica contention can increase fees and
does not guarantee ordering or fairness. RFQ retry limits use `maxNonceRetries`.

To start three containers from one existing operator config, save it as
`config/replicas.local.yaml` and supply its secret env vars in the existing
gitignored `.env`. The same file and signer are passed to all three containers. Container names and
host ports below identify deployment instances only; they are not application coordination settings.

```bash
docker build -f deploy/Dockerfile -t vault-solver:local .
for solver_instance in 1 2 3; do
  docker run -d --name "vault-solver-${solver_instance}" \
    --restart unless-stopped --stop-timeout 420 \
    --env-file .env \
    --mount "type=bind,src=$PWD/config/replicas.local.yaml,dst=/etc/vault-solver/config.yaml,readonly" \
    --publish "127.0.0.1:$((9090 + solver_instance)):9090" \
    vault-solver:local
done
```

Increase the stop timeout if the existing config needs a longer solver/transaction drain. Existing
quote-server and upstream routing remain operator configuration; this example exposes each process's
observability listener and adds no leader or request router. Assign distinct scrape target labels.

This nonce handling applies to 3F, RFQ, LI.FI and UniswapX. It does not make their
quote caches, reservations, offer budgets or exclusive-order obligations global. Concurrent off-chain
commitments can exceed the assumptions of a single process; a globally coordinated liquidity book is
unsupported. OEV settlement is submitted externally and receives no new replication guarantee from this
transaction manager. See the [replica plan](docs/REPLICA-PLAN.md) and each solver's plan for these limits.

For liquidity commitments, the built-in strategies apply these limits:

- 3F counts all unfunded live offer principals and request slots before creating offers for another
  auction. A SUCCEEDED offer whose request the adapter lists on-chain is funded, already reflected in
  the adapter's headroom, and not counted again.
  Each adapter offers an auction's full requested amount within its own capacity; adapters bid
  independently and never split one auction between them. An adapter's own offer, while 3F has not
  accepted it, is re-posted when capacity freed since it was placed lets it cover more of the request
  or when the adapter's min yield changed so the live price no longer matches the floor.
  Liquidity goes to the auction that solves first: each pass the default strategy sizes the
  auctions by solve start, earliest first, from the adapter's liquidity and limits as if none of
  its open offers were listed, then re-posts, cancels or creates offers to match. When the earlier
  auction lacks liquidity, the adapter's open offer on the later one is re-posted with a smaller
  principal, priced like a new offer of that size, and the earlier auction is bid on in the same
  pass. The later offer is cancelled only when nothing the adapter may offer is left for it, or
  when the adapter is at its request limit and the earlier auction needs the offer's slot. An
  open offer whose auction solves within `strategy.config.solveStartLock` (default `5m`), or has
  started solving, is left as it is, and so is one 3F accepted. Auctions with the same solve start
  go by auction ID, one with no solve start ranks after those that have one, and one already
  solving is bid on only with what the others leave. An auction whose solve start is set but
  unreadable is ignored: no bid, and an open offer on it is left as it is.
  Webhook strategies receive each auction's `solveStart` (omitted when 3F gives none) and cannot
  cancel offers.
  Expiration is at least `now + offerExpiryBuffer`. Webhook `liveOffers[]` entries carry decimal-string
  `principal` and `expectedReturn` plus `open` (true while 3F has not accepted the offer, so a returned
  offer on that pair replaces it); remote strategies must reserve the principal as well as the live
  request slot. The auction's
  `remainingAmount` is informational: size each adapter against `amountRequested`.
- RFQ external mode excludes discount inventory at quote time. Excess input can be absorbed only by a
  direct swap, whose calldata caps output. An abandoned or uncertain nonce result first queries backend
  status and can retry only when the backend reports the order open. Each retry builds a fresh fill plan
  and resolves current discount signatures. `solvers[].config.maxNonceRetries` defaults to `3` additional
  attempts after accepted uncertain outcomes (`0` disables those retries); at least one `pollIntervalMs` interval and a fresh open-order poll
  precede another attempt. Mined reverts first reconcile backend status: peer fills are Info outcomes,
  and still-open orders can retry within this budget. Uncertain inclusion is reconciled through the
  backend. Initial nonce collisions retry after the poll delay within the order deadline,
  without spending this budget. Execution-reverted gas estimates reconcile backend status first, so
  indexed peer fills remain Info outcomes. `ExpiredRequest` expires the order; known Reactor or
  Executor setup errors fail the order and log Error once. `FailedCall` and
  `SafeERC20FailedOperation` can be transient; they follow the same bounded retries as undecoded or
  malformed reverts. These errors can rebuild an open order after the poll delay, with a separate
  `maxNonceRetries` allowance for unsigned estimates; exhaustion fails with Error once. These permanent
  unsigned failures are never re-armed by a stale open-order listing. Missing backend state retains
  observation until the order deadline, without another estimate. At that deadline, an unresolved
  known fatal estimate keeps its original cause and logs Error once; local expiry adds no failed-fill
  metric without backend evidence. Transport failures remain errors. Uncertain outcomes after
  accepted submission remain budgeted.
  When the signed retry budget is exhausted, RFQ stops resubmitting and continues backend reconciliation until
  terminal status or the existing order deadline. A later peer fill retires the order at Info;
  expiry after exhaustion has its own bounded workflow counter.
  An unsigned fee-ceiling rejection follows backend reconciliation and polling/deadline bounds at
  Info, without recording a failed fill or spending the signed retry budget. RPC failures retain
  Error reporting.
  A Reactor `NonceUsed()` estimate retires sending at Info immediately; backend reconciliation
  distinguishes an actual fill from explicit nonce invalidation before counting a successful peer fill.
  Retry counts are local to each process and reset on restart.
- LI.FI and UniswapX split shared vault capacity across token pairs before quoting. A pair can therefore
  quote less than the vault's total free liquidity. This does not reserve every repeated quote request.
- The default OEV strategy permits one pending bundle per adapter. New auction frames arriving during a
  decision are skipped; liquidity and gas use the full estimated callback output, while the configured
  haircut applies to profit. Search shortlists at most 512 candidates using the selected profit objective.

## Requirements

- Go (toolchain version pinned in [`go.mod`](./go.mod); auto-fetched by recent Go releases).
- For regenerating codegen: `make tools` (installs pinned `abigen`, `golangci-lint`). OpenAPI clients use
  the Java openapi-generator, downloaded on demand by `hack/openapi-generator-cli.sh` (needs a JRE).
- A reachable EVM RPC endpoint and a signing key (see Configuration).

## Quickstart

```bash
make build            # build ./bin/vault-solver
./bin/vault-solver version
make test             # go test -race -cover ./...
make test-txmanager-anvil # real fee replacement, nonce reuse and independent nonce contention against Anvil
make lint             # golangci-lint
./bin/vault-solver run --config config/3f.example.yaml
```

The CLI is built with [Cobra](https://github.com/spf13/cobra); run `vault-solver --help` for the
command list (`run`, `version`). Debug logging is off by default; enable it with
`observability.debug: true` in config or the `--debug` flag (the flag wins):

```bash
./bin/vault-solver run --config config/3f.example.yaml --debug
```

## Observability

Log messages, string fields and errors reduce URLs to `scheme://host[:port]` before stdout and
Sentry, matching trace redaction. Paths, queries, fragments and URL userinfo are removed; this
does not detect arbitrary secrets outside URLs.

The observability listener (default `:9090`) serves `/metrics`, `/healthz`, and `/readyz`. No extra
config is required for the collectors below. `/readyz` fails before startup completes and during
shutdown. Native pending transactions and nonce collisions do not take quote servers out of rotation.
Merkle readiness follows SDK lifecycle readiness; pending fills keep quote servers in rotation.
During graceful shutdown readiness drops first, while liveness and metrics remain available until the selected transaction manager finishes its
bounded drain.

### OpenTelemetry tracing

Tracing is off unless `OTEL_EXPORTER_ENABLED` is `1`, `true`, `yes`, `on`, or `enabled` (the same
switch the RFQ backend uses). Everything else is the standard OpenTelemetry environment, read by the
SDK: `OTEL_EXPORTER_OTLP_ENDPOINT` (default `http://localhost:4318`, OTLP over HTTP/protobuf),
`OTEL_SERVICE_NAME` (default `vault-solver`; set it per deployment, e.g. `vault-solver-rfq`),
`OTEL_RESOURCE_ATTRIBUTES`, `OTEL_TRACES_SAMPLER` / `OTEL_TRACES_SAMPLER_ARG` (default
`parentbased_always_on`; use `parentbased_traceidratio` to thin background-loop traces without
dropping backend-initiated ones), `OTEL_EXPORTER_OTLP_HEADERS`, and the `OTEL_BSP_*` batch settings.
`OTEL_TRACES_EXPORTER` and `OTEL_EXPORTER_OTLP_PROTOCOL` are ignored: the exporter is always OTLP/HTTP.
There is no YAML equivalent; tracing is configured only by these variables.

```yaml
# deploy/docker-compose.yml, or -e flags on docker run
environment:
  OTEL_EXPORTER_ENABLED: "true"
  OTEL_EXPORTER_OTLP_ENDPOINT: "http://otel-collector:4318"
```

An inbound `/quote` continues the caller's trace; every outbound HTTP call, JSON-RPC call, and
transaction carries `traceparent` onward. Log lines under traced work carry `trace_id` and `span_id`,
and Sentry events are tagged with `trace_id`. Spans carry `solver`, `quote.id`, `order.id`, `tx.hash`,
and the other identifiers listed in [docs/TRACING-PLAN.md](docs/TRACING-PLAN.md). A fill links back to
the quote that produced it when the process still remembers that quote (best effort, in-memory);
after a restart the fill simply starts a new trace. LI.FI fills are not linked, because its standing
quotes have no per-request quote event to link from.

No secret is ever recorded on a span: RPC endpoints appear as ordinals rather than URLs, and an
outbound client span records the request URL **without its query string**, so a webhook URL that
carries a token in the query does not put it in the trace.

Tracing never blocks a quote or a fill: spans are exported in the background from a bounded queue,
export failures are logged at Info, and a bad `OTEL_*` setting disables tracing at startup instead of
failing it. The observability listener itself is never traced.

### Error diagnostics

LI.FI order rejection logs include available `orderId`, `onChainOrderId`, `orderType`,
`inputSettler`, `originChainId`, a stable `reason_code`, and the failing `field`/`field_value`.
Context is extracted independently of typed decoding. Allowlisted scalar values are capped at
160 UTF-8 bytes; containers are summarized, and signatures, full payloads, callback data and
auction context are excluded. Zero identifiers are reported without assuming their asset meaning.
The envelope's type, chain and input settler are checked before interpreting token identifiers.
Foreign chains use `unsupported_chain`; a different nonzero EVM input settler is an expected
`unsupported_settler` debug skip, including clean foreign output settlers/oracles. Native input
(token identifier zero) is rejected with `unsupported_native_input` at Info, without Sentry.
Multiple inputs/outputs, nonempty callbacks, and unsupported pricing-context types are also expected
skips at the existing Debug level. Dutch auctions and foreign chains retain their Info logs.
These observations use the existing `unsupported`/`other_chain` workflow outcomes, never `invalid`.
Zero still cannot execute through the solver's ERC-20 path.

Malformed identifiers, missing inputs/outputs, invalid known-context lengths, RPC failures and
operational invariant violations remain Error/Sentry. Permanent rejection alone does not silence an
error: only explicitly classified unsupported formats skip Sentry. Dirty input identifier bits retain
`invalid_token_identifier`.

Receipt lookup errors retain streak suppression and include `rpcBudgetTotalMs`, `sweepElapsedMs`,
`hashesChecked`, `hashesTotal`, `rpcChecks`, `lastRPCDurationMs` and `cancelCause`. Each RPC has its own
`rpcTimeout`; the budget total sums effective budgets of completed calls, including priority reads,
and is not a sweep deadline. Checked hashes are distinct; `rpcChecks` also counts repeated reads.
`hash` and `cancelCause` describe the first failed read, while the last-RPC duration describes the
last call. Shutdown still stops the reader without adding a partial-sweep error log.
Existing RPC count/duration metrics measure the scale of RPC failures.

RFQ backend calls propagate the existing `X-Request-Id` from request context, generating an ID
with the same mechanism when polling has no inbound request. Public orders and private discount
calls retain this outbound ID in typed client errors and the structured `backendRequestId` log/Sentry
context, without adding it to the error text or Sentry title. HTTP request IDs are separate from business
`requestId`/`quoteId` fields in JSON. End-to-end correlation requires the backend to accept and
log the same header; solver-side propagation alone does not establish that guarantee.
Discount responses use `X-Request-Id` for correlation; the client reads that header
and does not require a JSON `requestId`. Deploy this client update together with
the backend change that removes the duplicate body field.

Sentry groups these diagnosed errors by `(solver, message, reason_code)`; other errors retain
`(solver, message)`. Dynamic identifiers remain event context. No additional log sites are introduced.

### Metrics

The [txmanager metric reference](docs/TXMANAGER-PLAN.md#metrics) covers transaction outcomes, admission,
replacements, late receipts, phase timing and account snapshots, including labels and units.
The runtime dashboard shows late confirmed/reverted receipts, retained hashes and observation drops.
Transaction request counts describe the original tracking outcome; late receipts add execution and cost
observations without adding another request completion.

The registry also includes standard Go/process collectors,
`solver_bot_build_info{version,commit}`, and `solver_bot_solver_info{solver}`. The first identifies the exact
binary behind a sample; the second exposes bounded config-time process membership so fleet dashboards can
map each scrape instance/execution lane to its solvers without inferring ownership from traffic.

| Scope | Metric family | Labels | What it shows and why it is useful |
|---|---|---|---|
| LI.FI | `solver_bot_workflow_events_total{event="order_parse"}` | `solver`, `strategy`, `event`, `outcome` | Rejected feed observations: `invalid`, `unsupported` (including Dutch auctions), or `other_chain`. REST recovery replays count again; this is not a unique-order count. Uses the existing workflow event family and its last-event timestamp. |
| Framework | `solver_bot_service_ready` | — | `1` exactly when the shared `/readyz` gate reports ready, otherwise `0`. Pending transactions do not clear it; Merkle processes follow SDK lifecycle readiness. It is not a claim that every solver upstream is healthy; combine it with solver freshness and connectivity. |
| Framework | `solver_bot_solver_info` | `solver` | Constant `1` for each solver configured in this process. Prometheus target labels such as `instance`/`lane` make process membership explicit without adding deployment-specific labels in application code. |
| Txmanager | `solver_bot_txmanager_fee_limit_reached_total` | `label`, `phase` | Submitted request preparation or replacement decisions stopped by a configured fee ceiling (`initial` or `replacement`); profitability quote reads and transport errors are excluded. |
| Framework | `solver_bot_external_operation_duration_seconds` | `solver`, `strategy`, `operation`, `outcome` | Count and latency of allowlisted recurring solver operations such as polls and authoritative refreshes. Outcomes are bounded to `success`, `degraded`, `skipped`, or `error`; errors and request-derived values never become labels. |
| RPC | `solver_bot_rpc_requests_total` | `role`, `method`, `outcome` | Logical HTTP JSON-RPC calls. Roles are `read`, `write`, or `shared`; methods and outcomes are bounded, with transport, HTTP 3xx/4xx/5xx, rate-limit, decode, context, and JSON-RPC errors separated. Redirects are not followed; 3xx responses fall through to the next read endpoint. |
| RPC | `solver_bot_rpc_attempts_total` | `role`, `endpoint`, `method`, `outcome` | Per-endpoint attempts, including failed primary and successful fallback attempts. `endpoint` is only a role-local ordinal (`0`, `1`, …); configured URLs and error text are never labels. |
| RPC | `solver_bot_rpc_inflight` | `role` | Calls whose response bodies have not completed; a sustained value exposes a hung endpoint or consumer. |
| RPC | `solver_bot_rpc_request_duration_seconds` | `role`, `method`, `outcome` | End-to-end HTTP JSON-RPC latency through response-body consumption. |
| RPC | `solver_bot_rpc_last_successful_request_timestamp` | `role` | Last successful logical call by endpoint role. |
| RPC | `solver_bot_rpc_last_successful_attempt_timestamp` | `role`, `endpoint` | Last successful endpoint attempt, so an idle or dead fallback can be distinguished from a healthy primary. |
| LiquidLane | `solver_bot_quote_results_total` | `solver`, `result`, `reason` | One final UX/RFQ HTTP result, including unscoped requests. Fixed reason vocabulary. |
| LiquidLane | `solver_bot_pair_events_total` | `solver`, `chain_id`, `token_in`, `token_out`, `event`, `result`, `reason` | Trusted supported directed-route observations only; final HTTP quote result, observed assignment, owned mined fill, or acknowledged LI.FI standing change/local rejection attempt. Retained across refreshes; grows with supported route history, not request IDs/count. |
| Workflow | `solver_bot_workflow_events_total` | `solver`, `strategy`, `event`, `outcome` | Bounded solver events. Event/outcome pairs are fixed at construction; request data and errors cannot create labels. |
| Workflow | `solver_bot_workflow_dropped_observations_total` | `solver`, `strategy`, `reason` | Omitted observations for undeclared workflow event/outcome or state view. |
| Workflow | `solver_bot_workflow_last_event_timestamp` | `solver`, `strategy`, `event`, `outcome` | Last occurrence of the matching bounded event, including successful fills, quotes, wins, settlements, and refreshes. |
| OEV | `solver_bot_workflow_amount_atomic_units_total` | `solver`, `strategy`, `event`, `asset`, `kind` | Compatibility family for fixed `event="bid", asset="native"` only; `kind` is a bounded bid lifecycle stage. No token-address amount series. |
| Workflow | `solver_bot_workflow_observed_items` | `solver`, `strategy`, `view` | Last complete authoritative item count for a bounded state view. |
| Workflow | `solver_bot_workflow_last_observation_timestamp` | `solver`, `strategy`, `view` | Freshness paired with each retained workflow state count. |
| RFQ | `rfq_filler_http_request_duration_seconds` | `method`, `route`, `status` | Quote-server request count (`_count`), status funnel, and latency. Routes are allowlisted and methods are normalized to `GET`, `POST`, or `other` to bound cardinality. |
| RFQ | `rfq_active_orders` | — | Current queued, submitting, submitted, nonce-retry or nonce-reconciliation obligations awaiting terminal backend state. |
| RFQ | `rfq_oldest_active_order_age_seconds` | — | Age of the oldest active obligation; catches a single stuck order that a count-only alert can miss. |
| LI.FI | `lifi_active_quotes` | — | Process-local quote count from the last successful publication or suspension reconciliation. It can remain nonzero after the remote quotes expire at `quoteTtl`, so use it with refresh freshness rather than as backend state. |
| LI.FI | `lifi_active_quote_ranges` | — | Number of currently active standing-quote ranges from the last successful reconciliation. |
| LI.FI | `lifi_last_successful_refresh_timestamp` | — | Freshness of standing-quote publication or suspension reconciliation; distinguishes an authoritative zero from a dead reconciliation loop. |
| LI.FI | `lifi_order_feed_connected` | — | `1` only while the order-feed loop owns an established WebSocket; `0` while disconnected, dialing, or backing off. |
| LI.FI | `lifi_order_recovery_ready` | — | `1` only when the current established order-feed connection has completed convergent REST recovery; every disconnect or reconnect resets it to `0`. |
| LI.FI | `lifi_order_backlog` | `stage` | Current process-local orders waiting in `inbox`, `recovery_retry`, `capacity_retry`, `deposit_retry`, or `nonce_retry`. An item actively being processed is not queued. A capacity deferral retained by the nonce retry timer does not count as a queue drop or raise an Error alert. |
| LI.FI | `lifi_order_nearest_deadline_timestamp` | `stage` | Nearest protocol order deadline among work waiting in each stage; `0` when that stage is empty or its queued orders have no deadline. |
| UniswapX | `uniswapx_quote_duration_seconds` | — | End-to-end quote-handler latency across all request outcomes. |
| UniswapX | `uniswapx_exclusive_obligations_outstanding` | — | Live-observed or recovered obligations still awaiting terminal classification. |
| UniswapX | `uniswapx_exclusive_nearest_deadline_timestamp` | — | Nearest outstanding exclusivity deadline; alerts on urgent or stuck obligations. |
| UniswapX | `uniswapx_block_until_timestamp` | — | Maximum deadline among remote, local-fill, exclusive-fade, and startup-warmup time-based quote blockers. |
| UniswapX | `uniswapx_ready` | — | Scrape-time availability: `1` only when current quote state, breakers, exclusive delivery, and the transaction nonce lane permit quoting. |
| UniswapX | `uniswapx_last_quote_refresh_timestamp` | — | Last atomic quote-state publication. A successful publication may contain no inventory, so freshness alone is not readiness. |
| UniswapX | `uniswapx_last_exclusive_poll_timestamp` | — | Last successful exclusive poll plus recovery/obligation reconciliation. |
| UniswapX | `uniswapx_pending_fills` | — | Admitted fills holding LiquidLane capacity while awaiting a txmanager terminal result. |
| OEV | `oev_won_inflight` | `strategy` | Locally observed winning bids still awaiting settlement. |
| OEV | `oev_oldest_won_inflight_age_seconds` | `strategy` | Age since the oldest still-inflight win was locally observed; `0` when no locally won reservation remains. |
| OEV | `oev_hotpath_seconds` | `strategy` | End-to-end handling latency for parsed auction frames against the auction's short decision budget. |
| OEV | `oev_deposit_wei` | `strategy` | Executor deposit from the last complete state refresh; use it to monitor settlement runway. |
| OEV | `oev_deposit_below_floor` | `strategy` | `1` when the Executor deposit is below the settlement floor, without requiring dashboards or alerts to duplicate the contract threshold. |
| OEV | `oev_feed_connected` | `strategy` | `1` only after the WebSocket is connected and every configured subscription frame has been sent; `0` before dial, during backoff, and from teardown onward. |
| 3F | `threef_backlog_nonempty_since_timestamp` | `view` | Process-local timestamp when complete authoritative snapshots first began continuously reporting a non-empty `active_requests` or `redeemable` backlog. `0` also means no authoritative non-empty observation has occurred yet, so pair it with view freshness. It resets on restart and is deliberately not presented as an individual request age. |

Bounded workflow dimensions:

| Solver | Events and outcomes | Amount/state dimensions |
|---|---|---|
| RFQ | `quote/<decision>`, `order/{won,nonce_retry_exhausted,expired_after_nonce_retries}`, `order_poll/success`, `fill/{success,failure,not_admitted,obsolete,peer}` | Quote/fill quantities are structured log fields; `peer` counts only. |
| LI.FI | `matched_order/admitted`, `order_processing/<result>`, `queue_drop/<stage>`, `fill/success` | Fill quantities and standing pair bounds are structured log fields; aggregate counts/freshness remain metrics |
| UniswapX | `quote/<decision>`, `{exclusive,public}_order_poll/{ok,failed}`, `exclusive_obligation/{won,settled_in_time,missed}`, `fill/{success,failure,not_admitted,obsolete,declined}` | Quote/fill quantities are structured log fields. |
| OEV | `auction/<decision>`, `bid/{enqueued,won,settled_success,settled_failed,would_bid,unresolved}`, `breaker/failure`, `state_refresh/success` | Native bid amounts use `asset="native"`; `kind` is the bid stage, including dry-run `would_bid` |
| 3F | `offer/{success,error}`, `fill/success` (an offer 3F newly lists as `SUCCEEDED`), `redeem/success`; state views are `targets`, `offers`, `active_requests`, `redeemable` | Observed offer principal/expected-return strings in logs; no token-address amount counter |

OEV `bid/unresolved` records a local settlement timeout, not a mutually exclusive terminal state. A later
result also advances `settled_success` or `settled_failed`, so lifecycle dashboards must not reconcile
`unresolved` and settlement outcomes as disjoint counters.

Event timestamps reset to `0` on restart; use `max_over_time(...[$__range])` when a dashboard should
retain a pre-restart observation inside its selected range.

3F skips adapters with a zero offer signer, vault, or asset without blocking snapshot freshness.
Discovery failures and errors reading required `vault()`, `offerSigner()`, or `asset()` values still
prevent a complete target snapshot. A reverted or malformed `isValidSignature()` response instead
excludes the adapter as unauthorized without making discovery incomplete.

External-operation labels are fixed at construction: 3F exposes `target_refresh`, `offer_refresh`,
`active_request_refresh`, and `redeemable_refresh`; RFQ exposes `order_poll`; LI.FI exposes
`quote_refresh`, `quote_suspend`, and `order_recovery`; UniswapX exposes `quote_refresh`,
`exclusive_order_poll`, and `public_order_poll`; OEV exposes `state_refresh`. `degraded` means a safe
partial or last-known-good path remained usable, while `skipped` means a deliberate gate, stale-plan
discard, or shutdown cancellation. Transaction sends are outside these timers.

LiquidLane `fill/success` counters include successful mined receipts reported as
`included_unconfirmed`; they are operational telemetry, not strictly depth-confirmed fills or an
accounting ledger. Confirmed transaction observations are available in existing txmanager request
outcomes and late-receipt counters (`outcome="confirmed"`, fixed fill labels); neither restores
unobserved history. Raw log quantities with different units must not be summed. An inclusion observed only
during shutdown can still be reorged after process exit, so it may overcount a success and, for UniswapX,
clear the local fill-failure breaker; accounting systems must use canonical on-chain data instead.

### Grafana dashboards

Six native Grafana Dashboard Schema v2 templates remain under
[`dashboards/`](dashboards/): Runtime, 3F, RFQ, LI.FI, UniswapX and OEV. This branch deliberately
keeps those files identical to its stage base. Dashboard migration is a separate change.

**Producer/template compatibility:** the retained stage templates still query retired token amount
and pair metric series. After upgrading this producer, the UX/RFQ pair-count, requested-amount and
quote/fill amount panels, LI.FI pair capacity/publication/rejection and fill amount panels, and 3F
offer amount panels need migration to structured events or the new supported-pair event family. Old pair-labelled counter queries may now
return unlabelled aggregate rows, while removed-series queries may show stale history or no data;
neither is a valid pair total or zero activity. OEV's fixed native bid amount family remains compatible. Coordinate
those dashboard and any external alert/consumer changes before deploying this producer.

UniswapX and RFQ now share `solver_bot_quote_results_total{solver,result,reason}`: one final HTTP
result, including bounded operational refusals. Supported directed pair counts use the separate family below; amounts and individual identities stay in logs.
Token labels, the requested-amount histogram and token-overflow gauge are removed, as are generic
quote/fill/offer token amount series. Coarse workflow counts and freshness remain. OEV alone retains
five prebound native bid amount kinds. Historical samples remain until storage retention expires.

`solver_bot_pair_events_total{solver,chain_id,token_in,token_out,event,result,reason}` counts only
trusted supported directions proven by resolved adapter routes/current validated inventory and input
policy, never by token symbols or mere individual membership. RFQ optionally discovers configured
adapter directions in the background; until resolved, validated candidates remain its proof. Zero
liquidity does not revoke structural eligibility. Unknown pairs and wrong chains allocate no pair
series. New trusted routes may add series, with no arbitrary cap. Counters are never reset on refresh:
series scale with supported route history × fixed event/result/reason sets per deployment/process,
not with request IDs/count. Configuration changes/restarts/retention can still grow TSDB history.

For UX/RFQ `event="quote"` counts final written responses (`returned/none`) or known-pair refusals
(`rejected/<bounded reason>`), alongside the coarse HTTP total; do not add these two totals.
`assignment/observed` uses the existing per-order award observation boundary. LI.FI uses
`assignment/admitted` for proven owned inbox admissions, which can recur after dequeue/reconnect or
on another replica. `fill/mined_success` is a successful owned mined receipt, including receipts not
yet at configured confirmation depth. Existing txmanager ownership/dedup applies; these are neither
submission counts nor globally unique economic wins. LI.FI `standing_quote` counts acknowledged
changed records (`published`/`withdrawn`) and local rejection attempts (`rejected/<reason>`), including
retries, not upstream client quote responses. Scrape loss, restarts and replica ownership still limit
business totals; log identities permit external dedup. Deployment is a scrape/resource identity,
not an order-ID label. Optional startup symbol/decimals warm-up is cancellable background work and
cannot hold the HTTP/order loops behind a symbol RPC. Newly warmed trusted tokens emit
`trusted token metadata` with chain/address and verified fields; unknown fields stay absent.
LI.FI `discount_api_error` distinguishes a failed lookup for physical inventory from no inventory.
A LI.FI `strategy_declined` rejection log carries `detail`, the check the default strategy failed for that
pair (for example `quote maximum 5 is below minimum amount 10`); declined fills log the same kind of `reason`.

UniswapX `quote returned` and RFQ `quote response returned` prove a successful local response write,
not client receipt. Planner decisions, failed writes, assignments and confirmed fills are distinct
observations. Known-pair records include exact raw amounts and optional verified decimals/symbols;
unknown units stay raw. Required fill output is an order requirement, not realized Transfer output
or PnL. Sampling, debug level, ingestion and retention can make event totals incomplete.

Configured policy/adapters and the existing API/route validation remain eligibility authorities.
`pairInScope=true` names the diagnostic proof in `pairScopeSource`: current validated
inventory/candidates or validated routes, including zero capacity. UniswapX dynamic proof expires
with quote state; LI.FI revalidates and ages configured-route proof. This is not a new trading rule or
complete configured token list. Missing validation can still leave eligible directions unproven.
Metadata never establishes support. Optional metadata reads reuse the chain-scoped decimals cache;
startup and new trusted tokens are enriched asynchronously. Rejected arbitrary inputs trigger no optional
metadata lookup, and unknown decimals are never assumed to be18.

Native UX exclusive assignments and RFQ `quote award pair verified` carry directed pair evidence
without preceding quote logs. RFQ also retains the initial backend-assignment observation and
`assignmentObservedAt`; verification can occur later. Consumers must deduplicate stable order/hash
identity by chain and logical deployment, preserving deployment identity across replicas. These
observations do not establish every auction win, a fill, or profit; unvalidated assignments remain
unattributed.

LI.FI emits acknowledged standing pair rows followed by a completion header. Empty/suspended
snapshots clear earlier state; failed submissions are uncertain. Consumers must check completeness
and expiry and avoid fallback to older positive capacity after a newer partial/uncertain cohort.
Replica alternatives and unlike token units must not be summed as independent cash.

LI.FI can observe selection of our standing quote: recovery already filters orders by our executor's
`exclusiveFor`, and a live payload may explicitly name that executor in `quote.exclusiveFor`.
These are matched assignments, not price requests or completed fills. The bounded workflow counter
`matched_order/admitted` counts proven own-match insertions into the existing inbox; queued/recovery
duplicates are suppressed by that inbox. It has no token/order-ID labels or new identity store.
After dequeue, reconnect, recovery or on another replica the same assignment may be admitted again:
this is an admission-observation counter, not a globally unique win total. `matched order admitted`
logs carry stable order identity for external dedup. Unknown or explicitly foreign live ownership
is not credited. Upstream client response counts remain unavailable; refresh/publish retries remain
local attempts, not matches.

Retired LI.FI families are `lifi_active_quote_max_input_atomic_units`, `solver_bot_quote_published`
and `solver_bot_quote_standing_rejections_total`. They exist in stage; external consumers need an
explicit migration. New event fields require rollout and cannot backfill old history. No replacement
dashboard templates, new service/store or telemetry deployment are included in this branch.

### RFQ rate alerts

[`alerts/rfq.rules.yaml`](alerts/rfq.rules.yaml) contains central Prometheus rules for sustained
nonce consumption without peer fills, order expirations after nonce retry exhaustion, and repeated
fee ceilings. They group sibling pods by sender EOA and separate other senders in the same namespace.
Their windows, thresholds and pending durations are file-driven monitoring policy; tune them before
loading. The repository ships tests and operator instructions in [`alerts/README.md`](alerts/README.md),
and CI runs `make test-alerts`. The rules still need provisioning through the existing monitoring
stack; shipping the file does not activate notifications.

## Configuration

For LI.FI, UniswapX, and RedStone OEV gas accounting, choose feed age limits using the
[shared oracle freshness rules](docs/LIQUIDLANE-CONVENTIONS.md#reads-and-freshness).
A `chain.multicallAddress` override must support `aggregate3` and `getCurrentBlockTimestamp`;
incompatible contracts fail startup when gas accounting is enabled.

Config is YAML with a two-stage decode: the framework reads `solver.name` to select the
implementation and hands the opaque `solver.config` block to that solver to type. Each solver has its
own fully annotated example under `config/` (see the *Example config* column above) — every field,
including the applicable shared `chain`/`signer`/`txManager`/`observability` blocks, is documented
inline there.

All chain RPC endpoints (`rpcUrl`, `rpcFallbackUrls`, and `writeRpcUrl`) must use HTTP(S).
The unused `chain.wsUrl` option has been removed. LI.FI and RedStone retain their protocol feeds.
Read fallbacks are tried in order when the primary is unavailable. `chain.rpcAttemptTimeoutMs`
bounds each HTTP(S) endpoint attempt, including reading its response body, for read and write RPCs.
It defaults to `20000` (20 seconds) when omitted or zero; negative or overflowing values are rejected.
For example, `rpcAttemptTimeoutMs: 5000` allows up to 5 seconds per endpoint attempt. This is not a
total fallback-chain budget: a shorter caller deadline is divided across the remaining endpoints.
The txmanager's shorter fee/receipt budgets and `broadcastTimeoutMs` still apply.
When using eRPC, this bounds the solver's wait for eRPC, including eRPC's internal
retries; upstream timeouts and retries inside eRPC must be configured separately.
URL Basic credentials belong to each endpoint: fallback requests use the fallback's own userinfo,
and receive no Authorization header when that URL has none.
Normal signed broadcasts and latest mined admission nonce reads
for the native manager are pinned to `writeRpcUrl`, or the primary `rpcUrl` when it is omitted, and never fall over across
endpoints. Native fee replacements use the same route.
Sender balance and nonce telemetry (the periodic account snapshot behind the `solver_bot_txmanager_account_*`
metrics) always uses the read RPC, never `writeRpcUrl`, so a submission relay that rate-limits reads cannot
stall it; broadcasts, admission nonce reads and replacement nonce checks reach the write endpoint.
Receipt confirmation uses the
[canonicality checks](docs/TXMANAGER-PLAN.md#5-receipt-polling-and-confirmation) independently of endpoint
affinity, while retaining normal read fallbacks. An HTTP 3xx response is not followed and falls through to the next read
endpoint. A non-final endpoint's JSON-RPC `null` receipt or header result falls through
to the next read endpoint; the final endpoint's `null` remains the ordinary not-found result.
SDK read batches preserve this policy only when all receipt/header members are null and no member
has an RPC error. Any receipt/header evidence retains the entire primary response. Batches stay intact,
retain their IDs, and never retry as individual calls. Pending receipt/transaction batches also disable
eRPC empty-result retries. Body-read failures use normal read fallback; the SDK retains its response validation and size limits.
Unavailable multi-read snapshots retry on a later poll; OEV compares both number and hash around each latest-state
snapshot and retries a changed head once immediately. A second crossing fails startup or retains the runtime's
last-known-good snapshot until the next poll. An explicit write endpoint must report the same chain ID as the read endpoint.

Every transaction-sending process verifies the write endpoint's latest mined nonce at startup and reads it
again before each new send. Foreign pending transactions do not keep `/readyz` false. A nonce RPC failure
rejects that send before signing; a later request can retry the RPC. Receipt confirmation still follows
the configured confirmation depth and canonicality checks.

Before replacing or rebroadcasting a tracked transaction, the manager checks the latest mined nonce.
If it has advanced beyond the tracked nonce, broadcasting stops. Owned receipts retain priority; when
every owned hash returns `NotFound`, a higher mined nonce can end tracking with `nonce_consumed`, an
unknown business result requiring protocol reconciliation. Pending nonce advancement alone does not
stop replacement of this process's own pending transaction. See
[nonce conflict and restart behavior](docs/TXMANAGER-PLAN.md#6-rpc-routing-nonce-conflicts-and-restart).
For controlled maintenance, reconcile outstanding private submissions before reusing the EOA. LiquidLane state reads always use RPC `latest`; an archive node is not required.

**Never commit a real key or live config** — keys are supplied via env/file behind the `Signer`
interface; `*.local.*` and `.env` are gitignored.

## Code generation

Generated code is committed for hermetic builds; refresh from upstream on demand:

```bash
make refresh-abi FORGE_OUT=../rfq/out   # re-vendor contract ABIs from a Foundry build
make refresh-openapi                    # re-pull the production 3F contract
make refresh-rfq-openapi                # re-pull the RFQ backend OpenAPI spec
make generate                           # regenerate bindings + API client
make test-tooling                       # offline registration and refresh failure checks
```

Refresh targets validate staged schema/ABI files before replacing vendored files. Fetch or extraction
failure preserves the existing contracts. `OPENAPI_URL` and the drift registry both use the 3F
production schema; override it explicitly when reviewing a different environment. PR CI checks schema
registration offline; the scheduled drift watcher checks live upstream changes separately.

## Contributing

Engineering conventions — the modular framework/integration boundary, config-driven configuration,
modern Go 1.27 style, the required test/lint/format gate, and secure-coding rules — are in
[`CLAUDE.md`](./CLAUDE.md) (`AGENTS.md` is a symlink to it). Every change must keep
`make format && make test && make lint` green and unit-test new logic.

Merkle recipes run through the SDK transaction manager using the independently versioned [Merkle SDK integration](docs/MERKLE-SDK.md). Its `config.strategies` is a list of full executor addresses, for example `strategies: ["0x0000000000000000000000000000000000000010"]`. Each lowercase address is the strategy identity; labels and strategy objects are rejected.

The SDK is public and pinned in `go.mod`; normal Go and Docker builds download it
without a GitHub token or a local merkle-executor checkout.
Merkle preparation, RFQ admission and signing share `txManager.maxGas`
(default 16,777,216), bounded by the current block gas limit.

Self-contained recipes automatically batch useful state-driven executions through
that SDK. External quotes and proofs are prepared separately for each execution.
The executor list sets processing priority; spending recipes must reserve funds
needed for withdrawals. A compatible EIP-7702 process signer also batches different
executors in that order. Fresh plans submit without a second simulation. Signed attempts retain their exact
identity through in-process retries, using the SDK transaction manager. Pending transactions,
orders and reservations live only in RAM; restart loses tracking while external
work may continue. Remove `stateDir` from Merkle configuration; strict decoding
rejects it. Settle existing work before upgrading and use one process per signer.

Invalid executor candidates are reported while healthy candidates continue.
Ready work can continue within the same keeper cycle; hosts otherwise use their
normal polling cadence.

The SDK reads signed permission bundles through `GET /merkle/{adapter}/{root}` under the configured curator API URL.
The SDK reads `recipeHash` and `recipeBlock` at a pinned block and retrieves the original
`SetRecipe` event only from that single publication block. It verifies the recipe bytes against
the current commitment without scanning historical block ranges. Merkle hosts use their existing
chain connection and require no separate recipe indexer URL.

Polling is fixed at 15 seconds and operation timeout at 30 seconds. An offer pass that changed an offer is followed at once by another, up to 8 in a row. `pollInterval` and
`operationTimeout` are not configuration fields. Curator settings accept only `url`; its HTTP timeout and response limit are fixed at 10 seconds and 2 MiB.

For generic recipe execution, the authenticated recipe supplies on-chain readiness and completion checks. Successful
simulations with all Manage gates closed and no Call or Approve work wait without
sending; malformed results and failed simulations remain errors. A zero request ID
does not imply waiting when a separate recipe gate authorizes the action.

Curator's standalone **Redeem USN to USDC** automation uses this generic `merkle`
solver: configure its executor address in `strategies`. It redeems the account's
live USN balance and remains idle when empty. The preceding sUSN request and claim
are separate automations; Noon issuer access and liquidity must still pass simulation.

The independent `threef-merkle` solver runs native 3F API-key PUSH offers with a
dedicated curator BF, a MerkleAccount maker and guarded account-side minting.
Configure one recipe `executor`, `policy: ${THREEF_POLICY}`, one broker and an API-key environment reference using
[the example YAML](config/threef-merkle.example.yaml), then complete enrollment as
described in [the 3F Merkle runbook](docs/THREEF-MERKLE.md). The generic `merkle`
solver rejects the `threeF` field. The policy and executor must use the same maker account.
Offers use that policy's live budgets, the account's idle cash plus what the recipe's committed
funding sources can withdraw, and 3F auction asset data. That funding figure comes from replaying
the recipe's funding steps in one `eth_call`, which needs the account's Curator permission tree
(fetched once per root) and an RPC that accepts `eth_call` code overrides. Offers do not depend on
either: without them the figure is estimated from the recipe's limits. An offer expires at the auction's solve start plus
`offerExpiryBuffer` (default `2h`), and an unaccepted offer is re-posted in place when
more principal fits or its return is above the current price. Cash goes to the auction that solves
first: each pass sizes the auctions by solve start, earliest first, as if no unaccepted offer were
open, and changes the offers to match. When an earlier auction wants more than is free, the
unaccepted offer on the later auction is re-posted with a smaller principal, priced like a new bid
of that size, and the earlier auction is bid on in the same pass, as soon as 3F confirms the
smaller offer. An offer above the account's cash or the policy budget is reduced
the same way. An offer is cancelled only when nothing is left for it, no valid price exists at the
smaller size, or 3F refuses the re-post. A cancelled offer, including one cancelled in the curator
UI, does not stop a new bid on its auction. An unaccepted offer whose auction solves within
`solveStartLock` (default `5m`), or has started solving, is neither grown nor reduced for another
auction, and an accepted offer is never touched. Auctions with the same solve start go by auction
ID, one with no solve start ranks after those that have one, and one already solving is bid on
only with what the others leave. An auction whose solve start is set but unreadable is ignored:
no bid, and an open offer on it is left as it is. With `chains`,
Ethereum and the other chains' auctions funded by the same token rank in one list. Curator supplies permission data and proofs
for mint execution and for that replay. The recipe caller may be the process signer or an
AccessManager granting that signer immediate `RecipeExecutor.execute` permission.
The solver rechecks this grant before submitting offers and uses the shared SDK
for forwarded mint simulation and execution. Its recipe must support
the enabled policy pairs and supplies request/principal/yield inputs; inactive groups receive zero principal. Gates and fixed funding calls remain curator-owned. One RAM workflow and the SDK transaction manager serialize all markets. Automatic offers reserve existing commitments
and use account idle cash; simulation never submits or cancels API offers.
`chains` (with `attestationUrl`) lets the same account bid on other OP Stack chains with Circle
CCTP v2, Base first: each entry names the chain's RPC, the account's `manager` and `policy` there,
the Ethereum `fundExecutor` and `mintExecutor`, that network's 3F API key variable and a
`maxFeeGwei`. A won
request is bridged by the fund recipe, delivered on that chain by the signer (which therefore
needs native token there; it is the only transaction sent off Ethereum) and minted by the mint
recipe through the OptimismPortal. Starting a new bridge requires at least `bridgeCutoff`
(default `30m`) remaining before the mint deadline. Offers on all chains are sized from one ledger
so the same USDC is not promised twice. See [the runbook](docs/THREEF-MERKLE.md#other-chains).
Both 3F solvers honor the on-chain minimum and the auction APR bounds. Since the API
does not expose the lowest ramp APR, they use a quarter of the current `maxRate` as
a conservative auction minimum. Both auction bounds use
`amount * aprBps * rateBasisSeconds / (10_000 * 31_536_000)`, rounding the minimum up
and maximum down. Missing or invalid rates prevent offers; an on-chain floor above
the auction maximum also prevents an offer.
`rateBasisSeconds` is read from the exact JSON number and must
be a nonnegative int64 integer; omitted, null and zero values use the unscaled rate comparison.

The Merkle 3F solver can offer on multiple auctions. Outstanding offers reserve cash by funding token
and policy budget by funding/underlying pair; subsequent offers use only the remaining capacity.
Each auction retains its own RAM intent through uncertain POST responses; restart loses that intent.

Live commitments are maintained first. Each cycle then checks every relevant unanswered open/solvable
auction before bidding, reusing policy eligibility results within the pinned snapshot. There is no
per-cycle eligibility check cap. At zero pair budget,
new bids are blocked and UI offers without a retained intent require explicit UI cancellation because the canonical
budget-consuming check cannot establish their scope. The bot can cancel its own unaccepted retained
intent and never cancels accepted mint windows.

The `rfq-filler` recipe mode (also available as the execution-only `rfq-merkle` plugin) executes awarded orders through the RFQ Executor and committed
Merkle recipes. Each awarded fill is validated by one complete, unchanged outer
`eth_call` from the actual signer at the pinned block and gas budget; no RFQ
return-data probe or code-override support is required. Successful awarded
settlement supplies its work condition. It samples wall time before reading the
chain header so RPC latency consumes submission validity.
Confirmed fills retain inclusion watermarks in RAM to reject stale quote inventory, and completed award IDs until their signed deadlines. These protections last for the current process.
See [the RFQ Merkle runbook](docs/RFQ-MERKLE.md) and [configuration](config/rfq-merkle.example.yaml).

Local integration checks require Anvil on `PATH`: `make test-txmanager-anvil`,
`make test-merkle-sdk-anvil`, and `make test-rfq-merkle-anvil`. They separately exercise the unchanged native transaction engine, RAM SDK ownership,
and canonical RFQ settlement without live services. `make test-iris-fork` runs the `iris`
solver end to end against a mainnet fork (set `ETH_RPC_URL_MAINNET`) on the curator UI's own
recipes: quotes on Aave and Morpho markets, bond funding from Aave, the borrower's `take` on
the deployed Iris, and settlement back to the account. `make refresh-iris-fixture` recompiles
those recipes from a curator-frontend checkout.

Merkle integrations, including the recipe mode of `rfq-filler` and the `uniswapx-merkle` and `lifi-merkle` solvers,
use the same SDK transaction implementation as merkle-executor.
Native integrations retain `internal/txmanager`, including their fee policy, retries,
telemetry and shutdown behavior. Deploy each solver process with its own signer.
The SDK host lifecycle and Merkle metrics are described in [the integration guide](docs/MERKLE-SDK.md).
