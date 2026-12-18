package localreview

import (
	"github.com/georgejieh/da-yu/codebaseplan"
	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/runtimeconfig"
	"github.com/georgejieh/da-yu/spending"
)

// CodebaseRun is the estimate of one review run of a codebase review: one
// member reviewing one unit with a finder and a checker request.
type CodebaseRun struct {
	Unit       string
	Specialist review.ContextSpecialist
	// FinderBytes and CheckerBytes are the requests' input in the bytes the
	// gateway's reservation counts.
	FinderBytes, CheckerBytes spending.RequestSize
	Finder, Checker           spending.RequestCost
}

// Reservation is what the run reserves against a cost cap before it starts:
// both requests at the gateway's reservation. An answer retry reserves its
// own when it is about to be sent.
func (r CodebaseRun) Reservation() uint64 {
	return spending.Sum(r.Finder.Reserved, r.Checker.Reserved)
}

// CodebaseEstimate is the estimate of a codebase review: its runs, in unit
// order and member order within a unit, and their total.
type CodebaseEstimate struct {
	Runs  []CodebaseRun
	Total spending.Estimate
}

// EstimateCodebase estimates the runs of members, the zero specialist for
// the general review, over every unit of plan, before anything is sent.
//
// A finder request carries its unit, the context the review adds within the
// source budget the session uses (routeContextBudget) and its system channel.
// Expected counts half of that context room as filled; a checker request
// carries the same plus review.ExpectedCandidates candidates. The most a
// request carries is the most the gateway's context ceiling lets any of its
// routes take, at the route's own ratio, and expected is never more. Generation may take any route of
// the inventory; verification the policy's verification route when it names
// one.
func EstimateCodebase(plan codebaseplan.Plan, members []review.ContextSpecialist, inventory runtimeconfig.RouteInventory, policy runtimeconfig.RuntimePolicy, tokens *gateway.TokenEstimator) (CodebaseEstimate, error) {
	if tokens == nil {
		tokens = gateway.NewTokenEstimator()
	}
	declared := policy.Budget()
	budget := routeContextBudget(inventory, declared.MaxOutputTokens(), tokens)
	keyed := map[string]bool{}
	for _, connection := range policy.Connections() {
		keyed[connection.AdapterID()] = connection.CredentialEnvironment() != ""
	}
	var finderRoutes, checkerRoutes []spending.RequestRoute
	finderMost, checkerMost := uint64(0), uint64(0)
	verifier := policy.VerificationRouteRecordIdentity()
	for _, candidate := range inventory.Candidates() {
		record := candidate.ResolvedRecord().RouteRegistryRecord()
		declaration := record.RouteCandidateDeclaration()
		capability := declaration.RouteCapabilityDeclaration()
		reference := capability.RouteReference()
		ratio := tokens.Ratio(reference)
		route := spending.RequestRoute{Pricing: declaration.RoutePricing(), Ratio: ratio, Free: !spending.ChargesKey(reference.Zone(), keyed[reference.AdapterID()])}
		most := ratio.BytesFor(uint64(gateway.ContextCeiling(capability.ModelCapabilities().MaxContextTokens(), declared.MaxOutputTokens())))
		finderRoutes, finderMost = append(finderRoutes, route), max(finderMost, most)
		if verifier == "" || record.Identity() == verifier {
			checkerRoutes, checkerMost = append(checkerRoutes, route), max(checkerMost, most)
		}
	}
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
				FinderBytes:  spending.RequestSize{Expected: min(review.ModelRequestFramedBytes(expected, finderSystem), finderMost), Most: finderMost},
				CheckerBytes: spending.RequestSize{Expected: min(review.ModelRequestFramedBytes(expected+review.CandidateAllowanceBytes(review.ExpectedCandidates), checkerSystem), checkerMost), Most: checkerMost},
			}
			run.Finder = spending.PriceRequest(finderRoutes, run.FinderBytes, declared)
			run.Checker = spending.PriceRequest(checkerRoutes, run.CheckerBytes, declared)
			estimate.Total.Add(run.Finder, true)
			estimate.Total.Add(run.Checker, true)
			estimate.Total.LargestRunMicroUSD = max(estimate.Total.LargestRunMicroUSD, run.Reservation())
			estimate.Runs = append(estimate.Runs, run)
		}
	}
	return estimate, nil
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
