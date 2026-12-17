package uniswapx

import (
	"context"
	"slices"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	liquiddiscounts "github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

const maxAdvertisedDiscountRoutes = 256

type advertisedRouteFilter struct {
	adapters map[common.Address]bool
	tokenIn  common.Address
	tokenOut common.Address
}

type discountRouteSet struct {
	routes   []liquidlane.Route
	listed   *liquiddiscounts.List
	complete bool
}

func (s *Solver) listDiscounts(ctx context.Context) (*liquiddiscounts.List, error) {
	if s.discounts == nil {
		return &liquiddiscounts.List{}, nil
	}
	requestCtx, cancel := context.WithTimeout(ctx, s.cfg.Discounts.HTTPTimeout)
	defer cancel()
	return s.discounts.ListDiscounts(requestCtx)
}

func (s *Solver) quoteRoutesWithDiscounts(
	ctx context.Context,
	configured []liquidlane.Route,
	now time.Time,
) (discountRouteSet, error) {
	filter := advertisedRouteFilter{}
	if s.cfg.quoteScopesToAdapters() {
		filter.adapters = adapterSet(s.cfg.Adapters)
	}
	return s.routesWithDiscounts(ctx, configured, now, filter)
}

func (s *Solver) routesWithDiscounts(
	ctx context.Context,
	configured []liquidlane.Route,
	now time.Time,
	filter advertisedRouteFilter,
) (discountRouteSet, error) {
	if !s.cfg.usesDiscounts() {
		return discountRouteSet{routes: configured, complete: true}, nil
	}
	listed, err := s.listDiscounts(ctx)
	if err != nil {
		return discountRouteSet{routes: configured}, err
	}
	dynamic, complete := s.resolveAdvertisedRoutes(ctx, listed, configured, now, filter)
	return discountRouteSet{
		routes: mergeRoutes(configured, dynamic), listed: listed, complete: complete,
	}, nil
}

func (s *Solver) resolveAdvertisedRoutes(
	ctx context.Context,
	listed *liquiddiscounts.List,
	configured []liquidlane.Route,
	now time.Time,
	filter advertisedRouteFilter,
) ([]liquidlane.Route, bool) {
	offers, issues := liquiddiscounts.LiveOffers(listed, now)
	type routeKey struct {
		adapter  common.Address
		tokenIn  common.Address
		tokenOut common.Address
		decimals int
	}
	expected := make(map[routeKey]bool, len(offers))
	known := make(map[routeKey]bool, len(configured))
	for _, route := range configured {
		known[routeKey{
			adapter: route.Adapter, tokenIn: route.TokenIn,
			tokenOut: route.TokenOut, decimals: route.TokenOutDecimals,
		}] = true
	}
	adapters := make(map[common.Address]bool)
	skipped, disallowed := 0, 0
	for _, offer := range offers {
		if !s.cfg.TokenPolicy.Allows(offer.TokenToRedeem) {
			disallowed++
			continue
		}
		if filter.adapters != nil && !filter.adapters[offer.Adapter] ||
			filter.tokenIn != (common.Address{}) && offer.TokenToRedeem != filter.tokenIn ||
			filter.tokenOut != (common.Address{}) && offer.Collateral != filter.tokenOut {
			continue
		}
		key := routeKey{
			adapter: offer.Adapter, tokenIn: offer.TokenToRedeem,
			tokenOut: offer.Collateral, decimals: offer.CollateralDecimals,
		}
		if known[key] || expected[key] {
			continue
		}
		if len(expected) == maxAdvertisedDiscountRoutes {
			skipped++
			continue
		}
		expected[key] = true
	}
	for key := range expected {
		adapters[key.adapter] = true
	}
	if disallowed > 0 {
		observability.Log(ctx).V(1).Info("ignore advertised discount routes whose input token policy disallows",
			"disallowed", disallowed)
	}
	if skipped > 0 {
		observability.Log(ctx).V(1).Info(
			"ignore advertised discount routes above safety cap",
			"cap", maxAdvertisedDiscountRoutes,
			"skipped", skipped,
		)
	}
	orderedAdapters := make([]common.Address, 0, len(adapters))
	for adapter := range adapters {
		orderedAdapters = append(orderedAdapters, adapter)
	}
	if len(orderedAdapters) == 0 {
		return nil, len(issues) == 0 && skipped == 0
	}
	slices.SortFunc(orderedAdapters, func(a, b common.Address) int { return a.Cmp(b) })

	routes := s.resolveAdvertisedAdapters(ctx, orderedAdapters)
	resolved := make([]liquidlane.Route, 0, len(expected))
	resolvedKeys := make(map[routeKey]bool, len(expected))
	for _, route := range routes {
		key := routeKey{
			adapter: route.Adapter, tokenIn: route.TokenIn,
			tokenOut: route.TokenOut, decimals: route.TokenOutDecimals,
		}
		if !expected[key] {
			continue
		}
		if err := s.reader.validateGasTokens([]liquidlane.Route{route}); err != nil {
			observability.Log(ctx).V(1).Info(
				"skip advertised discount route",
				"adapter", route.Adapter.Hex(),
				"tokenIn", route.TokenIn.Hex(),
				"tokenOut", route.TokenOut.Hex(),
				"error", err.Error(),
			)
			continue
		}
		resolved = append(resolved, route)
		resolvedKeys[key] = true
	}
	complete := len(issues) == 0 && skipped == 0 && len(resolvedKeys) == len(expected)
	return resolved, complete
}

func (s *Solver) resolveAdvertisedAdapters(
	ctx context.Context,
	adapters []common.Address,
) []liquidlane.Route {
	routes, err := s.reader.resolveRoutes(ctx, adapters)
	if err == nil {
		if len(adapters) > 1 {
			s.batchResolutions.Ok(ctx)
		}
		for _, adapter := range adapters {
			s.adapterResolutions.For(adapter.Hex()).Ok(ctx)
		}
		return routes
	}
	if observability.Canceled(ctx, err) {
		observability.Log(ctx).V(1).Info("advertised adapter resolution canceled", "error", err.Error())
		return nil
	}
	if len(adapters) == 1 {
		s.adapterResolutions.For(adapters[0].Hex()).Fail(ctx, err, "skip unresolved advertised discount adapter", "adapter", adapters[0].Hex())
		return nil
	}
	s.batchResolutions.Fail(ctx, err, "batch advertised adapter resolution failed; retry individually")

	var resolved []liquidlane.Route
	for _, adapter := range adapters {
		resolutions := s.adapterResolutions.For(adapter.Hex())
		adapterRoutes, err := s.reader.resolveRoutes(ctx, []common.Address{adapter})
		if err != nil {
			resolutions.Fail(ctx, err, "skip unresolved advertised discount adapter", "adapter", adapter.Hex())
			continue
		}
		resolutions.Ok(ctx)
		resolved = append(resolved, adapterRoutes...)
	}
	return mergeRoutes(resolved)
}

func (s *Solver) discountInventories(
	listed *liquiddiscounts.List,
	physical []liquidlane.Inventory,
	now time.Time,
) []liquidlane.Inventory {
	inventory, issues := liquiddiscounts.MatchInventories(listed, physical, liquiddiscounts.MatchOptions{
		Now: now, AllowsToken: s.cfg.TokenPolicy.Allows,
	})
	s.logDiscountIssues(issues)
	return inventory
}

func (s *Solver) discountFillQuotes(
	listed *liquiddiscounts.List,
	physical []liquidlane.FillQuote,
	now time.Time,
) []liquidlane.FillQuote {
	quotes, issues := liquiddiscounts.AdvertisedFillQuotes(listed, physical, liquiddiscounts.MatchOptions{
		Now: now, AllowsToken: s.cfg.TokenPolicy.Allows,
	})
	s.logDiscountIssues(issues)
	return quotes
}

func (s *Solver) resolveDiscount(
	ctx context.Context,
	selection liquiddiscounts.Selection,
	physical []liquidlane.FillQuote,
	now time.Time,
) (*liquiddiscounts.Signed, error) {
	if s.discounts == nil || s.cfg.Discounts == nil {
		return nil, errors.Errorf("discount %s cannot be resolved: discounts are not configured", selection.DiscountID.Hex())
	}
	if selection.DiscountID == (common.Hash{}) {
		return nil, errors.New("discount route cannot be resolved: discount id is zero")
	}
	requestCtx, cancel := context.WithTimeout(ctx, s.cfg.Discounts.HTTPTimeout)
	defer cancel()
	return liquiddiscounts.ResolveSelected(
		requestCtx,
		s.discounts,
		selection,
		physical,
		now.Add(s.cfg.Discounts.MinimumValidity),
	)
}

func (s *Solver) logDiscountIssues(issues []liquiddiscounts.OfferIssue) {
	for _, issue := range issues {
		s.log.V(1).Info(
			"skip invalid advertised discount", "discountId", issue.DiscountID, "error", issue.Err.Error(),
		)
	}
}

func adapterSet(adapters []common.Address) map[common.Address]bool {
	set := make(map[common.Address]bool, len(adapters))
	for _, adapter := range adapters {
		set[adapter] = true
	}
	return set
}

func mergeRoutes(groups ...[]liquidlane.Route) []liquidlane.Route {
	seen := make(map[liquidlane.RouteID]bool)
	var routes []liquidlane.Route
	for _, group := range groups {
		for _, route := range group {
			if route.ID == "" || seen[route.ID] {
				continue
			}
			seen[route.ID] = true
			routes = append(routes, route)
		}
	}
	return routes
}

func directInventoriesForAdapters(
	inventory []liquidlane.Inventory,
	adapters []common.Address,
) []liquidlane.Inventory {
	allowed := adapterSet(adapters)
	direct := make([]liquidlane.Inventory, 0, len(inventory))
	for _, item := range inventory {
		if allowed[item.Adapter] {
			direct = append(direct, item)
		}
	}
	return direct
}

func directFillQuotesForAdapters(
	quotes []liquidlane.FillQuote,
	adapters []common.Address,
) []liquidlane.FillQuote {
	allowed := adapterSet(adapters)
	direct := make([]liquidlane.FillQuote, 0, len(quotes))
	for _, quote := range quotes {
		if allowed[quote.Adapter] {
			direct = append(direct, quote)
		}
	}
	return direct
}
