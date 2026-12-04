package threef

import (
	"encoding/json"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/vault-solver/internal/solver"
)

func (s *Solver) openBridgeReservations(path string, deps solver.Deps, account common.Address, planning *mintPlanning) error {
	if deps.RegisterMerkleSignedTxHook == nil {
		return errors.New("remote 3F send mode needs a Merkle signed transaction hook")
	}
	owner := bridgeBookOwner{SourceChain: deps.Chain.ChainID().String(), Account: account, Signer: deps.Signer.Address()}
	book, err := openBridgeBook(path, owner)
	if err != nil {
		return err
	}
	routes := make(map[bridgeRoute]bool, len(s.chains))
	planning.fundRoutes = make(map[common.Address]bridgeRoute, len(s.chains))
	for _, chain := range s.chains {
		route := chain.remote.bridgeRoute()
		routes[route] = true
		planning.fundRoutes[chain.fundExecutor] = route
	}
	for _, attempt := range book.snapshot() {
		for _, batch := range attempt.Batches {
			if !routes[batch.Route] {
				return errors.Join(errors.Errorf("bridge reservations have active funds for an unconfigured route on chain %d", batch.Route.Chain), book.Close())
			}
		}
	}
	for _, chain := range s.chains {
		chain.remote.bridgeBook = book
		chain.remote.sourceNonce = deps.Chain.NonceAt
	}
	s.bridges, planning.bridgeBook = book, book
	deps.RegisterMerkleSignedTxHook(book.signed)
	return nil
}

// Stage only the bridge executions in the final admitted envelope. Candidates
// omitted by the planner, simulation failures, and unsigned sends never touch disk.
func (p *mintPlanning) stageBridgePlan(plan keeper.ExecutionPlan) error {
	var batches []bridgeBatch
	for _, member := range plan.Members {
		route, funding := p.fundRoutes[member.Plan.Snapshot.Executor]
		if !funding {
			continue
		}
		batch, err := bridgePlanBatch(member, route)
		if err != nil {
			return err
		}
		batches = append(batches, batch)
	}
	if len(batches) == 0 {
		return nil
	}
	to, data, err := plan.Transaction()
	if err != nil {
		return err
	}
	p.bridgeBook.stage(to, data, batches)
	return nil
}

func bridgePlanBatch(member keeper.PlanMember, route bridgeRoute) (bridgeBatch, error) {
	outputs := member.Plan.Outputs
	if len(outputs) != 1 || len(outputs[0]) != 1 {
		return bridgeBatch{}, errors.New("3F funding plan must have one burn")
	}
	out := outputs[0][0]
	var allocations []bridgeAllocation
	if err := json.Unmarshal(out.Data, &allocations); err != nil {
		return bridgeBatch{}, errors.Errorf("decode planned 3F bridge allocations: %w", err)
	}
	total := new(big.Int)
	for _, entry := range allocations {
		if !entry.valid() {
			return bridgeBatch{}, errors.New("invalid planned 3F bridge allocation")
		}
		total.Add(total, entry.Amount)
	}
	if total.Sign() <= 0 || total.String() != out.Inputs[0] {
		return bridgeBatch{}, errors.New("3F bridge allocation total differs from the burn amount")
	}
	return bridgeBatch{Route: route, SourceBlock: member.Plan.Snapshot.BlockNumber.Uint64(), Allocations: allocations}, nil
}
