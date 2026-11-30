// SPDX-License-Identifier: MIT
pragma solidity ^0.8.28;

// Fixtures for the funding simulation's Anvil test; never deployed elsewhere.
// Rebuild artifacts.json: python3 generate.py (needs forge).

contract FixtureToken {
    mapping(address => uint256) public balanceOf;

    function mint(address to, uint256 amount) external {
        balanceOf[to] += amount;
    }

    function transfer(address to, uint256 amount) external returns (bool) {
        balanceOf[msg.sender] -= amount;
        balanceOf[to] += amount;
        return true;
    }
}

// The liquidity both venues pay out of, like an Aave V4 hub behind two spokes.
contract FixturePool {
    FixtureToken public immutable token;

    constructor(FixtureToken newToken) {
        token = newToken;
    }

    function pay(address to, uint256 amount) external {
        token.transfer(to, amount);
    }
}

contract FixtureVenue {
    FixturePool public immutable pool;
    uint256 public position;

    constructor(FixturePool newPool, uint256 newPosition) {
        pool = newPool;
        position = newPosition;
    }

    // What the venue can pay right now: the position, capped by the whole shared pool.
    function limit() external view returns (uint256) {
        uint256 liquidity = pool.token().balanceOf(address(pool));
        return position < liquidity ? position : liquidity;
    }

    function withdraw(uint256 amount) external {
        position -= amount;
        pool.pay(msg.sender, amount);
    }
}

// Runs actions without checking proofs: the lens and the SDK check the leaves, and this test is
// about the order and effect of the calls.
contract FixtureAccount {
    struct Action {
        address target;
        uint96 value;
        bytes data;
        bytes dataMask;
        bytes32[] proof;
    }

    function manage(Action[] calldata actions) external returns (bytes[] memory results) {
        results = new bytes[](actions.length);
        for (uint256 i; i < actions.length; ++i) {
            bool ok;
            (ok, results[i]) = actions[i].target.call(actions[i].data);
            require(ok, "action failed");
        }
    }
}
