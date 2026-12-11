# 3F on Base for threef-merkle

Design record for adding Base (chain 8453) auctions to the `threef-merkle` solver.
Read [THREEF-MERKLE.md](THREEF-MERKLE.md) first; this document only describes what changes.

Contract and authoring references:

- adapters PR #56, `script/deploy/base-chain/ALIAS_RUNBOOK.md` at commit `9842e21`.
- curator-frontend PR #781, `docs/MERKLE-AUTOMATION.md`, section "3F on Base".

## Intent

One `threef-merkle` solver serves one Ethereum MerkleAccount. Today it bids on 3F
auctions on Ethereum and mints from the account's idle cash. We want the same solver
to also bid on 3F auctions on Base, funded by the same account.

The account cannot act on Base directly. It controls an OpenZeppelin AccessManager on
Base through its OP Stack alias. That manager is the 3F maker on Base: it holds the
USDC, PT and YT, and owns the Base `ThreeFPolicy`. USDC reaches it through Circle
CCTP v2. Every Base action starts as an Ethereum transaction from the solver. The
solver only reads Base; it never sends a transaction there.

## Goals

- Bid on Base 3F auctions using the Base policy's budget and minimum yield.
- Size Base bids by the rule the solver uses on Ethereum today (idle cash and policy
  budget), with the Base cash added: the manager's balance on Base and USDC already in
  transit, on top of the account's idle USDC on Ethereum.
- After a win, bridge only the missing amount, deliver it on Base, then mint.
- If the manager already holds enough, mint without bridging.
- Never promise the same USDC to an Ethereum auction and a Base auction.
- Survive a restart at any point without sending a second bridge or mint for the same
  win, and without losing track of USDC in transit.
- Bring the offer logic in line with the non-Merkle 3F solver on both chains: a long
  offer expiration, growing an open offer in place, and the partial-fill price margin.
- With no `base` block in the config, behave as today apart from those offer changes.

## Non-goals

- Redeeming Base positions. The solver does not redeem on Ethereum either; redeem is a
  manual action in the curator UI.
- Returning USDC from Base to Ethereum. USDC on the manager stays there and funds later
  Base wins. The return recipe exists and can be run by hand.
- Using CCTP Fast Transfer or Circle's Forwarding Service.
- Counting liquidity outside the recipes' committed funding sources. Pull request #337
  made Ethereum offers count idle cash plus what the mint recipe's sources can withdraw
  (`internal/merklerecipe.FundingCapacity`). The ledger below uses the same function on
  the fund recipe for `E`.
- NAV coverage of Base positions and USDC in transit. That is `merkle-adapter-nav` work
  and gates root acceptance, not the solver.
- Alert rules. This work adds the logs and gauges that alerts need. Rules follow later
  and stay prod mainnet only.
- Any chain other than Base, and the Safe-based flow in the same adapters PR.

## Anti-goals

- A journal or state directory. The solver refuses `stateDir` today and that stays.
- A second solver type or a second process for Base.
- A direct `MerkleAccount.manage` send path. Everything the account does is
  `RecipeExecutor.execute` through the existing keeper. The one other transaction is the
  relay on Base, which is permissionless and moves no account funds.
- Account actions sent on Base. The relay is the only Base transaction.
- Per-chain cash caps in config.

## Constraints

- Standard CCTP transfers take about 15 to 20 minutes and are not delivered by Circle.
  Someone must call `receiveMessage` on Base with Circle's attestation.
- A portal deposit lands on Base about 3 minutes after the Ethereum transaction. It can
  revert on Base while the Ethereum transaction succeeds, and it cannot be retried.
- The 3F mint window is 2 hours from acceptance today (confirmed 2026-11-30). It
  starts at acceptance, includes their authorization transaction's confirmation time,
  and is returned by the API per offer as `mintDeadline`. Nothing here hardcodes the
  length; the bridge cutoff compares against the deadline itself.
- In CCTP v2 the message nonce is assigned by Circle. It is not in the Ethereum burn log.
- The recipes and leaves are authored in the curator frontend and may change shape. The
  solver must read what it needs from the committed recipe, not assume a layout.
- adapters PR #56 pins mainnet addresses only. There is no testnet deployment.

## Approaches

**Where Base lives in the solver.** Three options: a `base` block on the existing
solver, a second solver type in the same process, or a second process with a cash cap
per chain. Chosen: the `base` block. One solver per account on both chains was a
requirement, and one solver can keep one reservation ledger. The other two need either
shared state between solver instances or idle money behind a cap.

**How the bridge is sent.** A recipe on its own RecipeExecutor, or a direct `manage`
call with the leaf roles on the solver's key. Chosen: the recipe, which is what the
frontend authors ("Fund 3F on Base"). The solver has no `manage` path and should not
grow one.

**Who delivers the USDC on Base.** Three options: the solver sends `receiveMessage` on
Base with its own Base gas, the solver sends it from Ethereum as an OptimismPortal
deposit, or Circle's Forwarding Service delivers for a fee. Chosen (2026-11-30, by the
product owner, replacing the portal deposit chosen first): the solver sends it on Base.
`receiveMessage` accepts any caller, so the process signer sends it there directly. It
costs Base gas instead of Ethereum gas and lands in seconds instead of about 3 minutes
after the deposit. The price is ETH on Base for the signer and a second transaction
manager, one per configured chain, with the signer's own nonce sequence there. The
Forwarding Service would change the pinned burn leaf.

**How state survives a restart.** Rebuild it every tick from the 3F API, both chains
and Circle, or write a journal. Chosen: rebuild. A journal can disagree with the chain,
and the solver already rebuilds everything else this way.

## Design

### Offer logic changes, both chains

Base reuses the solver's offer logic, so these fixes land there first and apply to
Ethereum too. They change a solver that is live on mainnet and ship as their own pull
request before any Base code. `THREEF-MERKLE.md` is updated in that pull request; its
text on the five-minute expiration and immutable requests no longer holds.

The reference is the non-Merkle solver (`internal/solvers/bridgefacilitator`), which
already has all three.

**Expiration.** Today every offer expires 5 minutes after creation, hardcoded. The
non-Merkle solver had a fixed 30 minutes and moved to the auction's `solve_start_time`
plus a buffer in commit `1b7c2a56`. Do the same: a new `offerExpiryBuffer` config field
(default 2 hours of solve slack, as the non-Merkle solver; 3F confirmed the mint window is separate)
added to `solve_start_time`, or to now when that is missing or past. Both solvers use
the same function. On chain the expiration does not gate a push mint: `Request.mint`
reads only the authorized amounts, and only `Request.consume` checks
`offer.expiration` (verified source of the mainnet Request implementation
`0xbb3AD41bD3E7Aa9fbc11Fe9F782724D2D4523B43`). 3F enforces the lease off chain.

**Price.** One shared function in `internal/threef` prices an offer for both solvers, so
the two cannot drift. It is the non-Merkle `offerReturn`, with the policy's precision as
a parameter (1e6 for the adapter, 1e8 for the Merkle policy):

1. Start at the policy floor plus the partial-fill margin: `ceil(principal * floor /
   precision) + max(2, ceil(principal / 1e6))`. An offer priced exactly at the floor
   reverts when 3F consumes part of it, because the pro-rated return rounds down while
   the policy check rounds up (commit `a99d0f2c`, with the mainnet transaction).
2. With no floor, use the auction maximum. Today the Merkle solver uses the auction
   minimum here; this changes to match.
3. If floor plus margin is above the auction maximum but the maximum still clears the
   floor, use the maximum. Today the Merkle solver skips the auction.
4. Raise to the auction minimum if below it, then validate against floor and both
   auction bounds.

Each solver keeps reading the auction rate its own way. The Merkle solver's exact
decimal read of `maxRate` and `rateBasisSeconds` stays; only the pricing on top of the
bounds is shared.

**Growing an open offer.** A long-lived offer must follow capacity, so the solver
re-posts an unaccepted (`SUBMITTED`) offer with its own nonce when:

- a larger principal fits: `min(capacity + held principal, max principal, requested)`
  is above the held principal, or
- its price fails the current floor or auction bounds, or sits above the current
  target.

3F treats a POST with the same auction, maker and nonce as an update. An accepted offer
is never touched. Since SYM-1022 an offer that holds more than the market can give it is
re-posted smaller the same way (`THREEF-MERKLE.md`). This covers every
`SUBMITTED` offer the solver may cancel today (its own, and ones made in the curator UI
on eligible requests), because after a restart the solver cannot tell them apart.

A re-post replaces the retained intent's terms only after the API confirms it. While
its outcome is unknown the larger principal stays reserved and the same re-post is
retried, as an unknown create is today.

**Cancelling.** An unaccepted offer above the cash or budget that is there is re-posted
smaller, and cancelled only if nothing is left for it. A price that no longer fits is
fixed by a re-post, and cancelled only if no valid price exists. A cancelled offer
never blocks a new bid on its auction, whoever cancelled it, so nothing about it has
to survive a restart. A manual cancel in the curator UI is therefore bid on again.

**Order within a pass.** Cancels and smaller re-posts, retries of unknown posts, larger
re-posts, then new offers, across every chain's book. A failed cancel or smaller re-post
ends the pass; a pass that changed an offer is followed at once by another, which reads
everything again.

### On-chain setup the solver expects

On Ethereum, for the one MerkleAccount:

| Executor | Recipe | Keeper inputs |
| --- | --- | --- |
| existing `executor` | guarded Ethereum mint | unchanged |
| `chains[].fundExecutor` | Fund 3F on Base: optional venue withdrawals, approve, CCTP burn to the manager, approval reset | 0: amount |
| `chains[].mintExecutor` | Mint 3F on Base: one portal deposit to the manager | 0: request, 1: maximum principal, 2: minimum yield |

On each chain: the AccessManager (`chains[].manager`) and the `ThreeFPolicy` (`chains[].policy`) with
`account()` and `owner()` equal to the manager.

The Base mint is one transaction: `manager.multicall` of `policy.consume`, USDC
`approve`, `request.mint` and `approve(0)`. The solver reads the live
`mintAuthorization(manager)` before dispatch. The Ethereum recipe caps the principal
and binds the same request, principal and yield to the Base calls. If the authorized
amount changes before Base execution, 3F's mint bounds still apply. A reversion rolls
back the budget charge and approvals. A revoked authorization can be a successful
3F no-op, so a Base receipt alone does not establish that shares were minted.

### Configuration

Other chains are a list keyed by chain ID, so a second chain is another entry and no
code. Nothing in the config or the code names Base.

```yaml
solvers:
  - name: threef-merkle
    config:
      # existing fields unchanged
      offerExpiryBuffer: 2h     # solve start plus this, all chains
      attestationUrl: https://iris-api.circle.com   # required with chains
      chains:
        - chainId: 8453
          rpcUrl: ${BASE_RPC_URL}
          manager: "0x..."        # AccessManager on that chain, the 3F maker there
          policy: "0x..."         # ThreeFPolicy on that chain
          fundExecutor: "0x..."   # Ethereum RecipeExecutor, fund recipe for that chain
          mintExecutor: "0x..."   # Ethereum RecipeExecutor, mint recipe for that chain
          apiKeyEnv: THREEF_BASE_API_KEY   # 3F issues one key per network
          maxFeeGwei: 0.5         # fee cap for the relay the signer sends on that chain
          # optional: confirmations (1), bridgeCutoff (30m), burnScanWindow (168h),
          # depositScanWindow (3h)
```

- A chain must be an OP Stack chain with Circle CCTP v2. The mechanism is the portal
  alias, portal deposits and CCTP; a chain without them needs different contracts and
  recipes, not just a config entry.
- The 3F route for a chain is `{url}/v2/chains/{chainId}`. The broker is the same as on
  Ethereum; each chain has its own API key.
- The chain RPC is used for reads only.
- Circle identifies chains by its own domain numbers, not chain IDs (Ethereum 0, Base
  6). They are not configured: the destination domain is read from the fund recipe's
  burn leaf and checked against `localDomain()` on that chain's MessageTransmitter, and
  the source domain from Ethereum's. The portal, TokenMessenger and USDC addresses come
  from the committed leaves.
- `attestationUrl` is the Circle attestation API, one service for all chains. In code
  and docs use that name. "IRIS" already means something else in this repository.
- Every recipe has its own executor across the whole solver, and a chain ID appears
  once.
- The optional fields are defaults of config fields, per the repository rule that
  limits and intervals are not hardcoded.

### Where the code lives

Everything is inside `internal/solvers/merkle/threef`. The generic framework does not
learn about Base: the solver dials the Base RPC from its own config. Account actions go
through the existing Ethereum transaction manager; the relay goes through a transaction
manager the solver builds for that chain.

New contract calls use vendored ABIs and generated v2 bindings (TokenMessengerV2,
MessageTransmitterV2, OptimismPortal, AccessManager, and the policy's push-mint
functions through `make refresh-merkle-abi`). The Circle attestation API gets a
generated client from a vendored spec with an entry in `hack/schema-sources.json`, or a
`mode: manual` entry if Circle publishes no spec for it.

### Keeper wiring

The existing keeper hosts all three executors as three strategies sharing the one
sender; the SDK supports this as long as the names are unique, the executors differ
and all share the planner's caller. What changes:

- The recipe cache holds 3 recipes instead of 1.
- The existing mint provider cannot serve the new recipes: it looks for an account
  capability leaf and an inner `consume` call, and the Base mint recipe has neither.
  Fund and Base mint get their own providers that supply literal inputs only.
- The lease check wrapped around planning today applies to the Ethereum mint only.
- Strategies are tried in configured order and one transaction is sent at a time, so
  the order is Ethereum mint, Base mint, fund.
- A transaction that reverts on Ethereum puts its strategies on a backoff in the SDK
  (merkle-executor #81): the interval or one minute, doubling up to an hour. The revert
  is logged as an error. Providers should still only return work the SDK simulation
  accepts, since each revert costs gas.

### Startup checks

Fail startup, before any API mutation, unless all of these hold:

- The Base RPC reports `chainId`.
- `fundExecutor` and `mintExecutor` have the same `account()` as `executor`.
- The alias of that account (address plus `0x1111000000000000000000000000000000001111`,
  modulo 2^160) has the manager's admin role with zero delay, and has no code on Base.
- `policy.account()` on Base equals `manager`.
- The fund recipe's burn leaf pins destination domain 6, `manager` as recipient and a
  zero destination caller, so anyone may deliver the message.
- The mint recipe's deposit leaf pins `manager` as the portal target and `policy` in the
  batch.
- The Base 3F API reports `manager` as the default maker with submissions enabled, the
  same checks the Ethereum side runs for the account.

### One cash ledger

Budget is per chain: each policy has its own `remainingAssets` and `minYieldPerRequest`.
Cash is shared. Only the Base funding asset (USDC) is affected; other Ethereum funding
assets work as today.

Read at one pinned block per chain:

- `E`: what Ethereum can put towards USDC offers: the account's idle USDC plus what the
  recipe's committed funding sources can withdraw, from `merklerecipe.FundingCapacity`.
  Ethereum offers use the mint recipe's capacity and chain offers the fund recipe's; the
  two can differ when the recipes list different sources.
- `M`: the manager's USDC on Base.
- `T`: USDC in transit to Base (below).
- `ethCommitted`, `baseCommitted`: reservations from each chain's offers, using today's
  rule (unaccepted offers reserve their full principal, accepted mint windows reserve
  their pending principal, uncertain submissions stay reserved).

Then:

- `baseShortfall = max(0, baseCommitted - M - T)`. This much Ethereum cash is already
  owed to Base.
- Cash for a new Ethereum offer: `E - ethCommitted - baseShortfall`.
- Cash for a new Base offer: `M + T + E - ethCommitted - baseCommitted`.

A Base offer is then capped the way an Ethereum offer is: by that cash, by the Base
policy budget minus Base reservations for the pair, by the auction's requested amount,
and by the mint recipe's per-mint cap minus the principal already open on the same
request. 3F can merge several accepted offers on one request into one authorization, and
one recipe call must be able to mint the total. Before funding, the solver reloads the
committed mint cap and skips authorizations above it.

Each chain uses one policy, which may have several collateral budgets for the same
funding token. The solver simulates a charge from the manager and confirms the selected
pair's budget falls by one unit. Ethereum and Base build the same policy calls and
verify the debit with the same check. Ethereum calls through its Merkle recipe
capability. The remote RPC uses an `eth_call` code override to run the Base check as
the manager with the chain's Multicall3 code.

**Ranking across chains (SYM-1022).** Cash goes to the auction that solves first, on
either chain; `THREEF-MERKLE.md` has the rule. Ethereum's offers and Base's are sized in
one plan. The plan asks the two cash formulas again as it reserves, with `ethCommitted`
and `baseCommitted` as the plan stands. USDC already on Base or in transit therefore only
ever serves Base auctions, and a Base offer gives cash to an Ethereum auction only beyond
`M + T`, the part of its cash that comes from Ethereum.

**When a Base-side input cannot be read.** The Ethereum cash formula now depends on the
Base RPC, the Base 3F API and the Circle attestation API. If any of them fails in a
tick, the ledger for USDC is unknown for that tick and the solver fails closed:

- No new USDC offers on either chain, and no bridge.
- Existing offers are left alone. Nothing is cancelled on an unknown ledger.
- Mints still run. An Ethereum mint needs no Base read, and a Base mint only needs the
  Base RPC.
- Ethereum auctions funded by other assets are unaffected.

A Circle error is never read as "not found": a delivered burn treated as in transit
would be counted in both `M` and `T`. Once a burn's nonce has been learned, Circle is not
asked again for it, so a Circle outage only blocks the ledger while a burn's nonce is
still unknown.

**When accepted wins exceed the cash.** The ledger prevents this at bid time, but idle
cash can drop afterwards. Accepted wins come before unaccepted offers, and the bridge
never takes cash owed to an accepted Ethereum mint (see Bridging). Unaccepted offers are
cancelled by today's rule, applied per chain with that chain's cash formula. In a
shortfall both chains may cancel; that is acceptable.

Eligibility on Base is an `eth_call` of `policy.consume(request, 1, yield)` from the
manager at the pinned Base block. Success means the policy knows the request and the
pair has budget. The Ethereum check through the account capability does not apply: the
manager is not a MerkleAccount.

### Bridging

Run every tick, after reading the Base offer inventory:

1. `need` is the sum of live `mintAuthorization(manager).principal` over requests that
   have a Base offer in `AWAITING_MINT`. Read the authorization from the chain, not from
   offer rows.
2. `gap = need - M - T`.
3. If `gap > 0`, the fund provider prepares one execution with amount
   `min(gap, recipe maximum, E - ethAccepted)`, where `ethAccepted` is the pending
   principal of Ethereum offers in `AWAITING_MINT`. The keeper simulates and sends it
   like any recipe. If the result is zero or less, log the shortfall and send nothing.

Because `T` counts every burn that has not been delivered, a second tick or a restarted
process sees the first bridge and computes a zero gap. There is no per-win record.

By default, skip starting a bridge with less than 30 minutes remaining before
`mintDeadline` and log a missed window. Standard CCTP attestation typically takes
15 to 20 minutes, followed by the relay and the Portal mint. The cutoff reduces
the risk of moving USDC to Base after the mint window closes.

### USDC in transit

`T` and the relay come from one reconciliation, rebuilt from the chain on startup and
kept current in memory:

1. Scan the Ethereum TokenMessenger's `DepositForBurn` logs with the account as depositor
   (indexed), keeping those with destination domain 6 and the manager as recipient. On
   startup scan the last 7 days; afterwards follow new blocks.
2. For each burn, ask the Circle attestation API for the message by burn transaction
   hash (`GET /v2/messages/0?transactionHash=`).
   - Not found or not `complete`: the burn is in transit. Count its amount from the log.
   - `complete`: the response carries the message, the attestation and the nonce. Read
     `usedNonces(nonce)` on Base's MessageTransmitter at the same pinned Base block as
     `M`.
     - Used: delivered. Drop it. Its amount is already in `M`.
     - Unused: still in transit. Relay it (below).
3. A relay that reverts on Base because another relayer got there first is success.
   Decide by re-reading `usedNonces`, not by the receipt.

Reading `M` and `usedNonces` at the same Base block is what prevents counting an amount
twice or not at all.

**The relay** is a Base transaction from the process signer to Base's
MessageTransmitter: `receiveMessage(message, attestation)`, which accepts any caller
because the burn set no destination caller. It goes through a transaction manager the
solver builds for that chain (`internal/txmanager` over the chain's RPC, the process
signer, the chain's `maxFeeGwei` and `confirmations`), so the signer's Base nonces are
independent of its Ethereum ones. The gas limit is estimated, not configured.

The relayer batches ready burns into one Multicall3 call and keeps every nonce in
flight until the batch finishes. A lone burn goes straight to the transmitter. Every
call in a batch is required. If the batch reverts or is rejected before broadcast,
the relayer splits it so the other messages can still land. A failed delivery checks
`usedNonces` before retrying on a later pass.

The signer needs ETH on Base. Without it no bridge completes, so the balance is checked
at startup and exported as a gauge.

### Minting on Base

The Base mint provider prepares an execution for a request when all of these hold:

- A Base offer for it is in `AWAITING_MINT` and its `mintDeadline` has not passed. There
  is no safety margin: a mint is always attempted while the window is open. One sent in
  the last few minutes can land after the deadline and revert on Base, which costs
  Ethereum gas only.
- `mintAuthorization(manager)` on Base is non-zero, with principal within the recipe cap.
- `M`, minus the principal of other mint deposits still unlanded, covers the principal.
  When several requests wait and `M` covers only some, the earliest `mintDeadline` goes
  first and the rest wait for the bridge.
- No earlier mint deposit for this request is still unlanded (below).
- A simulation of the exact batch on Base, sent from the alias to the manager at the
  pinned block, succeeds. This is one `eth_call`; the manager checks the caller's role.

Each request is minted by its own Base transaction. The keeper can submit several
of those portal deposits in one Ethereum transaction using the existing mint recipe.
The solver simulates their calls in order against the same Base state and uses the
remaining Base cash as it selects requests. Each deposit carries the request, the
authorized principal as the maximum, and the authorized yield as the minimum. The
policy re-reads the authorization on Base and charges the live values.

The existing keeper sends it. The SDK's full simulation on Ethereum only proves the
portal accepts the deposit, which is why the Base simulation above is required.

**Unlanded deposits.** Scan the portal's `TransactionDeposited` logs from the alias to
the manager over the last 3 hours of Ethereum blocks. For each, derive the Base
transaction hash from the log (the OP Stack deposit source hash and deposit transaction
encoding) and read its Base receipt. A deposit with no receipt is in flight: prepare no
mint until it lands. This scan is what makes a restart between the Ethereum send and
the Base landing safe.

**Outcome.** After the Ethereum transaction confirms, the mint task follows the Base
receipt:

- Success with the request's PT `Deposit` event from the manager: done.
- Reverted on Base: nothing changed on Base. Log the revert reason. The next tick
  re-evaluates from scratch and may send again if the authorization is still live.

The task lives in memory only. After a restart the unlanded-deposit scan covers the same
ground, and the authorization on Base going to zero is the durable sign that a mint
happened.

### Order within a tick

1. Poll the keeper for work in flight (unchanged).
2. Reconcile transit. This is reads only, so it runs even while an Ethereum transaction
   is pending.
3. Start relays: they go out on Base and do not wait for the Ethereum sender.
4. Send on Ethereum in this order: Ethereum mints, Base mints, then the fund recipe.
   Mints go first because they have deadlines.
5. If the Ethereum sender is idle, read Ethereum's and Base's markets and size their
   offers in one plan against the one ledger.

The existing rule stays: no new offers while a signed Ethereum transaction is pending.

### Simulate mode

`mode: simulate` sends nothing and posts no offers, as today. It still
runs every read, the ledger, the transit reconciliation and both simulations, and logs
what it would have sent.

### Observability

- Traces, each with a chain ID attribute: `threef-merkle.chain.offers.tick`, `threef-merkle.chain.mint.tick`,
  `threef-merkle.chain.bridge.tick`. The first covers reading that chain's markets; the plan
  for every chain runs under `threef-merkle.offers.tick`.
- Decline reasons name the failed check, as the Ethereum side does.
- Gauges: USDC in transit, age of the oldest undelivered burn, the signer's ETH on each
  configured chain.
- Error logs for: a Base mint that reverted, a relay that failed with the nonce still
  unused, a burn undelivered after 30 minutes, a Base offer in `AWAITING_MINT` 90 minutes
  after acceptance, a missed mint window, a bridge that could not be sourced.

## Tests

In-package unit tests with fakes, following the existing layout:

- Shared pricing: the non-Merkle math tests run against the shared function at both
  precisions, including a partial consumption that fails at the exact floor and passes
  with the margin.
- Offer updates: an open offer grows when cash frees up, is re-priced when the floor
  moves, is shrunk when it holds more than fits, and an accepted one is left alone. A re-post with an unknown
  outcome keeps the larger reservation. An auction with a cancelled offer is bid on
  again.
- Expiration from `solve_start_time`, missing and past.
- Ledger: table tests for the two cash formulas, including offers on both chains
  competing for the same USDC. The plan is run on random books of one chain or two
  sharing the ledger and checked against its rules.
- Transit: a burn pending, attested but not relayed, relay in flight, relayed by
  someone else, and delivered. Assert `T` and the relays sent.
- Restart: build a fresh solver against chain and API state with a burn in transit, with
  an attested burn, and with a mint deposit unlanded. Assert no bridge and no mint is
  sent.
- Deposit hash derivation against a real mainnet deposit.
- Attestation client and the Base 3F route with `httptest`.
- Recipe readers against fixtures built from adapters PR #56 and the frontend templates.
- A solver without a `base` block behaves as before (existing tests stay green).

## Left to the builder

- How the offer workflow is parameterised per chain, and file layout inside
  `internal/solvers/merkle/threef`.
- Whether the three executors are three strategies on one keeper or separate keepers
  sharing the sender.
- Log scan chunk sizes and the exact margins, within the values given here.
- The reader that pulls addresses and input indexes out of the fund and mint recipes.

- How many times a reverted Base mint is retried for one request before it is only
  logged.

## Fixtures and order of work

Assume nothing is deployed on mainnet yet. Build against fixtures first:

- Leaves and the mint recipe: `script/base-chain/BaseAliasPayloads.sol` and the output of
  `BuildBaseAliasLeaves` and `BuildBaseAliasMintRecipe` in adapters PR #56.
- The recipes as the curator will commit them: curator-frontend PR #781,
  `src/shared/lib/merkle/operations/authoring/catalog/types/three-f-base.ts` and
  `.../recipes/templates/three-f-base.ts` with its test. There is no local checkout;
  read it with `gh pr diff 781 -R symbioticfi/curator-frontend`.

The offer logic changes ship first, as their own pull request. For the Base work, the
recipes are run through the real planner without a fork: copy the `newRecipeHost`
harness from `internal/solvers/merkle/generic_recipe_test.go` (httptest JSON-RPC and
curator stubs) into the package, with a fixture holding the recipe, its hash and the
`mintThreeF` leaf from `BuildBaseAliasMintRecipe` and `BuildBaseAliasLeaves`.

Base offers get the same authorization recheck before each API mutation as Ethereum
offers do, against both new executors.

## To verify before building on it

- A POST with an existing nonce updates an unsigned API-key PUSH offer. 3F confirmed
  this for signed offers.
- Whether 3F's backend cuts an accepted offer's mint lease short when the offer's
  expiration passes. The contract does not check it, and the 4 hour default covers the
  lease either way unless a solve runs more than 2 hours past its start.
- 3F pro-rates a partially accepted PUSH offer's return with floor division, as it does
  for signed offers.

- Run both new recipes through the SDK planner. From reading the SDK, nothing rejects
  the Base mint recipe (no capability-guard check, masked nested bindings are allowed),
  and nothing rejects the fund recipe's step kinds, but neither has been run and the
  fund recipe's compiled steps have not been seen.
- The four cross-chain reads work on the chosen Base RPC: `eth_call` from the alias and
  from the manager, `usedNonces`, and log ranges on Ethereum for a 7 day scan.
- The live `/v2/chains/8453` API matches the vendored spec for identity, offers and
  auctions.
- Verified against live responses: the attestation API returns `messages[]` with
  `message`, `attestation`, `eventNonce` and `status`, and 404 when it does not know the
  transaction. The nonce is bytes 12 to 44 of the message. A standard transfer has
  `expirationBlock` 0, so its attestation does not expire.
- Ethereum gas for a portal deposit with a 1,000,000 L2 gas limit fits `txManager.maxGas`.
- `internal/txmanager` runs against an OP Stack RPC as it does against Ethereum (fee
  history, replacement, the L1 data fee on top of the fee cap).
- How much ETH the signer should hold on Base, and who tops it up.

## TODO

Done (built and unit-tested, none of it wired into the running solver yet):

- [x] Offer logic changes, with `THREEF-MERKLE.md`: vault-solver pull request #337. This
      branch is stacked on it.
- [x] Per-chain config list and `attestationUrl` (`chains_config.go`).
- [x] Per-chain 3F API route (`api.go`, `apiConfig.ChainID`).
- [x] Portal alias and deposit hash, checked against a real mainnet deposit
      (`opstack.go`).
- [x] Cash ledger for several chains (`chains_ledger.go`).
- [x] Vendored ABIs and bindings (portal, CCTP TokenMessenger and MessageTransmitter,
      AccessManager, policy push-mint) and the generated Circle attestation client
      (`api/circleattestation`, spec `openapi/circle-attestation.openapi.yaml`).
- [x] Circle client wrapper (`circle.go`), CCTP message parsing and in-transit
      reconciliation (`transit.go`), checked against real Circle messages.
- [x] Burn and portal-deposit log scans and the unlanded check (`chains_scan.go`).
- [x] Relayer: one `receiveMessage` per deliverable burn on the destination chain,
      none repeated while in flight (`relay.go`).
- [x] Calldata binding helper (`chains_recipe.go`) and the planner test for the mint
      recipe with a forge-generated fixture (`chains_recipe_test.go`).

- [x] Chain runtime (`chains_runtime.go`): the startup checks against the chain (manager
      control, CCTP domain, the chain's MessageTransmitter found through Ethereum's
      `remoteTokenMessengers`), the per-pass read of the manager's balance and the burns
      in transit at one block, relays started from it. Burns in the last 64 Ethereum
      blocks are re-read every pass so a reorganised burn stops counting.
- [x] Offers across chains (`chains_offers.go`): the offer workflow takes its own
      eligibility check and a cash figure, `sharedCash` builds both chains' figures from
      the one ledger, a token one of whose chains cannot be read is left untouched on
      every chain, and a pass ends at its first mutation.

- [x] Factory wiring (`solver.go`, `openChain`): the startup checks for each configured
      chain, its transaction manager started by `Run`, its offer side, and its mint and
      fund strategies on the one keeper (mints before bridges; the lease re-check
      applies to the Ethereum mint only).
- [x] Fund provider and chain mint provider (`chains_providers.go`): the bridge amount
      from the ledger, never cash an accepted Ethereum mint needs, no bridge inside the
      cutoff; a mint only when the manager holds the principal, no earlier deposit is
      unlanded, and the call succeeds on the chain as the alias.

Left:

- [ ] Run it end to end: nothing here has met a deployed manager, policy or recipe.
- [ ] Pick up the SDK retry after a revert (merkle-executor #81, vault-solver #352).
- [x] The relay sender's transaction metrics, labelled `chain_id`, including the signer's
      balance on that chain (`solver_bot_txmanager_account_balance_wei`).
- [ ] Gauges: USDC in transit, age of the oldest undelivered burn. Traces and logs are in.
- [ ] Deploy chart: chain RPC, chain API key, egress to the chain RPC and Circle.
- [ ] Verify the remaining items against mainnet in simulate mode once deployed.

## External dependencies

- adapters PR #56 merged and deployed: the manager, the Base policy, the leaves in the
  account's root.
- curator-frontend PR #781 merged: the fund and mint recipes committed on their
  executors, with the solver's caller set on both.
- On Base, our facilitator generates the network's own API key (3F issues one per
  network), enrolls the manager and selects it as the default offer address.
- NAV covers Base positions and USDC in transit, which gates root acceptance.
