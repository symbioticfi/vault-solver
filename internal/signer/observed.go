package signer

import (
	"context"
	"math/big"

	"github.com/ethereum/go-ethereum/core/types"
)

// ObservedTxSigner lets a host record the signed transaction before it can be
// broadcast. Register hooks during startup, before the sender starts.
type ObservedTxSigner struct {
	Signer

	hooks []func(*types.Transaction) error
}

func (s *ObservedTxSigner) Register(hook func(*types.Transaction) error) {
	s.hooks = append(s.hooks, hook)
}

func (s *ObservedTxSigner) SignTx(ctx context.Context, tx *types.Transaction, chainID *big.Int) (*types.Transaction, error) {
	signed, err := s.Signer.SignTx(ctx, tx, chainID)
	if err != nil {
		return nil, err
	}
	for _, hook := range s.hooks {
		if err := hook(signed); err != nil {
			return nil, err
		}
	}
	return signed, nil
}
