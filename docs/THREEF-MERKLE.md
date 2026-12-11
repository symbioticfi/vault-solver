# 3F Merkle execution

The `threef-merkle` solver runs native API-key PUSH offers for one MerkleAccount
and executes one guarded mint recipe covering all configured funding pairs. The adapter-based `3f-bridge-facilitator`
solver and generic `merkle` solver run independently. No liquidity is aggregated
between their accounts. Use [the example YAML](../config/threef-merkle.example.yaml)
with the regular chain, signer and process transaction manager configuration.

```yaml
solvers:
  - name: threef-merkle
    config:
      mode: simulate
      executor: "0x0000000000000000000000000000000000000010"
      policy: ${THREEF_POLICY}
      curator:
        url: https://curator.example.invalid/api/v1
      url: https://bf.3f.xyz
      apiKeyEnv: THREEF_API_KEY
      broker: "0x0000000000000000000000000000000000000040"
```

`apiKeyEnv` names the environment variable holding the 3F BF API key; the solver refuses
to start when it is unset. The Curator permission service needs no API credential.

## Other chains

`chains` lets the same account bid on 3F auctions on other OP Stack chains with Circle
CCTP v2 (Base first). The design, the cash ledger and the startup checks are in
[THREEF-BASE-PLAN.md](THREEF-BASE-PLAN.md); this is what an operator sets and should
expect.

```yaml
      attestationUrl: https://iris-api.circle.com
      chains:
        - chainId: 8453
          rpcUrl: ${BASE_RPC_URL}
          manager: "0x..."        # AccessManager on that chain, the 3F maker there
          policy: "0x..."         # ThreeFPolicy on that chain
          fundExecutor: "0x..."   # Ethereum RecipeExecutor, fund recipe
          mintExecutor: "0x..."   # Ethereum RecipeExecutor, mint recipe
          apiKeyEnv: THREEF_BASE_API_KEY
          maxFeeGwei: 0.5
          # broker: "0x..."       # only if another facilitator owns this key
```

- 3F issues one API key per network (docs.3f.xyz, "Push Offers": each network has its
  own key and its own offer address). The same facilitator generates it by signing
  `GenerateFacilitatorApiKey` with that network's chain ID, then enrolls `manager` and
  selects it as the default offer address there. So `apiKeyEnv` is required per chain,
  and `broker` defaults to the solver's. Startup checks the facilitator and the maker
  against what 3F reports for the key on that chain's route.
- The account acts on that chain through `manager`, which it controls from Ethereum by
  its portal alias. A won request takes three transactions: the fund recipe burns USDC
  on Ethereum through CCTP, the signer delivers it on the chain (`receiveMessage`), and
  the mint recipe sends a portal deposit that mints from the manager's balance.
  Ready CCTP receives share a Base transaction, and ready mint deposits can share
  one Ethereum transaction while executing individually on Base.
- In `send` mode the signer needs native token on that chain for delivery.
  `maxFeeGwei` caps the relay fee and `confirmations` (default 1) sets confirmation depth.
  Startup logs an error when the balance is zero.
- The remote RPC must support `eth_call` code overrides for the read-only policy
  eligibility check. The solver checks each bid against the request's collateral budget
  and the committed mint recipe's cap.
- Offers on every chain are sized from one ledger of the shared funding token, so the
  same USDC is not promised twice. If a chain's RPC, its 3F route or Circle cannot be
  read, offers in that token are left as they are on every chain until it can; offers in
  other tokens and all mints carry on.
- A bridge is not started for a request whose mint deadline is closer than
  `bridgeCutoff` (default 30 minutes); that is logged as a missed window.
- Startup fails unless both executors serve the Ethereum mint executor's account and
  caller, the recipes are the fund and mint recipes for `manager` and `policy`, the
  account's alias is an immediate admin of `manager`, the chain is the CCTP domain the
  fund recipe burns towards, and 3F and the policy there name `manager` as the maker.

The account is the maker. A dedicated, 3F-approved BF EOA and API key serve one
curator/default account. The executor's account and caller are discovered together at a
pinned block; its account must be the default maker. The caller may be the process
signer or an OpenZeppelin AccessManager. For AccessManager execution, grant the
process signer immediate (zero-delay) permission for `RecipeExecutor.execute`.
The SDK keeps the manager as the authenticated recipe caller and the EOA as the
transaction sender, then forwards through `AccessManager.execute`. Missing or
delayed grants prevent offers and mint execution; no scheduling is performed.
No additional configuration field is required.
Set `THREEF_POLICY` to the deployed policy. Its `account()` must match the executor
account at startup and at each offer snapshot. Every execution group must charge
that same policy. The chain comes from the host configuration. Use
`https://bf.3f.xyz` for mainnet or `https://bf.dev.gcp.3f.xyz` for Sepolia, with
credentials and contracts for the selected network.
Mint permissions can bind amounts to runtime inputs or to on-chain recipe results.
The provider discovers the `consume` call and its bindings; it does not assume an
inner input layout. For on-chain amounts it supplies only the request and records
the expected authorization amounts as result witnesses checked by the SDK's full
transaction simulation. Dynamic collateral pairs come from pending auction metadata
and are attested by the policy before use.
Mode defaults to `simulate`. Switch to `send` to authorize offers, mint execution and CCTP relays.
One configuration selects one executor and BF/default account. The configured policy and 3F auction catalog supply the offer funding pairs;
position-manager and collateral-token reads resolve their underlying assets.
The recipe supplies execution bindings for request/principal/yield Inputs. Inactive groups
receive zero principal; the recipe determines which calls execute. The solver adds
no group-count limit, canonical guard comparison, mint-gate rule, or separate
funding-gate proof. Fixed withdrawals and additional Call/Approve steps use the
curator-authorized program. Permission response and SDK input bounds still apply.
Retained offer intents bind the executor, recipe, account, policy and exact
upstream terms for in-process retries.
The SDK retrieves the original `SetRecipe` event only at the executor's known
`recipeBlock`, verifies its current commitment and checks the canonical snapshot.
Use one process per curator BF. Do not also list this executor in `merkle.strategies`
or share that BF/key with another independently allocating bot.

`threeF` is not a field of the generic `merkle` solver. The Merkle SDK runtime
and offer intents live in RAM. Remove `stateDir` from YAML; strict decoding rejects
it. Settle unresolved offers and signed work before upgrading or restarting.
Restart loses tracking and reservations while transactions and offers may continue
externally; no saved journal or signed-owner recovery remains.

Polling and mint strategy cadence are 15 seconds. Operations are bounded to
30 seconds, and the shared recipe cache holds the configured recipe within 16 MiB. The public Curator API uses `url` with the SDK's
10-second/2-MiB limits. Existing live commitments are maintained first: what a market can
no longer support is withdrawn or re-posted smaller and unresolved bids are retried, on what
is already known, so a failed read for a new bid cannot hold that up. A change there ends
the pass. Otherwise the pass checks every relevant open/solvable auction without a blocking
offer from this maker, matching its funding asset to the configured markets. Positive and
negative policy eligibility results are reused only within the same pinned snapshot. The
complete candidate list is checked before bidding, with no per-tick check cap or rotating
cursor. The pass then sizes every market's offers in one plan (below) and sends all of its
changes: withdrawals and smaller re-posts first, then retries, larger re-posts and new
bids. A withdrawal or smaller re-post that fails ends the pass; any other failure stops the
rest of that chain's changes only. A pass that changed offers is followed at once, not a
poll interval later, by another that reads fresh inventory, for up to `maxOfferPasses` (8)
passes in a row; after a full plan it normally finds nothing left. A pass that errors or
changes nothing waits for the poll.
Financial amounts, account identity and manual inputs are not configuration fields.

One-time setup follows the [3F onboarding guide](https://docs.3f.xyz/bridge-facilitator/onboarding):
3F approves the dedicated BF EOA; that EOA generates its API key with a private
off-chain `GenerateFacilitatorApiKey` signature (grunt-api, version 1, chain 1).
Generate and rotate that key through the curator UI or the provider's onboarding tooling.
Load it into the bot's `apiKeyEnv` using your secret manager.
The account approves the `EnrollMaker(broker,maker,deadline)` digest through its
permitted `sign` call. The frontend can submit this enrollment and set the account
as the BF's default maker using the key. Enable maker submissions. Key rotation is
an explicit BF-owner operation; the running solver never rotates keys on startup.
The key may be given to the curator UI for listing, creation and cancellation.
It is resolved from the named environment variable at each HTTP request, never
persisted in a workflow or logged. Missing/disabled enrollment, wrong BF or a changed
default maker stops the workflow before mutations.

For execution, the host decodes the funding pair/policy and the principal, yield
and request Input bindings from the account capability. It does not reconstruct or compare its
internal guards. The SDK authenticates permissions and simulates the complete recipe.
A pinned read-only policy simulation resolves native factory/Facility
membership and verifies the exact funding pair's budget debit; an API position
manager address is never substituted for collateral underlying. This simulation
is a read, not a live transaction or proof of signer access.

Offer discovery does not call Curator. Sizing asks it for the permission tree once per
root. With a verified tree, Ethereum bids use the same mint-group bindings as execution
and the same per-request reservation check as Base. Outstanding bids for that request
reduce the principal available under the committed cap. Offers on a pair the committed
recipe no longer mints are withdrawn, since an accepted one could not be minted. Without the tree, Ethereum
leaves offers as they are when a recipe has a possible principal cap. Recipes without
such a bound can still use estimated funding limits. The mint simulation enforces the
full recipe when preparing execution.
Offers use the configured policy, auction metadata, on-chain asset resolution and
native policy eligibility simulation. Before each API mutation, shared SDK
discovery authenticates fresh account, caller, recipe and root metadata. The host
rechecks every committed leaf role. The shared SDK also checks the sender's immediate
AccessManager execution grant at the fresh block before any offer creation or
cancellation. Both original and fresh block pins close after these reads.
This offer-only authorization needs no executable mint. Curator is needed only to prepare execution
with the actual permission data and Merkle proofs. Configure the executor recipe
to support the policy's enabled funding pairs; additional recipe-specific amount
restrictions are applied during execution, not advertised as policy capacity.

Automatic offers count **what the committed recipe can fund**: the account's idle cash
plus what its funding sources pay. A funding recipe tops the balance up from its
sources in order, each withdrawing `min(amount - live balance, limit)`.

The pass first **replays those steps** (`internal/merklerecipe.SimulatedFunding`): one
`eth_call` at the pinned block runs the recipe up to its last withdrawal through the
SDK's prefix lens, code placed at the executor for that call only, and reads the
account's balance afterwards. Every withdrawal really happens inside the call and is
checked against the permission tree, and each limit is read after the withdrawals
before it, so sources that share liquidity pay only what is there. The probe is not a
run of the recipe: the amount wanted is set out of reach so each source pays all it
can, and the recipe's checks on its keeper inputs (the per-run principal bound among
them) are left out, while checks on what the steps did still run. It needs the
account's permission tree, which the pass fetches from Curator once per root, and an
RPC that accepts `eth_call` code overrides. Nothing is sent.

When the replay cannot run (Curator down, no override support, a funding step that
depends on another keeper input, a withdrawal that reverts at its full limit) the pass
falls back to the **estimate** `internal/merklerecipe.FundingCapacity` and records why
on the span. The estimate finds every limit by reading the recipe backwards from its managed
steps, evaluates the limits once from the recipe's own queries (static calls from the
executor, as it would make them), and adds them to the cash. When a reader takes a bound
shortfall, the estimate calls its uncapped overload. The replay retains the original bindings.
Aave V4 spokes on one hub withdraw from the same hub liquidity, and each spoke's limit
reports all of it, so those limits are capped together at the hub asset's liquidity
(`Spoke.getReserve`, then `Hub.getAssetLiquidity`, at the same block) instead of being
added. That cap is the only sharing the estimate knows about: other kinds of sources
that share liquidity are still counted in full each here. The replay above has no such
gap, since it detects nothing and simply runs the withdrawals.
The same estimate is what rfq-backend publishes as `maxAssets`, and the package is
shared so other Merkle solvers can use it. Both figures hold at one block: a source
can pay less by mint time, in which case the mint reverts on the recipe's own checks
and the window is missed. If a limit cannot be read (an RPC failure, a query bound to
runtime values, a limit that scales with a keeper input), sizing falls back to idle
cash for that pass and the reason is recorded on the span.
New offers use cryptographically random nonces from 1 through 2^63-1, encoded as decimal
strings. Although the on-chain field is uint256, 3F's offer storage is limited to 64 bits.
The API client rejects larger nonces locally. A saved nonce wider than 64 bits is
discarded only when there is no matching API offer and no confirmed offer ID,
allowing the next eligible auction to proceed. Other uncertain offers retain their nonce and terms.
Capacity is the minimum of that cash, the policy's remaining pair budget, the
request's uint128 amount range and the auction's advertised request size.
Like the standalone 3F solver, it can offer on multiple auctions: each live offer
reserves cash for its funding token and budget for its funding/underlying pair.
Only the remainder is available for the next offer. Each auction has its own
RAM intent; creating another offer cannot overwrite it. Reservations include
UI offers and unresolved submissions, without counting an API row and its retained intent
twice. Missing API rows retain their reservations. Unknown POST outcomes retry the
same maker, auction, nonce and terms after rechecking native eligibility, remaining
cash, pair budget and rates. Another market cannot cancel or rekey that intent.
The workflow may cancel its own unaccepted offers or eligible requests within its
current market. API-key offers created in the UI are reconciled by the
same mint provider. Liquidity outside the recipe's committed funding sources is never
counted.

Offers are priced by `internal/threef.OfferReturn`, the function the non-Merkle 3F
solver also uses, so the two cannot drift. The price is the policy floor (the ceiling
of principal times the policy's minimum divided by 1e8, a nonannual yield/principal
ratio) plus a partial-fill margin of `max(2, ceil(principal / 1e6))` base units. An
offer priced exactly at the floor fails the policy check when 3F accepts part of it,
because the pro-rated return rounds down while the floor rounds up. With no floor the
price is the auction maximum, and it is never below the auction minimum. The margin
is required, not best effort: `termsMismatch` rejects any return under floor plus
margin. So an auction whose maximum leaves no room for the margin is skipped (the
shared function would price it at the maximum, which the native solver accepts), and
an existing offer priced at the bare floor is re-posted with the margin, or withdrawn
if it cannot be. The auction's exact decimal maximum
rate bounds that offer, scaled by its `rateBasisSeconds` over a 365-day year when
provided. Both the rate and period use the original JSON numbers before generated float32
decoding. Negative, fractional and overflowing periods are rejected; an omitted,
null or zero period uses the unscaled comparison. The policy
floor is not annualized. One unsigned PUSH POST uses the BF as wire `maker`, omits
`chainId`, `executionMode` and signatures, and sets `useCallback:false`. The API
stores the account as maker. An offer expires at the auction's `solve_start_time` plus
`offerExpiryBuffer` (default 2 hours, as the non-Merkle solver uses), or at now plus the buffer when the solve
start is missing or past. The expiration only has to outlast acceptance: 3F confirmed
the mint window is separate and starts when the engine accepts the offer, and on
chain `Request.mint` reads only the authorized amounts (only the pull path,
`Request.consume`, checks `offer.expiration`). So the buffer is only the time the
engine may take to accept after the solve starts, and it is the same on every chain. Unaccepted offers reserve their full principal;
accepted mint windows reserve their pending principal. A cancelled offer does not
block its auction, whoever cancelled it (the bot, the curator UI, or a process before
a restart): the auction is bid on again as soon as an offer fits. Only a live or
unresolved offer of this account keeps an auction from a new bid.

An unaccepted (`SUBMITTED`) offer is judged in one place each pass (`review`): it is
withdrawn when the market can no longer support it (reserved cash or budget above
what is there, an ineligible request, a changed recipe, or terms no price can fix),
re-posted when better terms fit, and otherwise left alone. Withdrawals go first, then
retries of unknown posts, then one re-post. Better terms are a larger principal that
now fits (`min(capacity + its principal, maxPrincipal, amountRequested)`), a return
above the current price, or terms that no longer fit but can be re-priced. 3F keys an update on auction, maker and nonce. An
accepted offer is never touched. An offer that holds more than the market can give it
(above the cash or the pair budget, above the request's mint cap, or owed to an auction
that solves sooner, below) is re-posted smaller the same way: the principal that fits,
under the offer's nonce, at the return a new bid of that size would carry, which is
`OfferReturn` on the new principal checked by `termsMismatch` against the policy floor,
the partial-fill margin and both auction bounds. The return is recomputed, never
pro-rated from the old one, so the policy accepts the smaller offer exactly as it would
a new bid. 3F resizes an existing offer down in an update as it does up (confirmed
2026-12-08). Until 3F lists the smaller principal the larger one stays reserved. An offer
is withdrawn only when nothing is left for it, no valid price exists at the smaller
size, its auction is no longer open, or 3F refused a re-post of it.

Cash goes to the auction that solves first (SYM-1022). One pass plans every offer of the
account from one read (`offer_plan.go`), as if no unaccepted offer were open:

- Auctions are sized one after another, and each reserves what it gets, so the next is
  sized on what is left. Unaccepted offers whose auction solves within `solveStartLock`
  (default 5 minutes) or is already solving come first and are never grown, so they keep
  what they hold: a re-post that close could race the solve. The rest follow by
  `solve_start_time`, earliest first, then those with no solve start, then unanswered
  auctions already solving. An auction whose `solve_start_time` is set but is not an RFC 3339
  time is left out of the plan and logged at error: it is not bid on, and an offer on it keeps
  its reservation and is neither re-posted nor withdrawn. Equal solve starts go by auction ID: an order that never
  changes cannot move cash back and forth. The ordering is shared with the native solver
  (`internal/threef`).
- An auction is sized within its market's capacity: the lesser of the pair budget and the
  cash, less what accepted offers, unresolved bids and the auctions sized before it
  reserve. `min(maxPrincipal, amountRequested)`, the request's eligibility and the terms
  checks apply as for any bid.
- The result is compared with what 3F lists, and only the difference is sent. An offer
  that got less than it holds, because an earlier auction took the cash or because cash
  or budget dropped, is re-posted smaller by `review`, or withdrawn when nothing is left
  for it. A drop is therefore taken from the offer solving last first, and from one
  about to solve only when the others cannot cover it.
- Withdrawals and smaller re-posts are sent first, so cash is taken back, confirmed by
  3F's response, and only then given out, in the same pass.

An accepted offer is never touched. An offer about to solve is still withdrawn or
re-posted when its own terms stop fitting the market. The lock replaced the minimum gap
between solve starts the issue first asked for (2026-12-07): keeping an allocation inside
a gap needs the plan to track what every open offer holds, and the gap was there to keep
re-posts away from the solve, which the lock does directly.

Markets that draw on the same cash (two pairs funded by one token, or Ethereum and
another chain) are sized in the same plan. With chains, the plan counts each chain's
reservations on the figures the shared ledger reads (`sharedCash`), so a reservation the
plan moves on one chain changes the cash of the other at once. For the same reason a
market on a shared ledger checks the requests of unanswered auctions even when its cash
reads zero: an offer on another chain whose auction solves later may be holding it.

An offer that gives up all its cash is cancelled, and a restart does not change
when its auction is bid on again. Shrinking and cancelling cover every unaccepted
offer on an eligible request with this market's funding asset, including ones made
in the curator UI, because after a restart the bot cannot tell them apart.
The re-post is retained in RAM before the POST. A confirmed update replaces the
intent's terms. While the outcome is unknown the larger principal stays reserved, the
API row may carry either set of terms, and the same re-post is retried, unless cash or
budget no longer covers it: the offer is then withdrawn instead. A refusal
(4xx, including 409) or a response naming another offer stops further re-posts of
that offer and leaves it at its listed terms. Unaccepted commitments within authenticated cancellation scope that exceed
cash/budget are re-posted smaller, or cancelled when nothing is left or no re-post can fix their terms, before new offers are created.
At zero remaining pair budget, the native check cannot attest a UI
request without a retained intent: the canonical `ThreeFPolicy.consume` requires positive principal and
`AssetRateLimits.consume` rejects disabled or exhausted budgets. The bot therefore
leaves those UI offers for explicit UI cancellation. It may still cancel its own
retained unaccepted intent, and it never cancels an accepted mint window. Zero
budget always blocks automatic bids. A separate budget-independent membership
interface or an explicit policy change is required to broaden UI cancellation;
API asset metadata alone does not grant that authority.

Each random nonce and immutable create intent is retained in RAM **before** the POST.
After an uncertain response, the bot reconciles the account/auction/nonce
and exact terms against API inventory. Maintenance and bidding share one authenticated
offer inventory and one auction response. Eligibility considers live commitments
and open/solvable candidates with the relevant funding token, not historical
auctions. Positive and negative results are memoized per request/market at the
current pin. A confirmed cancellation or creation ends the pass and discards its
inventory. Historical auctions with live commitments still participate in maintenance. Unknown POST outcomes of a new offer retry only the original immutable request. A definite rejection of the first POST clears that unsent intent. Rejection of a retry does not clear an earlier uncertain submission, and local expiration alone cannot prove an accepted mint authorization is gone. A confirmed offer missing from API inventory is not reposted; its principal stays reserved. Other auctions can use the remaining capacity. A pending signed transaction retains ownership. Simulation mode never submits
or cancels offers.

`AWAITING_MINT` is readiness, not funding completion. The provider reads the native
aggregate `mintAuthorization(account)` at the recipe's block, allowing several
accepted offers and later partial-fill windows. It does not derive mint amounts
from one offer row. Across every guarded group it uses the earliest eligible current API mint deadline (canonical request address breaks ties), reserves a
30-second margin and closes preparation by checking current enrollment/lease
after full simulation. The completed plan is submitted without another simulation. Earlier requests for another funding pair
or outside the current policy budget, yield floor or recipe cap are skipped so
they cannot block a later eligible request.
When idle cash covers the authorized Ethereum mint or CCTP burn, the keeper
tries an execution with empty result-gated funding payloads before that action.
If the compact execution reverts during admission, the keeper simulates the
full payload. The account
charges policy, approves, mints, receives PT/YT, verifies exact cash/PT/YT/budget
deltas and clears allowance atomically. Confirmed reconciliation requires the
canonical receipt and exactly one matching policy debit. Signed retries retain
their original identities and ownership even when the external lease later expires.

Provider list responses are capped at 2 MiB and inventories at 4096 rows. IDs must
be exact positive integers below 2^24 because the generated upstream client uses
float32 IDs; monetary quantities remain integer strings and `big.Int`. Redirects
are refused. API errors expose the HTTP status, not response bodies or credentials. The canonical
OpenAPI and solver-used contract ABI entries are vendored and regenerated with the Makefile.
`make refresh-merkle-abi` projects those entries directly from the contracts build using
`hack/merkle-abi.jq`, preserving their complete tuple definitions.

NAV discovers native account PT/YT independently of API enrollment and callback
history. Open PT uses face principal; YT uses native residual value; settled claims
use the exact PT-priority waterfall. Projected APR deliberately remains unavailable
for open YT without authoritative forecast economics and settlement horizon.

Validation covers host API wire payloads, ambiguous in-process submissions,
reservations and cancellation, aggregate authorizations, expired leases, curator-owned
guards and confirmed receipts. The canonical contracts' local 3F suite is
separate from live-provider approval, authenticated mainnet enrollment and minting.

## Implementation and validation

All hand-written 3F Merkle logic lives in `internal/solvers/merkle/threef`:
API transport/JSON admission, offer sizing and RAM intent reconciliation, policy snapshots,
recipe input extraction and the mint provider. One Run goroutine evaluates guarded markets sequentially. Live commitment
maintenance precedes a full scan of relevant unanswered auctions. One API client, planner, provider and RAM sender serve one executor strategy. The SDK keeper owns mint progress.
The mint provider logs the failed check at debug level before returning an idle result.
The solver records an offer cancellation after the API confirms it. The keeper admits no new offer work
while a signed recipe is pending. The SDK keeper's sender uses the shared
execution-group path for the configured mint strategy, including access-list
simulation and relay fanout when configured. There is no
optional 3F dispatch in `merkle` and no dependency on `bridgefacilitator` strategies.

Tests retain API wire/identity/bounds checks, ambiguous-POST retry identity,
reservations, cancellation, aggregate authorizations, lease expiry, alternative curator
guards and canonical receipt evidence. Dedicated startup tests cover mainnet and Sepolia,
shared caller/sender discovery, configured policy/account binding, grouped recipes,
cross-account rejection, reorgs, invalid accounts and failure before API mutation.
AccessManager tests cover immediate, missing, delayed and revoked grants, RPC and
decode failures, and reorgs after permission reads. Multi-auction tests cover shared cash, separate pair budgets, partial remaining capacity, RAM retry identity and cancellation isolation.
Offer tests cover the shared price at both policy precisions with the mainnet partial
consumption, expiration from the solve start, growing and re-pricing an open offer,
unresolved and refused updates, and re-bidding after a cancellation.
Regression tests also cover committed funding gates, exact raw JSON rate periods,
offers without a permission service, on-chain pair discovery, historical filtering, negative membership memoization,
full auction scans before bidding, maintenance before optional RPC failure and zero-budget
cancellation ownership.
Authenticated live-provider approval, enrollment and mainnet minting require
separate validation; local fixtures do not establish them.

## Open items

- [ ] Solve-order follow-ups (SYM-1022). 3F resizes an existing offer up or down
      (confirmed 2026-12-08). A refused re-post is withdrawn on the next pass. Withdrawals forced by
      a drop in cash or budget go out in a pass of their own, before unanswered auctions
      are checked, and the full plan follows in the next pass, run at once. No minimum
      amount or gap between solve starts is required before an offer is shrunk for an
      earlier auction. The cross-chain
      pass itself (`tickOffers`) has no test; the plan it runs is tested on books wired to
      the same ledger.

- [x] 3F confirmed (2026-11-30) that an API-key PUSH offer is resized by posting again
      with the same `auctionId`, maker and nonce while it is still `SUBMITTED` and not
      accepted, with `expectedReturn` updated to keep the rate. The "identical terms"
      rule in their API text is for signed PUSH offers only. A refused update is still
      logged once per offer and leaves the offer at its listed terms.
- [x] 3F confirmed (2026-11-30) that `expiration` only has to cover the time until the
      engine accepts the offer. The mint window is separate: it starts at acceptance,
      includes the time their authorization transaction takes to confirm, and is read
      from `mintDeadline` once the offer is `AWAITING_MINT`.
- The mint window is 2 hours from acceptance today (confirmed 2026-11-30; 3F may change
  it). 3F's docs (docs.3f.xyz, "Multi-Maker Signed PUSH" and "Onboarding, Acceptance
  timeout") define it per offer rather than as a constant: `mintDeadline` is "the
  effective deadline for funding after acceptance, returned by the API", and an offer
  not funded in time may be failed and given to another facilitator. The solver does
  not hardcode the length: mints and the bridge cutoff both read each offer's
  `mintDeadline`. The other-chain bridge needs about 25 minutes of it, and a request
  with less left is logged as a missed window.
