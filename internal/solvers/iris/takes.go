package iris

import (
	"context"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/iris/core"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

var irisBinding = core.NewIris()

// countTakes counts the quotes borrowers took with the account as solver since the last scan. The
// first scan only marks the head, so a restart never counts an older take. Only Run calls it.
// shortcut: it scans up to the head, so a reorg can count a take twice or miss one; scan behind a
// confirmation depth if the fill alert needs to be exact.
func (s *Solver) countTakes(ctx context.Context) (err error) {
	ctx, end := tracer.Start(ctx, "iris.takes")
	defer func() { end(err) }()

	head, err := s.chain.HeaderByNumber(ctx, nil)
	if err != nil {
		return errors.Errorf("read head: %w", err)
	}
	to := head.Number.Uint64()
	if s.takesFrom == 0 {
		s.takesFrom = to + 1
		return nil
	}
	if s.takesFrom > to {
		return nil
	}
	logs, err := s.chain.FilterLogs(ctx, ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(s.takesFrom),
		ToBlock:   head.Number,
		Addresses: []common.Address{s.cfg.Iris},
		Topics:    [][]common.Hash{{irisBinding.GetABI().Events[core.IrisTakeEventName].ID}},
	})
	if err != nil {
		return errors.Errorf("read Iris takes in blocks %d to %d: %w", s.takesFrom, to, err)
	}
	s.takesFrom = to + 1
	var decodeErr error
	for i := range logs {
		take, err := irisBinding.UnpackTakeEvent(&logs[i])
		if err != nil {
			if decodeErr == nil {
				decodeErr = errors.Errorf("decode Iris take in tx %s: %w", logs[i].TxHash.Hex(), err)
			}
			continue
		}
		if take.Quote.Solver != s.cfg.Account {
			continue
		}
		observability.Log(ctx).Info("iris quote taken", "tx", logs[i].TxHash.Hex(), "pod", take.Pod.Hex(),
			"borrower", take.Quote.Borrower.Hex(), "debtToken", take.Quote.DebtToken.Hex(),
			"debt", take.Quote.Debt.String(), "bond", take.Quote.Bond.String(), "fixedRate", take.Quote.FixedRate.String())
		s.metrics.take()
	}
	return decodeErr
}
