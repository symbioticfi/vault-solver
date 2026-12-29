package rfq

import (
	"bytes"
	"context"
	"math/big"
	"strings"
	"testing"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	morphoblue "github.com/symbioticfi/vault-solver/api/bindings/oev/morpho"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector/connectortest"
	"github.com/symbioticfi/vault-solver/internal/signer"
	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler/fillertest"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/morpho"
)

// loanChain adds the sale's two reads, and the borrower's call, to the connector's chain.
type loanChain struct {
	*connectortest.Chain

	simulated ethereum.CallMsg
	revert    error
}

func (c *loanChain) CallContract(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
	market := morphoblue.NewMorpho()
	switch {
	case block != nil && msg.From == vlt:
		c.simulated = msg
		return nil, c.revert
	case block != nil:
		return c.Chain.CallContract(ctx, msg, block)
	case string(msg.Data[:4]) == string(market.PackIdToMarketParams([32]byte{})[:4]):
		return market.GetABI().Methods["idToMarketParams"].Outputs.Pack(tOut, tIn, vlt, vlt, new(big.Int))
	default:
		return common.LeftPadBytes([]byte{0x53}, 32), nil
	}
}

func TestLoanSaleHoldsWhatItSigned(t *testing.T) {
	s, backend, capacity := awardSolver(t, &fillertest.Sender{})
	chain := &loanChain{Chain: s.Workflow.Chain.(*connectortest.Chain)}
	chain.Header.Time = uint64(time.Now().Unix()) // a sale's deadline is counted from the block
	s.Workflow.Chain = chain
	local, err := signer.NewFromHexKey(strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	s.Loans = morpho.New(chain, local, common.HexToAddress("0x30"))
	request := morpho.Request{Borrower: vlt, TokenIn: tIn, TokenOut: tOut, AmountIn: big.NewInt(123), MinAmountOut: big.NewInt(450)}

	sale, err := s.SellForLoan(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(chain.simulated.Data, sale.SwapData) {
		t.Fatalf("simulated call = %+v", chain.simulated)
	}
	if n := bytes.Count(sale.SwapData, morpho.BundlesAddress[:]); n != 2 { // the holder of the collateral, and the connector's recipient
		t.Fatalf("the sale names the bundles %d times", n)
	}
	// All that the sale pays, not the quoted 450 that was held while it was built; and through a poll without it.
	s.Spends.PruneQueued(nil)
	if held := s.Reservations(nil)[capacity]; held == nil || held.Cmp(sale.AmountOut) != 0 || held.Int64() != 456 {
		t.Fatalf("held %v for a sale of %s", held, sale.AmountOut)
	}

	second, err := s.SellForLoan(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if held := s.Reservations(nil)[capacity]; held == nil || held.Int64() != 912 {
		t.Fatalf("two live sales hold %v", held)
	}

	chain.revert = errors.New("execution reverted")
	if _, err := s.SellForLoan(t.Context(), request); !errors.Is(err, morpho.ErrDeclined) {
		t.Fatalf("reverted simulation error = %v", err)
	}
	if held := s.Reservations(nil)[capacity]; held == nil || held.Int64() != 912 {
		t.Fatalf("a failed attempt left %v of the holds of the sales signed before it", held)
	}
	backend.rows = nil
	chain.Header.Time = uint64(max(sale.Deadline.Unix(), second.Deadline.Unix()))
	if _, err := s.pollAwards(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if s.Spends.Queued(sale.HoldID()) || s.Spends.Queued(second.HoldID()) {
		t.Fatal("hold outlived the sale")
	}
}
