# vault-solver — developer & CI tasks.
#
# Generated code (api/bindings, api/threef) is committed for a hermetic build; the refresh-*
# targets regenerate it from upstream on demand.

SHELL := bash
.DEFAULT_GOAL := help

# Pinned codegen tool versions.
ABIGEN_VERSION           ?= v1.17.10
GOLANGCI_LINT_VERSION    ?= v2.15.0
GENQLIENT_VERSION        ?= v0.8.1
GQLFETCH_VERSION         ?= v0.7.0
GENQLIENT_X_TOOLS_VERSION ?= v0.52.0
PROMTOOL                 ?= promtool
# Java openapi-generator (downloaded on demand by hack/openapi-generator-cli.sh). 7.12.0 is the floor:
# it ingests OpenAPI 3.1 (the RFQ backend spec); 5.4.0/7.0.1 fail on it.
OPENAPI_GENERATOR_VERSION ?= 7.27.0

# Foundry build output to vendor ABIs from (sibling rfq repo by default).
FORGE_OUT ?= ../rfq/out
# core-mirror is a separate Foundry project (vendored as an rfq submodule). The LiquidLane adapter,
# the universal delegator, and the vault/ERC4626 interfaces live there and are built standalone
# (`cd ../rfq/lib/core-mirror && forge build`).
CORE_MIRROR_OUT ?= ../rfq/lib/core-mirror/out
# Merkle policy and recipe interfaces come from the adapters Foundry build.
ADAPTERS_OUT ?= ../adapters/out
# Pinned sibling builds for the test-only canonical RFQ outer-fill artifact.
RFQ_FIXTURE_ROOT ?= ../rfq
ADAPTERS_FIXTURE_ROOT ?= ../adapters
CURATOR_FRONTEND_ROOT ?= ../curator-frontend
FIXTURE_SOLC ?= solc
# Production 3F OpenAPI contract, matching schema-sources.json.
OPENAPI_URL ?= https://bf.3f.xyz/docs/openapi.json
# RFQ backend OpenAPI spec. The backend serves it at /api/v1/openapi.json (hono-openapi, runtime).
RFQ_OPENAPI_URL ?= https://swap.symbiotic.fi/api/v1/openapi.json
# Discount listing/resolution lives on the backend's internal API. Its document is published from the
# PUBLIC prefix (the endpoints stay unrouted there), so it can be vendored and drift-checked like any
# other spec while the API itself remains unreachable from outside.
RFQ_INTERNAL_OPENAPI_URL ?= https://swap.symbiotic.fi/api/v1/openapi-internal.json
# LI.FI order-server OpenAPI spec (testnet/dev). The NestJS app serves a Scalar UI at /docs with NO raw
# JSON endpoint — the spec is embedded inline in the page, so refresh-lifi-openapi pulls the HTML and
# extracts it via hack/scalar-openapi-extract.py (see that target).
LIFI_OPENAPI_URL ?= https://order-dev.li.fi/docs
LIFI_ROUTING_OPENAPI_URL ?= https://docs.li.fi/api-reference/get-a-quote-for-a-token-transfer.md
# The EVM swap docs link the latest full OpenAPI attachment.
KYBERSWAP_OPENAPI_URL ?= https://docs.kyberswap.com/developer-guide/aggregator-api/aggregator-api-specification/evm-swaps
KYBERSWAP_ROUTER_ABI_URL ?= https://eth.blockscout.com/api/v2/smart-contracts/0x6131b5fae19ea4f9d964eac0408e4408b66337b5
UNISWAPX_OPENAPI_URL ?= https://raw.githubusercontent.com/Uniswap/uniswapx-service/main/swagger.json
# Circle publishes one OpenAPI document (YAML) for the whole CCTP attestation API, v1 and v2.
CIRCLE_ATTESTATION_OPENAPI_URL ?= https://developers.circle.com/openapi/cctp.yaml
MORPHO_GRAPHQL_URL ?= https://api.morpho.org/graphql
# RedStone's public Atom OEV integration guide — the only public contract-of-record for the OEV
# WebSocket (the zod schema they shared directly is not published anywhere). The raw-markdown repo is
# gone, so this is the rendered Docusaurus page; hack/docusaurus-article-extract.py keeps its text.
REDSTONE_GUIDE_URL       ?= https://docs.redstone.finance/docs/stage2-capital-efficiency/atom/integration-guide/
# IRIS publishes no OpenAPI document; this Markdown page is the iris solver's wire contract.
IRIS_RFQ_API_URL         ?= https://docs.iris.credit/rfq/api-reference.md

# Contracts whose ABIs are vendored via refresh-abi. ABIS come from the rfq Foundry build; the
# CORE_MIRROR_ABIS (the 3F ThreeFAdapter, LiquidLane adapter, adapter factory, universal delegator,
# and vault/ERC4626 interfaces) come from the core-mirror build, since they aren't in rfq/out.
ABIS := IRequest IVaultController IWhitelist Executor Reactor LiquidLaneLifiExecutor LiquidLaneUniswapXExecutor
CORE_MIRROR_ABIS := ThreeFAdapter LiquidLaneAdapter IAdapterFactory IVaultV2 IERC4626 FrontendLiquidityLens
ADAPTERS_DEPENDENCY_ABIS := IThreeFPositionManager IThreeFUnderlyingAsset
ADAPTERS_ABIS := IRecipeCapability IThreeFPolicy LiquidLaneConnector $(ADAPTERS_DEPENDENCY_ABIS)
# api/abi/UniversalDelegator.json is hand-vendored to a minimal {limitOf} ABI (the full contract has
# an overloaded deallocateAll that abigen rejects, and the solver only reads limitOf) — like Multicall3.
# FrontendLiquidityLens is sourced from the same core build, including its LiquidLane batch getter.

# Contract:relpath mapping for Go bindings. Each contract gets its own package (the leaf dir) so
# shared ABI structs (e.g. the `Offer` tuple in both the adapter and IRequest) don't collide.
# Integration-specific bindings are grouped per integration (3f/, rfq/, oev/); contracts SHARED by more
# than one integration get a neutral group (e.g. the LiquidLane adapter under liquidlane/, used by both
# rfq and redstone-oev) so no integration owns another's surface; shared infra (vaultv2, multicall3)
# stays top-level.
#
# BINDINGS_V2 uses abigen --v2 (typed PackXxx/UnpackXxx/UnpackXxxEvent), so an ABI change breaks the build
# at the call site, not at runtime.
BINDINGS_V2 := ThreeFAdapter:3f/adapter IRequest:3f/request \
            IVaultController:3f/vaultcontroller IWhitelist:3f/whitelist \
            IThreeFPositionManager:3f/positionmanager IThreeFUnderlyingAsset:3f/underlyingasset \
            IRecipeCapability:merkle/recipecapability IThreeFPolicy:merkle/threefpolicy \
            AaveV4Liquidity:merkle/aavev4liquidity \
            OptimismPortal:opstack/portal \
            TokenMessengerV2:cctp/tokenmessenger MessageTransmitterV2:cctp/messagetransmitter \
            AccessManager:openzeppelin/accessmanager \
            LiquidLaneAdapter:liquidlane/adapter LiquidLaneConnector:liquidlane/connector \
            Executor:rfq/executor Reactor:rfq/reactor \
            LiquidLaneLifiExecutor:lifi/executor LiquidLaneUniswapXExecutor:uniswapx/executor \
            ILifiInputSettler:lifi/inputsettler GenericSwapFacetV3:lifi/swapfacet FeeForwarder:lifi/feeforwarder \
            MetaAggregationRouterV2:kyberswap/router \
            IAdapterFactory:adapterfactory UniversalDelegator:delegator IVaultV2:vaultv2 IERC4626:erc4626 \
            SymbioticOevSolver:oev/callback RedStoneExecutor:oev/executor Morpho:oev/morpho \
            AdaptiveCurveIrm:oev/irm MorphoOracle:oev/oracle \
            AggregatorV3:chainlink/aggregator \
            FrontendLiquidityLens:lens \
            IrisBlm:iris/blm Iris:iris/core \
            ERC20:erc20 Multicall3:multicall3
# The OEV contracts (Morpho + its AdaptiveCurve IRM + market oracle, RedStone
# Executor, SymbioticOevSolver), the LI.FI input settler ABI, plus a minimal ERC20
# (decimals() and the OpenZeppelin draft-IERC6093 token errors, for revert decoding) aren't in our default Foundry build, so their ABIs are hand-vendored under
# api/abi/ (not in ABIS/CORE_MIRROR_ABIS/refresh-abi). RedStoneExecutor avoids the rfq Executor
# name clash; solver ERC-20 reads (asset/balanceOf) reuse erc4626, the generic chain.Decimals reader
# uses erc20.
# GenericSwapFacetV3 and FeeForwarder are pruned to the LI.FI swap and fee methods
# from the verified Ethereum ABIs used by the RFQ composed route validator.
# MetaAggregationRouterV2 is pruned to swap from the verified Ethereum ABI used
# by the KyberSwap composed route validator. Refresh it with refresh-kyberswap-abi.
# api/abi/IrisBlm.json is hand-vendored to IBlm.bondRequirement(Quote) from iris-core
# src/interfaces/IBlm.sol: IRIS ships no ABI artifact and the solver only reads the requirement.
# api/abi/Iris.json is hand-vendored to the Take event of the deployed Iris contract (verified source on
# Sourcify, mainnet 0x77310475712D7a127D694B3e9D186d9f4a423bd9): the solver only counts quotes taken.
# api/abi/AaveV4Liquidity.json is hand-vendored from adapters
# src/contracts/merkle-adapter/automations/liquidity/AaveV4Liquidity.sol to the three entries the funding
# capacity reader uses: the source's own liquidity(spoke, reserveId, account) and the two Aave V4 reads it
# makes, Spoke.getReserve and Hub.getAssetLiquidity (declared as file-level interfaces there, so no
# artifact carries all three).
# Multicall3 is v2 like everything else — api/abi/Multicall3.json is hand-vendored (not a Foundry contract),
# so it's in BINDINGS_V2 but not ABIS. The chain.Multicall transport packs/unpacks aggregate3 and does its
# own eth_call. getCurrentBlockTimestamp is sourced from
# https://github.com/mds1/multicall3/blob/main/src/Multicall3.sol for time-sensitive latest reads.
# The 3F Base route's external contracts are deployed by third parties, so no local Foundry build has
# them. Each ABI is hand-vendored to only the entries the solver uses, copied from the verified source:
#   OptimismPortal        {depositTransaction, TransactionDeposited}: Sourcify, chain 1, OptimismPortal2
#                         0x03863Ab7F64B733cFF85C8fF44a86601C568Ca70 (implementation of Base's portal).
#   TokenMessengerV2      {depositForBurn (7 args), localMessageTransmitter, remoteTokenMessengers, DepositForBurn}: Sourcify,
#                         chain 1, 0x555E272506C06e7E559d57418563742AFE363ec8 (same ABI on Base).
#   MessageTransmitterV2  {receiveMessage, usedNonces, localDomain}: Sourcify, chain 1,
#                         0xa30C41865729C248067704d4DB9F38385Cbe1186 (same ABI on Base's 0x7Db629f6...).
#   AccessManager         {hasRole, ADMIN_ROLE, multicall, execute}: @openzeppelin/contracts 5.7.0
#                         build/contracts/AccessManager.json (the adapters build does not compile it).

BIN     := bin/vault-solver
PKG     := github.com/symbioticfi/vault-solver
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X $(PKG)/internal/version.Version=$(VERSION) \
           -X $(PKG)/internal/version.Commit=$(COMMIT) \
           -X $(PKG)/internal/version.Date=$(DATE)

.PHONY: help
help: ## List available targets
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

.PHONY: tools
tools: ## Install pinned codegen + lint tools
	go install github.com/ethereum/go-ethereum/cmd/abigen@$(ABIGEN_VERSION)
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	@echo "OpenAPI clients use the Java openapi-generator via hack/openapi-generator-cli.sh (needs a JRE; jar auto-downloaded)."
	@echo "Morpho GraphQL uses gqlfetch + genqlient through go run in the make targets."

.PHONY: refresh-abi
refresh-abi: ## Re-vendor ABIs from the rfq + core-mirror Foundry builds (FORGE_OUT=..., CORE_MIRROR_OUT=...)
	@mkdir -p api/abi
	@set -euo pipefail; stage="$$(mktemp -d api/abi/.refresh.XXXXXX)"; \
		trap 'rm -rf "$$stage"' EXIT; \
		vendor() { jq -e '.abi | if type == "array" and length > 0 then . else error("invalid ABI") end' "$$2/$$1.sol/$$1.json" > "$$stage/$$1.json"; }; \
		for c in $(ABIS); do vendor "$$c" "$(FORGE_OUT)"; done; \
		for c in $(CORE_MIRROR_ABIS); do vendor "$$c" "$(CORE_MIRROR_OUT)"; done; \
		for file in "$$stage"/*.json; do mv "$$file" "api/abi/$${file##*/}"; done

.PHONY: refresh-merkle-abi
refresh-merkle-abi: ## Project solver-used Merkle ABI entries from Foundry artifacts (ADAPTERS_OUT=...)
	@mkdir -p api/abi
	@set -euo pipefail; stage="$$(mktemp -d api/abi/.refresh.XXXXXX)"; \
		trap 'rm -rf "$$stage"' EXIT; \
		for c in $(ADAPTERS_ABIS); do \
			src="$(ADAPTERS_OUT)/$$c.sol/$$c.json"; \
			case " $(ADAPTERS_DEPENDENCY_ABIS) " in *" $$c "*) src="$(ADAPTERS_OUT)/IThreeFAdapterDependencies.sol/$$c.json" ;; esac; \
			jq -e --arg contract "$$c" -f hack/merkle-abi.jq "$$src" | \
				jq -e 'if type == "array" and length > 0 then . else error("invalid ABI projection") end' > "$$stage/$$c.json"; \
		done; \
		for file in "$$stage"/*.json; do mv "$$file" "api/abi/$${file##*/}"; done

# Fetch/extract into a sibling temporary file. An upstream/pipeline failure never replaces a contract.
define refresh_openapi
	@mkdir -p openapi
	@set -euo pipefail; tmp="$$(mktemp openapi/.refresh.XXXXXX)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		curl -fsSL --max-time 90 -A 'vault-solver' "$(1)" | $(3) | \
			jq -e 'if type == "object" and (.openapi | type == "string") and (.paths | type == "object") then . else error("invalid OpenAPI document") end' > "$$tmp"; \
		mv "$$tmp" "$(2)"
endef

.PHONY: refresh-openapi
refresh-openapi: ## Re-pull the live 3F OpenAPI spec
	$(call refresh_openapi,$(OPENAPI_URL),openapi/3f-bf.openapi.json,cat)

.PHONY: refresh-rfq-openapi
refresh-rfq-openapi: ## Re-pull the RFQ backend OpenAPI spec (RFQ_OPENAPI_URL=...)
	$(call refresh_openapi,$(RFQ_OPENAPI_URL),openapi/rfq-backend.openapi.json,cat)

.PHONY: refresh-rfq-internal-openapi
refresh-rfq-internal-openapi: ## Re-pull the RFQ backend internal OpenAPI spec (RFQ_INTERNAL_OPENAPI_URL=...)
	$(call refresh_openapi,$(RFQ_INTERNAL_OPENAPI_URL),openapi/rfq-backend-internal.openapi.json,cat)

.PHONY: refresh-lifi-openapi
refresh-lifi-openapi: ## Re-pull the LI.FI order-server OpenAPI spec (LIFI_OPENAPI_URL=...)
	$(call refresh_openapi,$(LIFI_OPENAPI_URL),openapi/lifi-order.openapi.json,python3 hack/scalar-openapi-extract.py)

.PHONY: refresh-lifi-routing-openapi
refresh-lifi-routing-openapi: ## Re-pull the LI.FI executable /v1/quote OpenAPI spec
	@set -euo pipefail; tmp="$$(mktemp openapi/.refresh.XXXXXX)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		curl -fsSL --max-time 90 "$(LIFI_ROUTING_OPENAPI_URL)" | python3 hack/mintlify-openapi-extract.py > "$$tmp"; \
		mv "$$tmp" openapi/lifi-routing.openapi.yaml

.PHONY: refresh-kyberswap-openapi refresh-kyberswap-abi
refresh-kyberswap-openapi: ## Re-pull the KyberSwap EVM swap OpenAPI spec
	@set -euo pipefail; tmp="$$(mktemp openapi/.refresh.XXXXXX)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		curl -fsSL --max-time 90 '$(KYBERSWAP_OPENAPI_URL)' | \
		python3 hack/kyberswap-openapi-extract.py > "$$tmp"; \
		mv "$$tmp" openapi/kyberswap.openapi.yaml

refresh-kyberswap-abi: ## Re-pull the verified KyberSwap Ethereum router swap ABI
	@set -euo pipefail; tmp="$$(mktemp api/abi/.refresh.XXXXXX)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		curl -fsSL --max-time 90 '$(KYBERSWAP_ROUTER_ABI_URL)' | \
		jq -e 'select(.is_verified and .name == "MetaAggregationRouterV2") | [.abi[] | select(.type == "function" and .name == "swap")] | select(length == 1)' > "$$tmp"; \
		mv "$$tmp" api/abi/MetaAggregationRouterV2.json

.PHONY: refresh-uniswapx-openapi
refresh-uniswapx-openapi: ## Re-pull the UniswapX order-pool OpenAPI spec
	$(call refresh_openapi,$(UNISWAPX_OPENAPI_URL),openapi/uniswapx-service.openapi.json,cat)

.PHONY: refresh-circle-attestation-openapi
# Vendored verbatim as YAML (the drift check diffs it as text), so it skips refresh_openapi's jq gate.
refresh-circle-attestation-openapi: ## Re-pull Circle's CCTP attestation API OpenAPI spec (CIRCLE_ATTESTATION_OPENAPI_URL=...)
	@mkdir -p openapi
	@set -euo pipefail; tmp="$$(mktemp openapi/.refresh.XXXXXX)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		curl -fsSL --max-time 90 "$(CIRCLE_ATTESTATION_OPENAPI_URL)" > "$$tmp"; \
		grep -q '^openapi:' "$$tmp"; \
		grep -q '^paths:' "$$tmp"; \
		mv "$$tmp" openapi/circle-attestation.openapi.yaml

.PHONY: refresh-redstone-guide
refresh-redstone-guide: ## Re-pull RedStone's public Atom OEV integration guide (REDSTONE_GUIDE_URL=...)
	@mkdir -p openapi
	@set -euo pipefail; tmp="$$(mktemp openapi/.refresh.XXXXXX)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		curl -fsSL --max-time 90 "$(REDSTONE_GUIDE_URL)" | python3 hack/docusaurus-article-extract.py > "$$tmp"; \
		test -s "$$tmp"; \
		mv "$$tmp" openapi/redstone-oev-atom-integration-guide.md

.PHONY: refresh-iris-rfq-api
refresh-iris-rfq-api: ## Re-pull the IRIS RFQ API reference the iris solver serves (IRIS_RFQ_API_URL=...)
	@mkdir -p openapi
	@set -euo pipefail; tmp="$$(mktemp openapi/.refresh.XXXXXX)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		curl -fsSL --max-time 90 "$(IRIS_RFQ_API_URL)" > "$$tmp"; \
		test -s "$$tmp"; \
		mv "$$tmp" openapi/iris-rfq-api-reference.md

.PHONY: refresh-morpho-graphql-schema
refresh-morpho-graphql-schema: ## Re-pull the live Morpho GraphQL schema SDL (MORPHO_GRAPHQL_URL=...)
	@mkdir -p api/graphql/morpho
	@set -euo pipefail; tmp="$$(mktemp api/graphql/morpho/.refresh.XXXXXX)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		go run github.com/suessflorian/gqlfetch/gqlfetch@$(GQLFETCH_VERSION) \
			-endpoint "$(MORPHO_GRAPHQL_URL)" > "$$tmp"; \
		python3 -c 'from pathlib import Path; import sys; path = Path(sys.argv[1]); text = path.read_text().strip(); assert "type Query" in text, "invalid GraphQL schema"; path.write_text(text + "\n")' "$$tmp"; \
		mv "$$tmp" api/graphql/morpho/schema.graphql
	@echo "vendored api/graphql/morpho/schema.graphql"

.PHONY: bindings
bindings: ## Generate Go bindings from vendored ABIs (grouped per integration; package = leaf dir)
	@set -e; for pair in $(BINDINGS_V2); do \
		c="$${pair%%:*}"; rel="$${pair##*:}"; pkg="$${rel##*/}"; \
		abi="api/abi/$$c.json"; \
		if [[ ! -f "$$abi" ]]; then echo "missing $$abi (run make refresh-abi)"; exit 1; fi; \
		mkdir -p "api/bindings/$$rel"; \
		abigen --v2 --abi "$$abi" --pkg "$$pkg" --type "$$c" --out "api/bindings/$$rel/$$c.go"; \
		echo "generated api/bindings/$$rel/$$c.go (v2)"; \
	done

# All OpenAPI clients are generated with the Java openapi-generator (via hack/openapi-generator-cli.sh,
# which downloads the pinned jar on demand — needs a JRE). It is the only generator that ingests the RFQ
# backend's OpenAPI 3.1 spec; we use it for the 3F (3.0) and LI.FI order-server specs too for one toolchain.
# $(OPENAPI_GENERATOR_VERSION) is the floor — 5.4.0/7.0.1 fail on the 3.1 spec. The generated package is
# stdlib-only (no go.mod change); the recipes strip the generator's non-package cruft, keeping just the Go
# client. $(4) is available for source-specific generator flags; current specs generate with validation on.
# Generator options that make the clients tolerant of upstream drift, so an additive change
# upstream cannot break decoding:
#   disallowAdditionalPropertiesIfNotPresent=false — models accept unknown fields and keep them in
#     AdditionalProperties instead of erroring (drops DisallowUnknownFields from every model; the
#     oneOf/anyOf helper in utils.go keeps it, which is what discriminates variants).
# enumUnknownDefaultCase is deliberately off: it maps an unknown enum value to a placeholder, which
# hides the real upstream value from the "unknown status" errors that reveal a rename.
# The remaining strictness (a required property that upstream has since dropped) has no generator
# flag; hack/openapi-relax-client.py strips those checks after generation.
OPENAPI_TOLERANT_PROPS ?= disallowAdditionalPropertiesIfNotPresent=false

define gen_openapi_client
	GO_POST_PROCESS_FILE='gofmt -w' OPENAPI_GENERATOR_VERSION=$(OPENAPI_GENERATOR_VERSION) bash ./hack/openapi-generator-cli.sh \
		generate --enable-post-process-file $(4) -i $(1) -g go -o ./$(2) --package-name $(3) \
		--additional-properties=$(OPENAPI_TOLERANT_PROPS)
	cd $(2) && rm -rf go.mod go.sum .gitignore .openapi-generator-ignore .travis.yml git_push.sh README.md api docs test .openapi-generator
	python3 hack/openapi-relax-client.py $(2)
	gofmt -w $(2)
endef

.PHONY: refresh-3f-client
refresh-3f-client: ## Generate the 3F API client (openapi-generator, Go) from the vendored spec
	@rm -f api/threef/*.go
	$(call gen_openapi_client,openapi/3f-bf.openapi.json,api/threef,threef)

.PHONY: refresh-rfq-client
# `null=interface{}`: this spec has a property whose whole schema is `{type: null}` (zod's z.null()),
# which openapi-generator 7.25.0 otherwise renders as the uncompilable Go type `nil`.
# `integer=int64`: the backend emits unformatted integers with a 2^53-1 maximum (deadlines), which
# the generator would otherwise narrow to int32.
RFQ_TYPE_MAPPINGS = --type-mappings null=interface{},integer=int64
refresh-rfq-client: ## Generate the RFQ backend client (openapi-generator, Go) from the vendored spec
	@rm -f api/rfqbackend/*.go
	$(call gen_openapi_client,openapi/rfq-backend.openapi.json,api/rfqbackend,rfqbackend,$(RFQ_TYPE_MAPPINGS))

.PHONY: refresh-rfq-internal-client
refresh-rfq-internal-client: ## Generate the RFQ backend internal client from the vendored spec
	@rm -f api/rfqbackendinternal/*.go
	$(call gen_openapi_client,openapi/rfq-backend-internal.openapi.json,api/rfqbackendinternal,rfqbackendinternal,$(RFQ_TYPE_MAPPINGS))

.PHONY: refresh-lifi-client
refresh-lifi-client: ## Generate the LI.FI order-server client (openapi-generator, Go) from the vendored spec
	@rm -f api/lifiorder/*.go
	$(call gen_openapi_client,openapi/lifi-order.openapi.json,api/lifiorder,lifiorder)

.PHONY: refresh-lifi-routing-client
refresh-lifi-routing-client: ## Generate the LI.FI executable quote client from the vendored spec
	@rm -f api/lifirouting/*.go
	$(call gen_openapi_client,openapi/lifi-routing.openapi.yaml,api/lifirouting,lifirouting)

.PHONY: refresh-kyberswap-client
comma := ,
# The signed routeSummary must make the round trip as opaque JSON. Current
# responses use numeric timestamps and object pool metadata despite string
# properties in some of the published models. The spec also has nonstandard
# response keys such as '400: Bad Request (4001)'. Mapping the inline models
# suppresses generation of those models but retains their reference names.
refresh-kyberswap-client: ## Generate the KyberSwap EVM swap client from the vendored spec
	@rm -f api/kyberswap/*.go
	$(call gen_openapi_client,openapi/kyberswap.openapi.yaml,api/kyberswap,kyberswap,--skip-validate-spec --type-mappings integer=int64 --schema-mappings GetRouteSuccess_data_routeSummary=json.RawMessage$(comma)BuildRoutePostBody_routeSummary=json.RawMessage --import-mappings json.RawMessage=encoding/json)
	@printf '%s\n' '// Code generated by make refresh-kyberswap-client. DO NOT EDIT.' \
		'package kyberswap' '' 'import "encoding/json"' '' \
		'type GetRouteSuccessDataRouteSummary = json.RawMessage' \
		'type BuildRoutePostBodyRouteSummary = json.RawMessage' > api/kyberswap/model_route_summary.go
	gofmt -w api/kyberswap/model_route_summary.go

.PHONY: refresh-uniswapx-client
# The normalized spec is a build intermediate (gitignored), not a second vendored copy.
UNISWAPX_NORMALIZED_SPEC = openapi/.uniswapx-service.normalized.openapi.json
refresh-uniswapx-client: ## Generate the UniswapX order-pool client from the vendored spec
	@rm -f api/uniswapxservice/*.go
	python3 hack/uniswapx-openapi-normalize.py < openapi/uniswapx-service.openapi.json > $(UNISWAPX_NORMALIZED_SPEC)
	$(call gen_openapi_client,$(UNISWAPX_NORMALIZED_SPEC),api/uniswapxservice,uniswapxservice,--additional-properties=useOneOfDiscriminatorLookup=true)
	@rm -f $(UNISWAPX_NORMALIZED_SPEC)

.PHONY: refresh-circle-attestation-client
refresh-circle-attestation-client: ## Generate the Circle CCTP attestation API client from the vendored spec
	@rm -f api/circleattestation/*.go
	$(call gen_openapi_client,openapi/circle-attestation.openapi.yaml,api/circleattestation,circleattestation)

.PHONY: refresh-morpho-graphql-client
refresh-morpho-graphql-client: ## Generate the Morpho GraphQL client (genqlient) from the vendored schema + operations
	@mkdir -p api/morphographql
	@set -euo pipefail; tmp="$$(mktemp -d)"; \
		trap 'rm -rf "$$tmp"' EXIT; \
		cd "$$tmp"; \
		go mod init genqlient-runner >/dev/null 2>&1; \
		go get github.com/Khan/genqlient@$(GENQLIENT_VERSION) golang.org/x/tools@$(GENQLIENT_X_TOOLS_VERSION) >/dev/null 2>&1; \
		go run github.com/Khan/genqlient "$(CURDIR)/api/graphql/morpho/genqlient.yaml"
	@gofmt -w api/morphographql/generated.go

.PHONY: openapi-client
openapi-client: refresh-3f-client refresh-rfq-client refresh-rfq-internal-client refresh-lifi-client refresh-lifi-routing-client refresh-kyberswap-client refresh-uniswapx-client refresh-circle-attestation-client ## Generate all OpenAPI clients

.PHONY: graphql-client
graphql-client: refresh-morpho-graphql-client ## Generate GraphQL clients

.PHONY: generate
generate: bindings openapi-client graphql-client ## Regenerate all committed codegen

.PHONY: build
build: ## Build the binary
	@mkdir -p bin
	go build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/vault-solver

.PHONY: test
test: ## Run tests with race detector + coverage (hermetic only; fork/live suites are tag-gated out)
	python3 -m unittest discover -s hack -p 'test_*.py'
	go test -race -cover ./...

.PHONY: test-tooling
test-tooling: ## Check schema registration and refresh failures without live APIs
	python3 hack/check-schema-drift.py --check-coverage --report /dev/null
	python3 hack/test-schema-coverage.py
	python3 hack/test-refresh.py

# Local-only OEV integration suite — build-tagged, skipped by the default `test` + CI.
.PHONY: test-oev-live
test-oev-live: ## OEV live checks — Morpho API discovery plus optional Sepolia fork payload dump
	go test -tags live -run TestLive -v ./internal/solvers/redstoneoev/...

.PHONY: test-txmanager-anvil
test-txmanager-anvil: ## Exercise fee replacement, nonce reuse and independent replica contention against Anvil
	@command -v anvil >/dev/null
	go test -race -tags integration -run TestAnvil -v ./internal/txmanager

.PHONY: refresh-rfq-merkle-fixture
refresh-rfq-merkle-fixture: ## Re-vendor pinned canonical EVM fixture artifacts (requires sibling Foundry builds + solc 0.8.28)
	python3 internal/solvers/merkle/rfq/testdata/outer-fill/generate.py --rfq-root "$(RFQ_FIXTURE_ROOT)" --adapters-root "$(ADAPTERS_FIXTURE_ROOT)" --solc "$(FIXTURE_SOLC)"

.PHONY: test-rfq-merkle-anvil
test-rfq-merkle-anvil: ## Execute canonical RFQ outer settlement boundaries on local Anvil
	@command -v anvil >/dev/null
	go test -race -tags integration -run '^TestAnvil(ConnectorOuterFillCanonicalBoundaries|SplitConnectorOrder|TwoAwardsIn12SecondBlock)$$' -v ./internal/solvers/merkle/rfq

.PHONY: test-merkle-funding-anvil
test-merkle-funding-anvil: ## Replay shared-liquidity funding steps through the SDK prefix lens on local Anvil
	@command -v anvil >/dev/null
	go test -race -tags integration -run TestAnvilSimulatedFunding -v ./internal/merklerecipe

.PHONY: test-iris-fork
test-iris-fork: ## Run the IRIS solver end to end against a mainnet fork (needs ETH_RPC_URL_MAINNET)
	@command -v anvil >/dev/null
	go test -tags integration -run '^TestForkIris(EndToEnd|SignsBatchIn12SecondSlot|SigningPayloads)$$' -failfast -v -timeout 18m ./internal/solvers/iris

.PHONY: refresh-iris-fixture
refresh-iris-fixture: ## Recompile the IRIS recipes with the curator UI (a curator-frontend checkout with pnpm install done)
	python3 internal/solvers/iris/testdata/ui/generate.py --frontend-root "$(CURATOR_FRONTEND_ROOT)"

.PHONY: test-merkle-sdk-anvil
test-merkle-sdk-anvil: ## Exercise RAM SDK ownership and canonical settlement on local Anvil
	@command -v anvil >/dev/null
	go test -race -tags integration -run TestAnvil -v github.com/symbioticfi/merkle-executor/sdk/transaction
	go test -race -tags integration -run TestSDKRAM -v ./internal/solvers/merkle

.PHONY: format
format: ## Run golangci-lint with autofix
	golangci-lint run --fix

.PHONY: lint
lint: ## Run golangci-lint (no autofix; must report 0 issues)
	golangci-lint run

.PHONY: test-alerts
test-alerts: ## Validate and unit-test Prometheus alert rules
	$(PROMTOOL) check rules alerts/rfq.rules.yaml
	$(PROMTOOL) test rules alerts/rfq.rules.test.yaml

.PHONY: tidy
tidy: ## Tidy and verify go.mod / go.sum
	go mod tidy
	go mod verify

.PHONY: docker
docker: ## Build the container image
	docker build -t vault-solver:$(VERSION) -f deploy/Dockerfile .

.PHONY: clean
clean: ## Remove build artifacts
	rm -rf bin dist
