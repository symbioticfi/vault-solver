# RFQ orders through Merkle recipes

`rfq-filler` selects its path from local configuration: the existing `adapters`
list preserves native quoting and fills; `recipeExecutors` selects Merkle
quoting and fills. Setting both fails before startup. The execution implementation
is shared with the execution-only `rfq-merkle` plugin in `internal/solvers/merkle/rfq`.
Protocol-neutral connector logic lives in `internal/liquidlane/connector`: recipe route
discovery, signed-discount framing, recipe assembly, SDK admission of the outer simulation
and the RAM spend ledger. The signer lane, receipt tracking and discount selection
live in `internal/solvers/merkle/filler`, shared with the UniswapX and LI.FI Merkle fillers
([overview](MERKLE-FILLERS.md)). The RFQ package keeps the order feed and the Executor `fill` envelope.
It polls awarded `/api/v1/orders?filler=…&orderStatus=open`, obtains signed terms
from the backend discounts API, and builds:

`EOA → RFQ Executor → AccessManager → RecipeExecutor → MerkleAccount → LiquidLaneConnector`.
A recipe whose caller is the RFQ Executor uses the direct path.

An award with an [ERC-2612 signature](RFQ-PLAN.md#1-what-the-filler-does)
uses `Executor.fillWithPermit` for `EXACT` or `Executor.fillWithFullPermit` for `FULL`
in simulation, gas estimation and submission. Explicit null values for both
`permitSignature` and `permitAmount` select `Executor.fill`. The recipe caller, payment recipient and explicit recipe calls
stay unchanged. Queued reservations do not fetch the private signature. Each
submission attempt resolves it once and reuses it across candidate routes.

Use [the example config](../config/rfq-merkle.example.yaml). Configure the RFQ
`executor` and a `recipeExecutors: [...]` list. The first is the RFQ filler;
the list contains the funding recipes.
The example uses `backendSharedSecretEnv: "internal"` for an RFQ-backend-only
listener. Use a secret environment variable name when the listener is exposed
outside that network.
The EOA must be an authorized caller of the RFQ Executor. The solver derives each
payment connector from the original recipe's output-token approval using input 1,
checks its account and output asset, and authenticates the recipe's on-chain caller.
For an AccessManager caller, grant the RFQ Executor a role with zero execution delay
for the RecipeExecutor's `execute(bytes[],bytes[],uint256[],bytes[])` selector.
The SDK checks `canCall` at the pinned block and wraps the unchanged recipe calldata
in `AccessManager.execute(recipeExecutor, calldata)`. Missing or delayed grants
reject route initialization and fill construction. A later revocation also fails the
complete outer simulation. Recipe grants on the MerkleAccount remain assigned to
the RecipeExecutor, not to the manager or RFQ Executor. No manager address is added
to solver configuration: it is the recipe's authenticated caller.
The connector must be registered as version `2` in the Reactor's Liquid
Lane adapter factory (version `1` is a native adapter).

Backend quote requests carry capacity, price, token decimals and discount precision.
Connector quotes, discount listings and resolved terms require explicit precision
`100000000`, validated against the locally configured connector path. Missing or native
precision does not select a different execution path.
The solver derives account and recipe identities from the verified startup route cache.
Exactly one configured recipe must match the connector, RWA swap permission and output
asset; missing or ambiguous routes are declined. All supported RFQ quote paths (native external, native discounted and connector
discounted) perform no quote-time RPC, metadata warming or permission-service calls, and account/recipe identities are absent from backend
requests. The backend maps each connector to a `recipeExecutors` list and measures
each recipe against the requested RWA. It emits one capacity per connector/discount,
bounded by the lowest applicable recipe capacity, including zero; a failed recipe
read suppresses connector capacity. Award selection uses the same cached resolver;
fill construction checks fresh permissions, state and the complete outer settlement.
The SDK retrieves original recipe bytes at the executor's known `recipeBlock`.
Execution verifies current permissions and the complete outer fill; recipes remain unchanged.

Both full and `quoteOnly` Merkle deployments require `curator.url`: they use the same
startup discovery to verify the configured recipe's connector and permitted RWA tokens.
Discovery failure aborts startup. Quote-only mode reads permissions without starting
the shared fill transaction manager or polling orders. It does not discover routes from backend discount listings.
Merkle fills keep their active intent in RAM; `stateDir` is removed and rejected.
All configured recipes share one fill owner and the host
transaction manager.
Quote capacity is grouped by account and funding asset, not executor. Overlapping
recipes are alternatives; they cannot multiply that balance within a quote.
Use one order poller per RFQ Executor/filler identity; a second process for quotes must
set `quoteOnly: true`.
The award loop polls every three seconds during signing and confirmation. Reading all
open-order pages oldest first and refreshing reservations share a thirty-second timeout.
Preparation gets its own thirty-second timeout after a usable snapshot is fetched.
Split prices are reused for matching listings at the same observed block. A settled
fill wakes the loop to submit the next executable award.
Curator HTTP limits are ten seconds and 2 MiB. Secret configuration contains
environment variable names. The execution-only plugin has no quote server. Native RFQ mode keeps its existing
configurable polling limits.

The signed order tuple supplies the entire input and sum of output payments.
The solver tries a single connector first. When it needs multiple connectors, it sizes
legs using the shared Liquid Lane allocator and the backend's advertised capacity,
clipped by each connector's current `remainingAssets(token)` policy budget and
shared account/asset capacity. Each leg uses its own exact on-chain payout, and the
legs must cover the signed input and output together. For a single connector,
the signed output is the minimum for the order. Preparation uses the connector's
full rounded payout for the recipe approval, balance checks and spend reservation.
Capacity calculation belongs
to the backend. It estimates funding from each recipe's reads and checks current
roles with batched RPC calls. The complete outer settlement simulation checks ordered
withdrawals and shared liquidity before submission.
The quote path consumes the backend capacity and price and subtracts shared
account/asset reservations without RPC reads. The execution-only plugin consumes awards
from the backend.
The wall-clock observation is sampled before the header RPC; its latency consumes the unsigned submission deadline, including
when the chain clock is ahead of the host.

The SDK reads the committed `recipeHash` and `recipeBlock` at the pinned block,
retrieves `SetRecipe` only from that publication block and executor, and checks its body
against the current commitment. No historical block range is scanned. It reads the active root, authenticates the curator
tree, verifies masks/proofs and roles, and checks the canonical snapshot around
simulation. Each recipe uses its leg's signed terms, input amount and exact connector
payout. The amounts are Inputs 0 and 1. Recipe gates, additional actions and balance
checks remain curator-owned. The recipe and permission publication formats are unchanged;
call data and proofs come from the existing curator permission-tree service.
`LLExecuting` retains acquired inventory when its redemption leaves are empty;
otherwise its configured issuer calls execute before the complete outer fill succeeds.
It simulates the complete outer RFQ fill from the EOA so Reactor funding, recipe
authorization and output settlement are checked together.
The shared external-simulation admission path authenticates the inner call, fresh
metadata and roles, then runs that exact outer fill at the supplied pinned block
and transaction gas budget before closing both original and fresh block pins.
RFQ supplies no numerical result witness. The awarded fill's complete settlement
is its work condition; generic inner `HasWork` classification is not required.
A successful fill can therefore use existing RFQ Executor inventory even when an
inner Manage gate is closed, provided every committed recipe check and the full
signed award still succeeds. Generic recipe paths retain numerical witness and
result-based readiness validation. RFQ requires ordinary `eth_call` only; it does
not fetch recipe bytecode or install a nested return-data probe.

The host puts each connector amount and its unchanged signed terms in
`discountSwapInputs`. The `executorData` `Call[]` contains each SDK-assembled
`RecipeExecutor.execute` call, optionally wrapped by that recipe's AccessManager.
All legs settle atomically in the same Reactor fill.

The host preserves upstream discount integers and signature bytes. It checks ABI
framing and route identity; signatures and discount economics are enforced by the
contracts. It does not translate discount scales or verify EIP-712 signatures locally.
The host ABI-encodes valid hex signatures unchanged, including arbitrary-length
contract-wallet bytes. The SDK verifies the leaf, mask and proof; the committed
calldata length, offsets and pinned fields must admit the supplied signatures.
Existing fixed 65-byte templates need compatible permissions for other lengths.
The complete outer fill simulation must still succeed before admission.
The canonical `LLExecuting` recipe checks the exact payout for each leg.
An order can pay multiple recipients in the same output token.

The SDK can send eligible awards with consecutive nonces for one block.
Single and grouped fills share spend reservation and receipt reconciliation.
Each award's calldata and deadline stay in RAM through ambiguous submission. Each signed original and
replacement is captured before broadcast through the process transaction manager.
The earlier order/discount deadline bounds unsigned sending and replacement.
Resumption observes the same signed attempts and nonce without fetching new terms;
only a canonical owned inclusion or revert releases the signer fence. Restart
loses intent and transaction tracking while the transaction may still execute.
Settle old work before upgrading and use one active process per signer.

Quote inventory must match the verified recipe connector, RWA, account and asset.
Quotes subtract queued payouts and signed spends by funding account and asset.
The worker replans and simulates each fill, then replaces its estimate with the
exact spend before sizing the next award. Unsigned failures and reverts restore the estimate for open
awards. Holds expire at the signed deadline or when a complete poll omits the award.
Unresolved signed spends stay reserved. A confirmed spend is deducted until the
inventory reflects inclusion, and its watermark rejects older snapshots.
Completed award IDs prevent resubmission until their signed deadlines. Reservations,
watermarks and completed IDs live in RAM.

Sending deployments quote with a ready SDK manager and an award refresh within the
last two minutes. A completed reservation pass updates freshness before fill preparation.
An incomplete pass keeps existing reservations and leaves freshness at its prior value.
Lost receipt ownership stops quoting and keeps the spend reserved.
Check `solver_bot_workflow_last_event_timestamp{event="order_poll",outcome="success"}`
for the affected pod. Fill errors carry the order ID. Quote-only deployments serve
independently of the award poll.

The RFQ bridge ABI comes from [RFQ PR 25](https://github.com/symbioticfi/rfq/pull/25),
commit `de6dbd617bf3c1e8b4120419cbe5800efae7d410`. Connector and RecipeExecutor use the unchanged canonical adapters contract surface.
`make refresh-merkle-abi` projects only solver-used entries from canonical Foundry artifacts;
`make bindings` regenerates typed helpers. Capacity requires no connector/executor contract
extension, extra recipe metadata or separate funding configuration. Missing executors and
invalid backend capacity fail closed; execution still requires the full outer settlement simulation.

Tests cover signed award sizing, route capacity, unchanged recipe/permissions,
complete outer simulation, immediate/missing/delayed AccessManager grants, revoked
roles, reorgs, RAM intent retention, per-award receipt tracking and retries
without new API terms. `make test-rfq-merkle-anvil` executes
the complete outer fill against pinned canonical Reactor, Executor, RecipeExecutor,
MerkleAccount, LiquidLaneConnector and OpenZeppelin AccessManager bytecode with real EIP-712 signatures.
It checks two different awards filling in one 12-second block and settling independently. It
checks successful simulation and mined settlement, invalid signed economics,
funding lost after the capacity observation, an unauthorized sending EOA, and
manager-routed settlement with missing authorization or invalid signatures.
It also checks a signed two-connector fill through distinct AccessManagers and
atomic rollback when the second grant is revoked.
The fixture substitutes only external ERC20s, registries and the price feed; proxy
administration and deployment are outside its scope. Bytecode provenance and the
offline regeneration command are in `internal/solvers/merkle/rfq/testdata/outer-fill/`.
Local fixtures do not establish an
authenticated live backend, deployed bridge or mainnet execution.
