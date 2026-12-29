package rfq

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/morpho"
)

// loanSaleTimeout bounds planning, signed discounts and the simulations of one sale, within the server's write timeout.
const loanSaleTimeout = 10 * time.Second

// maxLiveSales lets a borrower take a new quote right after a failed sale, but not hold the vaults' liquidity many times over.
const maxLiveSales = 2

// liveSale is a sale that its borrower can still send, or one being signed.
type liveSale struct {
	borrower common.Address
	until    time.Time
}

type loanSaleRequest struct {
	QuoteID      string  `json:"quoteId" format:"uuid"`
	Borrower     string  `json:"borrower" pattern:"^0x[a-fA-F0-9]{40}$"`
	MarketID     string  `json:"marketId" pattern:"^0x[a-fA-F0-9]{64}$" doc:"Morpho market of the loan"`
	TokenIn      string  `json:"tokenIn" pattern:"^0x[a-fA-F0-9]{40}$"`
	TokenOut     string  `json:"tokenOut" pattern:"^0x[a-fA-F0-9]{40}$"`
	AmountIn     string  `json:"amountIn" pattern:"^[1-9][0-9]*$"`
	MinAmountOut string  `json:"minAmountOut" pattern:"^[1-9][0-9]*$" doc:"The quoted output"`
	Repay        *string `json:"repay,omitempty" pattern:"^[1-9][0-9]*$" doc:"Debt to repay when the position stays open; absent closes it"`
}

type loanSaleInput struct {
	Secret string          `header:"x-rfq-shared-secret" doc:"Backend shared secret"`
	Body   loanSaleRequest `contentType:"application/json"`
}

type loanSaleResponse struct {
	SwapData  string `json:"swapData" doc:"swapData of Morpho's leverage bundles"`
	AmountOut string `json:"amountOut" doc:"All that the sale brings"`
	Deadline  int64  `json:"deadline"`
}

type loanSaleOutput struct {
	Body loanSaleResponse
}

func (s *server) handleLoanSale(ctx context.Context, in *loanSaleInput) (_ *loanSaleOutput, err error) {
	observability.SetAttributes(ctx, observability.AttrQuoteID.String(in.Body.QuoteID))
	log := observability.Log(ctx).WithValues("quoteId", in.Body.QuoteID, "requestId", requestID(ctx))
	if !s.authorized(in.Secret) {
		log.V(1).Info("rejected /loan-sale: bad shared secret")
		return nil, huma.Error403Forbidden("forbidden")
	}
	request, err := in.Body.parse()
	if err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	if err := s.claimSale(request); err != nil {
		log.Info("loan sale declined", "borrower", in.Body.Borrower, "marketId", in.Body.MarketID, "reason", err.Error())
		return nil, huma.Error409Conflict(err.Error())
	}
	defer func() {
		if err != nil {
			s.releaseSale(request.QuoteID)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, loanSaleTimeout)
	defer cancel()
	sale, err := s.sell(ctx, request)
	if errors.Is(err, morpho.ErrDeclined) {
		observability.Decline(ctx, "no_loan_sale", err.Error())
		log.Info("loan sale declined", "borrower", in.Body.Borrower, "marketId", in.Body.MarketID, "reason", err.Error())
		return nil, huma.Error409Conflict(err.Error())
	}
	if err != nil {
		observability.ErrorUnlessCanceled(ctx, err, "loan sale failed", "quoteId", in.Body.QuoteID, "requestId", requestID(ctx))
		return nil, huma.Error502BadGateway("loan sale failed")
	}
	log.Info("loan sale signed", "borrower", in.Body.Borrower, "marketId", in.Body.MarketID,
		"amountIn", in.Body.AmountIn, "amountOut", sale.AmountOut.String(), "deadline", sale.Deadline.Unix())
	return &loanSaleOutput{Body: loanSaleResponse{
		SwapData: hexutil.Encode(sale.SwapData), AmountOut: sale.AmountOut.String(), Deadline: sale.Deadline.Unix(),
	}}, nil
}

// claimSale counts a sale before it is signed: one per quote and maxLiveSales per borrower.
func (s *server) claimSale(request morpho.Request) error {
	s.salesMu.Lock()
	defer s.salesMu.Unlock()
	now, live := s.quotes.now(), 0
	for id, sale := range s.sales {
		if !now.Before(sale.until) {
			delete(s.sales, id)
		} else if sale.borrower == request.Borrower {
			live++
		}
	}
	if _, sold := s.sales[request.QuoteID]; sold {
		return errors.New("the quote already has a sale")
	}
	if live >= maxLiveSales {
		return errors.Errorf("the borrower already has %d live sales", live)
	}
	if s.sales == nil {
		s.sales = make(map[string]liveSale)
	}
	s.sales[request.QuoteID] = liveSale{borrower: request.Borrower, until: now.Add(loanSaleTimeout + morpho.SaleTTL)}
	return nil
}

func (s *server) releaseSale(quoteID string) {
	s.salesMu.Lock()
	defer s.salesMu.Unlock()
	delete(s.sales, quoteID)
}

func (r *loanSaleRequest) parse() (out morpho.Request, err error) {
	out = morpho.Request{
		QuoteID: r.QuoteID, Borrower: common.HexToAddress(r.Borrower), MarketID: common.HexToHash(r.MarketID),
		TokenIn: common.HexToAddress(r.TokenIn), TokenOut: common.HexToAddress(r.TokenOut),
	}
	if out.AmountIn, err = parseUint256(r.AmountIn, "amountIn"); err != nil {
		return out, err
	}
	if out.MinAmountOut, err = parseUint256(r.MinAmountOut, "minAmountOut"); err != nil {
		return out, err
	}
	if r.Repay != nil {
		out.Repay, err = parseUint256(*r.Repay, "repay")
	}
	return out, err
}

// sellForLoan plans, signs and simulates a sale for a borrower to send. Its liquidity stays held until the sale expires.
func (e *executionService) sellForLoan(ctx context.Context, request morpho.Request) (sale *morpho.Sale, err error) {
	ctx, end := tracer.Start(ctx, "rfq.loan.sale")
	defer func() { end(err) }()
	if !e.tokenPolicy.Allows(request.TokenIn) {
		return nil, errors.Errorf("%w: token policy disallows input token %s", morpho.ErrDeclined, request.TokenIn.Hex())
	}
	block, chainTime, err := e.reader.latestBlock(ctx)
	if err != nil {
		return nil, errors.Errorf("read chain time: %w", err)
	}
	sale, err = e.loans.Prepare(ctx, request, e.executor, chainTime)
	if err != nil {
		return nil, err
	}
	id := sale.HoldID()
	defer func() {
		if err != nil {
			e.store.releaseHold(id)
		}
	}()
	exec := &executable{quoteID: request.QuoteID, holdUntil: e.now().Add(morpho.SaleTTL)}
	selected, err := e.buildFillPlan(ctx, id, exec, sale.Order, request.TokenOut, request.MinAmountOut, block)
	if err != nil {
		return nil, errors.Errorf("%w: strategy fill plan: %w", morpho.ErrDeclined, err)
	}
	discountSwaps, validUntil, err := e.buildDiscountSwapInputs(ctx, selected, chainTime, morpho.BundlesAddress)
	if err != nil {
		return nil, err
	}
	swaps := directSwaps(selected, request.TokenIn, morpho.BundlesAddress)
	for i := range swaps {
		// A direct swap pays exactly its amount and reverts when the price falls below it, so it asks for the quote only.
		swaps[i].Swap.AmountOut = liquidlane.MulDivUp(swaps[i].Swap.AmountOut, request.MinAmountOut, selected.QuotedAmountOut)
	}
	call, err := sale.Sign(selected.QuotedAmountOut, validUntil, func(order executor.IReactorOrder, signature []byte) ([]byte, error) {
		return encodeFill(order, signature, swaps, discountSwaps, e.explicitSwaps)
	})
	if err != nil {
		return nil, err
	}
	// Only a sale that the borrower can send holds the vaults' liquidity.
	if _, err := e.simulator.CallContract(ctx, call, nil); err != nil {
		if _, reverted := chain.RevertData(err); reverted {
			return nil, errors.Errorf("%w: simulation: %w", morpho.ErrDeclined, revertDecoder.Explain(err))
		}
		return nil, errors.Errorf("simulate loan sale: %w", err)
	}
	return sale, nil
}
