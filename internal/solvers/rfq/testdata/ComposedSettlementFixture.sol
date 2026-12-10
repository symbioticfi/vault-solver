// SPDX-License-Identifier: MIT
pragma solidity 0.8.28;

interface FixtureERC20 {
    function transfer(address recipient, uint256 amount) external returns (bool);
    function transferFrom(address owner, address recipient, uint256 amount) external returns (bool);
}

// Separate deployments of this fixture stand in for the adapter and routing venue.
// The test executes the real RFQ Executor and Reactor for the signed settlement.
contract ComposedSettlementFixture {
    error BelowMinimum(uint256 output, uint256 minimum);

    struct Discount {
        address tokenToRedeem;
        uint256 discount;
        address signer;
        address protocol;
        uint256 nonce;
        uint48 deadline;
    }

    struct DiscountSwap {
        Discount discount;
        bytes signerSignature;
        uint48 protocolDeadline;
    }

    FixtureERC20 immutable settlementToken;

    constructor(FixtureERC20 settlementToken_) {
        settlementToken = settlementToken_;
    }

    // Native adapter discount path. Reactor transfers the RWA to this contract first.
    function swap(DiscountSwap calldata, bytes calldata, address recipient, uint256 amountIn)
        external
        returns (uint256 amountOut)
    {
        amountOut = amountIn - 10;
        require(settlementToken.transfer(recipient, amountOut));
    }

    function convert(FixtureERC20 outputToken, address recipient, uint256 input, uint256 output, uint256 minimum)
        external
    {
        require(settlementToken.transferFrom(msg.sender, address(this), input));
        require(outputToken.transfer(recipient, output));
        if (output < minimum) revert BelowMinimum(output, minimum);
    }
}
