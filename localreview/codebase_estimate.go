package localreview

import (
	"slices"

	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/runtimeconfig"
	"github.com/georgejieh/da-yu/spending"
)

// CodebaseRun is the estimate of one review run of a codebase review: one
// member reviewing one unit with a finder and a checker request and, for the
// general review, the requests that ask the checker the custom checks that
// cover the unit.
type CodebaseRun struct {
	Unit       string
	Specialist review.ContextSpecialist
	// FinderBytes and CheckerBytes are the requests' input in the bytes the
	// gateway's reservation counts.
	FinderBytes, CheckerBytes spending.RequestSize
	Finder, Checker           spending.RequestCost
	CustomChecks              []spending.RequestCost
}

// Reservation is what the run reserves against a cost cap before it starts:
// its requests at the gateway's reservation. An answer retry reserves its
// own when it is about to be sent.
func (r CodebaseRun) Reservation() uint64 {
	reserved := spending.Sum(r.Finder.Reserved, r.Checker.Reserved)
	for _, request := range r.CustomChecks {
		reserved = spending.Sum(reserved, request.Reserved)
	}
	return reserved
}

// CodebaseEstimate is the estimate of a codebase review: its runs, in unit
// order and member order within a unit, and their total.
type CodebaseEstimate struct {
	Runs  []CodebaseRun
	Total spending.Estimate
}

// EstimateCodebase estimates the runs of members, the zero specialist for
// the general review, over every unit of plan, before anything is sent. The
// general review also asks the checker checks, in requests that carry a
// unit's ranges the checks cover.
//
// A finder request carries its unit, the context the review adds within the
// source budget the session uses (routeContextBudget) and its system channel.
// Expected counts half of that context room as filled; a checker request
// carries the same plus review.ExpectedCandidates candidates. The most a
// request carries is the most the gateway's context ceiling lets any of its
// routes take, at the route's own ratio, and expected is never more.
// Generation takes the route the policy pins, or any route of the inventory
// when it pins none; verification the policy's verification route when it
// names one.
func EstimateCodebase(plan codebaseplan.Plan, members []review.ContextSpecialist, checks []CustomCheckConfig, inventory runtimeconfig.RouteInventory, policy runtimeconfig.RuntimePolicy, tokens *gateway.TokenEstimator) (CodebaseEstimate, error) {
	if tokens == nil {
		tokens = gateway.NewTokenEstimator()
	}
	declared := policy.Budget()
	budget := routeContextBudget(inventory, declared.MaxOutputTokens(), tokens)
	finder, checker := estimateRoutes(inventory, policy, tokens)
	room := uint64(budget.MaxSourceBytes())
	var estimate CodebaseEstimate
	for _, unit := range plan.Units {
		source := uint64(unit.Bytes)
		expected := source + (room-min(room, source))/2
		for _, specialist := range members {
			finderSystem, checkerSystem, err := review.TargetSystemChannelBytes(specialist)
			if err != nil {
				return CodebaseEstimate{}, err
			}
			run := CodebaseRun{Unit: unit.ID, Specialist: specialist,
				FinderBytes:  spending.RequestSize{Expected: min(review.ModelRequestFramedBytes(expected, finderSystem), finder.Most), Most: finder.Most},
				CheckerBytes: spending.RequestSize{Expected: min(review.ModelRequestFramedBytes(expected+review.CandidateAllowanceBytes(review.ExpectedCandidates), checkerSystem), checker.Most), Most: checker.Most},
			}
			run.Finder = spending.PriceRequest(finder.Routes, run.FinderBytes, declared)
			run.Checker = spending.PriceRequest(checker.Routes, run.CheckerBytes, declared)
			estimate.Total.Add(run.Finder, true)
			estimate.Total.Add(run.Checker, true)
			if specialist.IsZero() {
				sizes, err := customCheckRequestSizes(unit, checks, checker.Most)
				if err != nil {
					return CodebaseEstimate{}, err
				}
				for _, size := range sizes {
					cost := spending.PriceRequest(checker.Routes, size, declared)
					run.CustomChecks = append(run.CustomChecks, cost)
					estimate.Total.Add(cost, true)
				}
			}
			estimate.Total.LargestRunMicroUSD = max(estimate.Total.LargestRunMicroUSD, run.Reservation())
			estimate.Runs = append(estimate.Runs, run)
		}
	}
	return estimate, nil
}

// customCheckRequestSizes are the sizes of the requests that ask about the
// checks that cover unit, of at most most bytes each. A unit's ranges always
// fit one request, so only the number of checks splits them.
func customCheckRequestSizes(unit codebaseplan.Unit, checks []CustomCheckConfig, most uint64) ([]spending.RequestSize, error) {
	system, err := review.TargetCustomChecksSystemChannelBytes()
	if err != nil {
		return nil, err
	}
	var sizes []spending.RequestSize
	for asked := range slices.Chunk(MatchingCustomChecks(checks, unit.Paths()), review.MaxCustomChecksPerRequest) {
		payload := uint64(0)
		for _, check := range asked {
			payload += uint64(len(check.Text))
		}
		for _, r := range unit.Ranges {
			if len(MatchingCustomChecks(asked, []string{r.Path})) > 0 {
				payload += uint64(r.Bytes)
			}
		}
		sizes = append(sizes, spending.RequestSize{Expected: min(review.ModelRequestFramedBytes(payload, system), most), Most: most})
	}
	return sizes, nil
}

// EstimatedRoutes are the routes a request may take, as an estimate prices
// them, and the fewest and the most input bytes the gateway's context
// ceiling lets one of them take, at the route's own ratio; both are zero
// without a route.
type EstimatedRoutes struct {
	Routes      []spending.RequestRoute
	Least, Most uint64
}

// EstimateFinderRoutes returns the routes a finder request may take: the
// route the policy pins, or any route of the inventory when it pins none.
func EstimateFinderRoutes(inventory runtimeconfig.RouteInventory, policy runtimeconfig.RuntimePolicy, tokens *gateway.TokenEstimator) EstimatedRoutes {
	if tokens == nil {
		tokens = gateway.NewTokenEstimator()
	}
	finder, _ := estimateRoutes(inventory, policy, tokens)
	return finder
}

// estimateRoutes returns the routes of a finder request, the route the
// policy pins or else any route of the inventory, and of a checker request,
// the policy's verification route when it names one.
func estimateRoutes(inventory runtimeconfig.RouteInventory, policy runtimeconfig.RuntimePolicy, tokens *gateway.TokenEstimator) (finder, checker EstimatedRoutes) {
	declared := policy.Budget()
	keyed := map[string]bool{}
	for _, connection := range policy.Connections() {
		keyed[connection.AdapterID()] = connection.CredentialEnvironment() != ""
	}
	add := func(routes *EstimatedRoutes, route spending.RequestRoute, bytes uint64) {
		if len(routes.Routes) == 0 || bytes < routes.Least {
			routes.Least = bytes
		}
		routes.Routes, routes.Most = append(routes.Routes, route), max(routes.Most, bytes)
	}
	verifier := policy.VerificationRouteRecordIdentity()
	pin, pinned := policy.Ranking().PinnedRoute()
	for _, candidate := range inventory.Candidates() {
		record := candidate.ResolvedRecord().RouteRegistryRecord()
		declaration := record.RouteCandidateDeclaration()
		capability := declaration.RouteCapabilityDeclaration()
		reference := capability.RouteReference()
		ratio := tokens.Ratio(reference)
		route := spending.RequestRoute{Pricing: declaration.RoutePricing(), Ratio: ratio, Free: !spending.ChargesKey(reference.Zone(), keyed[reference.AdapterID()])}
		most := ratio.BytesFor(uint64(gateway.ContextCeiling(capability.ModelCapabilities().MaxContextTokens(), declared.MaxOutputTokens())))
		if !pinned || reference == pin {
			add(&finder, route, most)
		}
		if verifier == "" || record.Identity() == verifier {
			add(&checker, route, most)
		}
	}
	return finder, checker
}

// CodebaseMembers words the members of a codebase review for its estimate:
// "general review", or "security specialist" for a specialist's profile.
func CodebaseMembers(members []review.ContextSpecialist) string {
	words := ""
	for index, specialist := range members {
		if index > 0 {
			words += ", "
		}
		if specialist.IsZero() {
			words += "general review"
		} else {
			words += displayText(specialist.ProfileID(), 80) + " specialist"
		}
	}
	return words
}
