package threef

import (
	"bytes"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
	"github.com/symbioticfi/vault-solver/api/bindings/merkle/threefpolicypushmint"
	"github.com/symbioticfi/vault-solver/api/bindings/openzeppelin/accessmanager"
)

// bindAction fills a managed action's committed calldata template with the keeper inputs, as the
// RecipeExecutor does on chain (Recipes._bind). The SDK sends the template and never binds it, so
// this is how the solver learns the exact call a recipe will make, for example the portal deposit
// it must simulate on the other chain.
func bindAction(action recipes.ManagedAction, inputs []*big.Int) ([]byte, error) {
	data := bytes.Clone(action.Leaf.Data)
	for _, binding := range action.Bindings {
		value := binding.Value.Value
		switch binding.Value.Source {
		case recipes.Literal:
		case recipes.Input:
			if value == nil || !value.IsUint64() || value.Uint64() >= uint64(len(inputs)) {
				return nil, errors.Errorf("binding at offset %d reads input %v, beyond the %d supplied", binding.Offset, value, len(inputs))
			}
			value = inputs[value.Uint64()]
		default:
			return nil, errors.Errorf("binding at offset %d needs an on-chain result (source %d)", binding.Offset, binding.Value.Source)
		}
		end := uint64(binding.Offset) + 32
		if value == nil || value.Sign() < 0 || value.BitLen() > 256 || end > uint64(len(data)) {
			return nil, errors.Errorf("binding at offset %d cannot hold %v in %d bytes of calldata", binding.Offset, value, len(data))
		}
		value.FillBytes(data[binding.Offset:end])
	}
	return data, nil
}

// inputCap is the smallest literal the recipe bounds a keeper input by ("input <= literal"), nil
// when it sets none.
func inputCap(recipe recipes.Recipe, input uint64) *big.Int {
	var smallest *big.Int
	for _, step := range recipe.Steps {
		// One opcode byte, then two 32-byte operands: a source byte at offset 4 and a 27-byte value.
		if len(step) != 65 || step[0] != recipes.LessOrEqual || step[5] != recipes.Input || step[37] != recipes.Literal {
			continue
		}
		if index := new(big.Int).SetBytes(step[6:33]); !index.IsUint64() || index.Uint64() != input {
			continue
		}
		if value := new(big.Int).SetBytes(step[38:65]); smallest == nil || value.Cmp(smallest) < 0 {
			smallest = value
		}
	}
	return smallest
}

// theAction is the recipe's single managed action calling selector; a recipe with none or several
// is not one the solver knows how to drive.
func theAction(recipe recipes.Recipe, tree *recipes.Tree, selector []byte, what string) (recipes.ManagedAction, error) {
	actions, err := recipes.ManagedActions(recipe, tree)
	if err != nil {
		return recipes.ManagedAction{}, err
	}
	var found []recipes.ManagedAction
	for _, action := range actions {
		if bytes.HasPrefix(action.Leaf.Data, selector) {
			found = append(found, action)
		}
	}
	if len(found) != 1 {
		return recipes.ManagedAction{}, errors.Errorf("recipe has %d %s actions, want exactly 1", len(found), what)
	}
	return found[0], nil
}

// Distinct values bound into a template to see which argument each keeper input reaches.
var probes = []*big.Int{big.NewInt(0x7001), big.NewInt(0x7002), big.NewInt(0x7003)}

// fundRecipe is what the solver reads out of a committed fund recipe: keeper input 0 is the amount
// burned through CCTP to the manager.
type fundRecipe struct {
	// TokenMessenger and Token are on Ethereum; Domain is the destination's CCTP domain.
	TokenMessenger, Token common.Address
	Domain                uint32
	// Maximum is the recipe's cap on one run, nil when it sets none.
	Maximum *big.Int
}

// readFundRecipe checks the committed burn is the one the solver's accounting assumes: the whole
// input amount goes to manager, anyone may deliver it, and no fee is taken from it.
func readFundRecipe(recipe recipes.Recipe, tree *recipes.Tree, manager common.Address) (fundRecipe, error) {
	method := tokenMessengerBinding.GetABI().Methods["depositForBurn"]
	action, err := theAction(recipe, tree, method.ID, "CCTP burn")
	if err != nil {
		return fundRecipe{}, err
	}
	bound, err := bindAction(action, probes[:1])
	if err != nil {
		return fundRecipe{}, errors.Errorf("fund recipe burn: %w", err)
	}
	arguments, err := method.Inputs.Unpack(bound[4:])
	if err != nil {
		return fundRecipe{}, errors.Errorf("decode fund recipe burn: %w", err)
	}
	amount, domain, recipient := arguments[0].(*big.Int), arguments[1].(uint32), arguments[2].([32]byte)
	token, destinationCaller, maxFee := arguments[3].(common.Address), arguments[4].([32]byte), arguments[5].(*big.Int)
	switch {
	case amount.Cmp(probes[0]) != 0:
		return fundRecipe{}, errors.New("fund recipe does not burn keeper input 0")
	case recipient != [32]byte(addressTopic(manager)):
		return fundRecipe{}, errors.Errorf("fund recipe burns to %s, not to manager %s", common.Hash(recipient).Hex(), manager.Hex())
	case destinationCaller != [32]byte{}:
		return fundRecipe{}, errors.Errorf("fund recipe restricts delivery to caller %s; the relay needs it open", common.Hash(destinationCaller).Hex())
	case maxFee.Sign() != 0:
		return fundRecipe{}, errors.Errorf("fund recipe allows a fee of %s; in-transit amounts would be overstated", maxFee)
	}
	return fundRecipe{TokenMessenger: action.Leaf.Target, Token: token, Domain: domain, Maximum: inputCap(recipe, 0)}, nil
}

// mintRecipe is what the solver reads out of a committed mint recipe for another chain: one portal
// deposit to the manager, with keeper inputs 0 request, 1 maximum principal, 2 minimum yield.
type mintRecipe struct {
	Portal common.Address
	// FundingAsset is the token the mint spends on the other chain.
	FundingAsset common.Address
	// Maximum is the recipe's cap on one mint's principal, nil when it sets none.
	Maximum *big.Int
	action  recipes.ManagedAction
}

var (
	accessManagerBinding = accessmanager.NewAccessManager()
	pushMintBinding      = threefpolicypushmint.NewThreeFPolicyPushMint()
)

func readMintRecipe(recipe recipes.Recipe, tree *recipes.Tree, manager, policy common.Address) (mintRecipe, error) {
	method := portalBinding.GetABI().Methods["depositTransaction"]
	action, err := theAction(recipe, tree, method.ID, "portal deposit")
	if err != nil {
		return mintRecipe{}, err
	}
	read := mintRecipe{Portal: action.Leaf.Target, Maximum: inputCap(recipe, 1), action: action}
	target, data, err := read.l2Call(common.BigToAddress(probes[0]), probes[1], probes[2])
	if err != nil {
		return mintRecipe{}, err
	}
	if target != manager {
		return mintRecipe{}, errors.Errorf("mint recipe deposits to %s, not to manager %s", target.Hex(), manager.Hex())
	}
	// The batch must open with the policy's guard on these three inputs: it is what makes a mint
	// that 3F did not authorize, or one over budget, revert on the other chain.
	calls, err := accessManagerBinding.GetABI().Methods["multicall"].Inputs.Unpack(data[min(4, len(data)):])
	if err != nil || !bytes.HasPrefix(data, accessManagerBinding.GetABI().Methods["multicall"].ID) || len(calls[0].([][]byte)) == 0 {
		return mintRecipe{}, errors.Errorf("mint recipe deposit is not a manager multicall: %v", err)
	}
	execute := accessManagerBinding.GetABI().Methods["execute"]
	first := calls[0].([][]byte)[0]
	executed, err := execute.Inputs.Unpack(first[min(4, len(first)):])
	if err != nil || !bytes.HasPrefix(first, execute.ID) {
		return mintRecipe{}, errors.Errorf("mint recipe batch does not open with a manager execute: %v", err)
	}
	begin := pushMintBinding.GetABI().Methods["beginPushMint"]
	guard := executed[1].([]byte)
	guarded, err := begin.Inputs.Unpack(guard[min(4, len(guard)):])
	if err != nil || !bytes.HasPrefix(guard, begin.ID) {
		return mintRecipe{}, errors.Errorf("mint recipe batch does not open with the policy's beginPushMint: %v", err)
	}
	switch {
	case executed[0].(common.Address) != policy:
		return mintRecipe{}, errors.Errorf("mint recipe guards with policy %s, not the configured %s", executed[0].(common.Address).Hex(), policy.Hex())
	case guarded[1].(common.Address) != common.BigToAddress(probes[0]) || guarded[2].(*big.Int).Cmp(probes[1]) != 0 || guarded[3].(*big.Int).Cmp(probes[2]) != 0:
		return mintRecipe{}, errors.New("mint recipe does not pass keeper inputs 0, 1, 2 to the policy as request, maximum principal, minimum yield")
	}
	read.FundingAsset = guarded[0].(common.Address)
	return read, nil
}

// l2Call is the call the mint lands as on the other chain, sent there by the account's alias.
func (m mintRecipe) l2Call(request common.Address, maxPrincipal, minYield *big.Int) (target common.Address, data []byte, err error) {
	bound, err := bindAction(m.action, []*big.Int{new(big.Int).SetBytes(request.Bytes()), maxPrincipal, minYield})
	if err != nil {
		return common.Address{}, nil, errors.Errorf("mint recipe deposit: %w", err)
	}
	arguments, err := portalBinding.GetABI().Methods["depositTransaction"].Inputs.Unpack(bound[4:])
	if err != nil {
		return common.Address{}, nil, errors.Errorf("decode mint recipe deposit: %w", err)
	}
	if value, creation := arguments[1].(*big.Int), arguments[3].(bool); value.Sign() != 0 || creation {
		return common.Address{}, nil, errors.Errorf("mint recipe deposit carries value %s or creates a contract", value)
	}
	return arguments[0].(common.Address), arguments[4].([]byte), nil
}
