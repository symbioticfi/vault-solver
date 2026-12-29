// Package morpho signs sales that repay a borrower's Morpho loan with its collateral. The borrower sends the sale inside
// one call of Morpho's leverage bundles, which free the collateral, take the proceeds and repay the loan.
package morpho

import (
	"context"
	"crypto/rand"
	"math/big"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/morpho/bundles"
	"github.com/symbioticfi/vault-solver/api/bindings/oev/morpho"
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/api/bindings/zeroex/allowanceholder"
	"github.com/symbioticfi/vault-solver/internal/signer"
)

const (
	// ChainID is the only chain with loan sales: the addresses below are its immutable third-party deployments.
	ChainID = 1
	// SaleTTL bounds how long a signed sale can be sent, and so how long it holds vault liquidity.
	SaleTTL = 60 * time.Second
)

var (
	// BundlesAddress runs the sale. The vaults pay it directly, so all that the sale brings goes to the loan and its borrower.
	BundlesAddress  = common.HexToAddress("0x6E9Ad40D9340B6115354b219eB77e438B9F48D60")
	allowanceHolder = common.HexToAddress("0x0000000000001fF3684f28c67538d4D072C22734")
	morphoBlue      = common.HexToAddress("0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb")

	bundlesBinding  = bundles.NewZeroExLeverageBundlesV1()
	executorBinding = executor.NewExecutor()
	holderBinding   = allowanceholder.NewAllowanceHolder()
	morphoBinding   = morpho.NewMorpho()
)

// ErrDeclined marks a sale that cannot be signed as requested, unlike a failed dependency.
var ErrDeclined = errors.New("sale declined")

// Request asks for a sale of a borrower's collateral.
type Request struct {
	QuoteID  string
	Borrower common.Address
	MarketID common.Hash
	TokenIn  common.Address
	TokenOut common.Address
	AmountIn *big.Int
	// MinAmountOut is what the borrower was quoted.
	MinAmountOut *big.Int
	// Repay is the debt to repay when the position stays open; nil closes it.
	Repay *big.Int
}

// HoldID names the liquidity held for one sale. A borrower's earlier sales can still be sent, so each keeps its own hold.
func (s *Sale) HoldID() string {
	return "loan:" + common.BigToHash(s.Order.Request.Nonce).Hex()
}

// Seller signs sales as the solver's own orders. A nil Seller declines them: loans are off.
type Seller struct {
	chain   ethereum.ContractCaller
	signer  signer.Signer
	reactor common.Address
}

// New returns a Seller for a caller EOA of the Executor.
func New(chain ethereum.ContractCaller, signer signer.Signer, reactor common.Address) *Seller {
	return &Seller{chain: chain, signer: signer, reactor: reactor}
}

// Sale is one prepared sale. Sign sets the exported results.
type Sale struct {
	// Order is the solver's own order: it buys the collateral for the bundles' account. Planning reads it, Sign completes it.
	Order executor.IReactorOrder

	SwapData  []byte
	AmountOut *big.Int
	Deadline  time.Time

	seller *Seller
	req    Request
	market bundles.MarketParams
}

// Prepare reads what the sale needs from the chain and drafts its order for filler.
func (s *Seller) Prepare(ctx context.Context, req Request, filler common.Address, chainTime time.Time) (*Sale, error) {
	if s == nil {
		return nil, errors.Errorf("%w: loanBufferBps is not configured", ErrDeclined)
	}
	raw, err := s.chain.CallContract(ctx, ethereum.CallMsg{To: &morphoBlue, Data: morphoBinding.PackIdToMarketParams(req.MarketID)}, nil)
	if err != nil {
		return nil, errors.Errorf("read Morpho market %s: %w", req.MarketID.Hex(), err)
	}
	market, err := morphoBinding.UnpackIdToMarketParams(raw)
	if err != nil {
		return nil, errors.Errorf("read Morpho market %s: %w", req.MarketID.Hex(), err)
	}
	if market.CollateralToken != req.TokenIn || market.LoanToken != req.TokenOut {
		return nil, errors.Errorf("%w: market %s lends %s against %s, but the quote sells %s for %s", ErrDeclined, req.MarketID.Hex(),
			market.LoanToken.Hex(), market.CollateralToken.Hex(), req.TokenIn.Hex(), req.TokenOut.Hex())
	}
	var nonce [32]byte
	_, _ = rand.Read(nonce[:]) // never fails
	outputs := []executor.IReactorOutput{{Token: req.TokenOut, Amount: req.MinAmountOut, Recipient: BundlesAddress}}
	return &Sale{
		seller: s, req: req, market: bundles.MarketParams(market),
		Order: executor.IReactorOrder{
			Request: executor.IReactorRequest{
				TokenIn: req.TokenIn, AmountIn: req.AmountIn, Outputs: outputs,
				Deadline: big.NewInt(chainTime.Add(SaleTTL).Unix()), Nonce: new(big.Int).SetBytes(nonce[:]), Protocol: s.signer.Address(),
			},
			Swapper: s.signer.Address(), Filler: filler, Outputs: outputs,
		},
	}, nil
}

// Sign signs the sale for total, all it brings, and returns the borrower's call to simulate. encode builds the ordinary
// fill of the sale's order; validUntil is the deadline of the terms in that fill, if they have one.
func (s *Sale) Sign(total *big.Int, validUntil time.Time, encode func(executor.IReactorOrder, []byte) ([]byte, error)) (ethereum.CallMsg, error) {
	if total.Cmp(s.req.MinAmountOut) < 0 {
		return ethereum.CallMsg{}, errors.Errorf("%w: sale brings %s, below the quoted %s", ErrDeclined, total, s.req.MinAmountOut)
	}
	order, key := s.Order, s.seller.signer
	if !validUntil.IsZero() && validUntil.Unix() < order.Request.Deadline.Int64() {
		order.Request.Deadline = big.NewInt(validUntil.Unix())
	}
	// The payout does not pass the Reactor. The borrower's call checks it, so a price move within the quote's margin is fine.
	order.Outputs, order.Request.Outputs = nil, nil
	deadline := order.Request.Deadline

	var err error
	if order.SwapperSignature, err = key.SignHash(reactorDigest(s.seller.reactor, requestHash(order.Request))); err != nil {
		return ethereum.CallMsg{}, errors.Errorf("sign own request: %w", err)
	}
	protocolSignature, err := key.SignHash(reactorDigest(s.seller.reactor, reactorOrderHash(order)))
	if err != nil {
		return ethereum.CallMsg{}, errors.Errorf("sign own order: %w", err)
	}
	fill, err := encode(order, protocolSignature)
	if err != nil {
		return ethereum.CallMsg{}, err
	}
	// The bundles lend their collateral to the Executor for this one call. The first call takes it, so nobody can run the
	// fill without it, and the Reactor's nonce lets the fill run once. Its fill has the selector of the Executor's.
	calls := []executor.IExecutorCall{
		{Target: allowanceHolder, Value: new(big.Int), Data: holderBinding.PackTransferFrom(s.req.TokenIn, BundlesAddress, order.Swapper, s.req.AmountIn)},
		{Target: s.seller.reactor, Value: new(big.Int), Data: fill},
	}
	signature, err := key.SignHash(executeDigest(order.Filler, calls, deadline))
	if err != nil {
		return ethereum.CallMsg{}, errors.Errorf("sign loan sale: %w", err)
	}
	s.SwapData = holderBinding.PackExec(order.Filler, s.req.TokenIn, s.req.AmountIn, order.Filler,
		executorBinding.PackExecuteWithSignature(calls, deadline, signature))
	s.AmountOut, s.Deadline = total, time.Unix(deadline.Int64(), 0)

	data := bundlesBinding.PackZeroExLeverageBundlesV1Close(s.market, s.req.AmountIn, s.req.MinAmountOut, s.SwapData, deadline)
	if s.req.Repay != nil {
		data = bundlesBinding.PackZeroExLeverageBundlesV1Delever(s.market, s.req.AmountIn, s.req.Repay, s.SwapData, math.MaxBig256, deadline)
	}
	return ethereum.CallMsg{From: s.req.Borrower, To: &BundlesAddress, Data: data}, nil
}
