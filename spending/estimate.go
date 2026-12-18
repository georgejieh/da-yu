package spending

import (
	"fmt"

	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
	"github.com/georgejieh/da-yu/internal/review"
)

// ChargesKey reports whether a route charges an API key for each request: a
// remote route other than a ChatGPT plan whose connection is keyed, naming a
// key variable. A model on this machine, the Ollama sign-in route, which
// sends no key, and a ChatGPT plan cost nothing per request.
func ChargesKey(zone provider.ProviderZone, keyed bool) bool {
	return keyed && zone != provider.ProviderZoneLocal && zone != provider.ProviderZoneSubscriptionOAuth
}

// RequestRoute is a route a model request may take, as an estimate prices
// it.
type RequestRoute struct {
	Pricing provider.RoutePricing
	// Ratio estimates the route's input tokens from the bytes it is sent.
	Ratio gateway.TokenRatio
	// Free marks a route that charges no key (ChargesKey).
	Free bool
}

// RequestSize is the input of a model request in the bytes the gateway's
// reservation counts (review.ModelRequestInputBytes): what it is expected to
// carry, and the most it may carry.
type RequestSize struct {
	Expected, Most uint64
}

// RequestCost is what one model request may cost, in micro-USD: Expected,
// and Reserved, what the gateway reserves for it before it is sent.
type RequestCost struct {
	Expected, Reserved uint64
	// PriceUnknown marks a request a route with no declared price may answer.
	PriceUnknown bool
	// Free marks a request that only routes that cost nothing answer.
	Free bool
}

// PriceRequest prices a request of size that one of routes answers, under
// the runtime policy's per-request budget. Of several routes the dearest
// counts; routes that cost nothing count zero. Expected prices the expected
// bytes at the route's ratio and a quarter of the budget's output tokens.
// Reserved is the gateway's reservation for a request of the most bytes:
// review.ModelRequestReservation priced by provider.EstimateMaximumRouteCost.
// Neither passes the budget's per-request bound, past which the gateway sends
// nothing, and a route with no declared price counts at that bound.
func PriceRequest(routes []RequestRoute, size RequestSize, budget provider.ModelCostBudget) RequestCost {
	bound := budget.MaxCostMicroUSD()
	cost := RequestCost{Free: true}
	for _, route := range routes {
		if route.Free {
			continue
		}
		cost.Free = false
		if !route.Pricing.IsKnown() {
			cost.PriceUnknown = true
			cost.Expected, cost.Reserved = bound, bound
			continue
		}
		expected, err := provider.NewModelCostBudget(route.Ratio.Estimate(size.Expected), uint64(max(budget.MaxOutputTokens()/4, 1)), bound)
		cost.Expected = max(cost.Expected, priced(route.Pricing, expected, err, bound))
		reserved, err := review.ModelRequestReservation(size.Most, budget)
		cost.Reserved = max(cost.Reserved, priced(route.Pricing, reserved, err, bound))
	}
	return cost
}

// priced is the cost of a request budget at pricing, at most bound; a budget
// past what can be priced counts at bound.
func priced(pricing provider.RoutePricing, budget provider.ModelCostBudget, err error, bound uint64) uint64 {
	if err != nil {
		return bound
	}
	estimate, err := provider.EstimateMaximumRouteCost(pricing, budget)
	if err != nil {
		return bound
	}
	return min(estimate.MaximumCostMicroUSD(), bound)
}

// Estimate is what a set of model requests may cost, before any is sent.
type Estimate struct {
	Requests int
	// Retries counts the requests that may be sent once more after an answer
	// that is not usable; only MostMicroUSD counts them.
	Retries          int
	ExpectedMicroUSD uint64
	// MostMicroUSD is every request and retry at its reservation.
	MostMicroUSD uint64
	// PriceUnknown and Costless count the requests of RequestCost.PriceUnknown
	// and RequestCost.Free.
	PriceUnknown, Costless int
	// LargestRunMicroUSD is the most one run reserves before it starts.
	LargestRunMicroUSD uint64
}

// Add counts one request of cost; retry says it may be sent once more.
func (e *Estimate) Add(cost RequestCost, retry bool) {
	e.Requests++
	e.ExpectedMicroUSD = Sum(e.ExpectedMicroUSD, cost.Expected)
	e.MostMicroUSD = Sum(e.MostMicroUSD, cost.Reserved)
	if retry {
		e.Retries++
		e.MostMicroUSD = Sum(e.MostMicroUSD, cost.Reserved)
	}
	if cost.PriceUnknown {
		e.PriceUnknown++
	}
	if cost.Free {
		e.Costless++
	}
}

// CostsNothing reports that every request goes to routes that cost nothing.
func (e Estimate) CostsNothing() bool { return e.Costless == e.Requests }

// EstimateView is an estimate as a command shows it before it asks to send
// anything.
type EstimateView struct {
	// Subject, when set, is the first line: what the requests are about.
	Subject string
	// Members names who sends the requests, such as "general review"; empty
	// leaves them out.
	Members  string
	Estimate Estimate
	// Cap is where the runs stop. Given says the person set it with CapFlag;
	// otherwise it is CapFor's default.
	Cap     *Cap
	Given   bool
	CapFlag string
}

// Lines words the view in plain sentences whose figures a person can
// check: the requests, the expected and the most cost, and the cap.
func (v EstimateView) Lines() []string {
	e := v.Estimate
	requests := fmt.Sprintf("%d model request%s", e.Requests, plural(e.Requests))
	if v.Members != "" {
		requests = fmt.Sprintf("Members: %s; %s", v.Members, requests)
	}
	if e.Retries > 0 {
		requests += fmt.Sprintf(", and up to %d more if an answer is not usable and is asked for again", e.Retries)
	}
	var lines []string
	if v.Subject != "" {
		lines = append(lines, v.Subject)
	}
	lines = append(lines, requests+".")
	limit, limited := v.Cap.Limit()
	stop := "No cost cap applies."
	if limited {
		stop = fmt.Sprintf("Stops before spending could pass %s (%s).", FormatUSD(limit), v.CapFlag)
		if !v.Given {
			stop = fmt.Sprintf("Stops starting new requests once %s is spent (1.5 times expected); requests already started can add up to %s. Set another cap with %s USD.", FormatUSD(DefaultStop(e)), FormatUSD(e.LargestRunMicroUSD), v.CapFlag)
		}
	}
	if e.CostsNothing() {
		return append(lines, "Expected cost: nothing. Every request goes to a route that costs nothing per request, such as a model on this machine or a ChatGPT plan, whose own usage limits still apply.", stop)
	}
	expected := "Expected about " + FormatUSD(e.ExpectedMicroUSD)
	if e.Costless > 0 {
		expected += fmt.Sprintf("; %d of the requests go to routes that cost nothing", e.Costless)
	}
	if e.PriceUnknown > 0 {
		expected += fmt.Sprintf("; %d may go to a route with no declared price (price unknown), each counted at the setup's per-request bound", e.PriceUnknown)
	}
	return append(lines, expected+".", fmt.Sprintf("At most %s. %s", FormatUSD(e.MostMicroUSD), stop))
}

func plural(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}
