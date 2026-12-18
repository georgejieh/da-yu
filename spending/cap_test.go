package spending

import (
	"strings"
	"sync"
	"testing"

	"github.com/georgejieh/da-yu/internal/gateway"
	"github.com/georgejieh/da-yu/internal/provider"
)

func TestSumAndTimesSaturate(t *testing.T) {
	top := ^uint64(0)
	if Sum(1, 2, 3) != 6 || Sum(top, 1) != top || Sum(top-1, 1, 5) != top || Sum() != 0 {
		t.Fatal("Sum does not add or saturate")
	}
	if Times(5, 0) != 5 || Times(5, 1) != 5 || Times(5, 3) != 15 || Times(top/2+1, 2) != top {
		t.Fatal("Times does not multiply or saturate")
	}
}

// A cap counts what settled runs spent and what runs in flight hold, and
// refuses a reservation that would pass it.
func TestCapReservesAndSettles(t *testing.T) {
	c := NewCap(1_000, true)
	if !c.Reserve(600) || c.Reserve(500) || c.Held() != 600 {
		t.Fatalf("held %d after a reservation over the cap", c.Held())
	}
	if !c.Allows(400) || c.Allows(401) {
		t.Fatal("Allows does not count what is held")
	}
	c.Settle(600, 250, true)
	if spent, exact := c.Spent(); spent != 250 || !exact || c.Held() != 0 {
		t.Fatalf("spent %d exact %v held %d", spent, exact, c.Held())
	}
	if !c.Reserve(750) || c.Reserve(1) {
		t.Fatal("a reservation to exactly the cap is refused, or one past it allowed")
	}
	// Unknown usage settles at the upper bound and makes the spend an upper
	// bound.
	c.Settle(750, 750, false)
	if spent, exact := c.Spent(); spent != 1_000 || exact || c.Allows(1) || !c.Allows(0) {
		t.Fatalf("spent %d exact %v", spent, exact)
	}
	if !NewCap(0, false).Reserve(^uint64(0)) || NewCap(0, true).Reserve(1) || !NewCap(0, true).Reserve(0) {
		t.Fatal("an unlimited cap refused, or a zero cap allowed a cost")
	}
	if !NewCap(^uint64(0), true).Reserve(^uint64(0)) {
		t.Fatal("a reservation equal to the largest cap was refused")
	}
}

func TestCapIsSafeForConcurrentRuns(t *testing.T) {
	c := NewCap(100, true)
	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := 0
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c.Reserve(10) {
				mu.Lock()
				granted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if granted != 10 || c.Held() != 100 {
		t.Fatalf("%d reservations granted, %d held", granted, c.Held())
	}
}

// Without a given cap, the cap is 1.5 times expected plus the largest run:
// the largest run starts at spending of exactly 1.5 times expected and not
// above, and nothing more starts once it holds its reservation there.
func TestCapForStopsAtOneAndAHalfTimesExpectedPlusOneRun(t *testing.T) {
	priced := Estimate{Requests: 2, ExpectedMicroUSD: 1_001, LargestRunMicroUSD: 400}
	if stop := DefaultStop(priced); stop != 1_501 {
		t.Fatalf("stop %d", stop)
	}
	atStop := CapFor(priced, 0, false)
	if limit, limited := atStop.Limit(); !limited || limit != 1_901 {
		t.Fatalf("default cap %d %v", limit, limited)
	}
	pastStop := CapFor(priced, 0, false)
	if !atStop.Reserve(400) || !pastStop.Reserve(400) {
		t.Fatal("the first run did not start")
	}
	atStop.Settle(400, 1_501, true)
	pastStop.Settle(400, 1_502, true)
	if !atStop.Reserve(400) || pastStop.Allows(400) {
		t.Fatal("a run did not start at 1.5 times expected, or started past it")
	}
	if atStop.Allows(1) {
		t.Fatal("a request started past the cap of 1.5 times expected plus one run")
	}
	if limit, limited := CapFor(priced, 7, true).Limit(); !limited || limit != 7 {
		t.Fatalf("given cap %d %v", limit, limited)
	}
	if _, limited := CapFor(Estimate{Requests: 2, Costless: 2}, 0, false).Limit(); limited {
		t.Fatal("a review that costs nothing got a cap")
	}
	top := ^uint64(0)
	for _, e := range []Estimate{{Requests: 1, ExpectedMicroUSD: top}, {Requests: 1, ExpectedMicroUSD: top / 2, LargestRunMicroUSD: top / 2}, {Requests: 1, ExpectedMicroUSD: 2, LargestRunMicroUSD: top}} {
		if limit, _ := CapFor(e, 0, false).Limit(); limit != top {
			t.Fatalf("the default cap of %+v wrapped to %d", e, limit)
		}
	}
}

// The default cap's stop does not rest on every run reserving the same
// amount: a run smaller than the largest does not start once spending is over
// the stop, though the cap would hold it. A given cap has no stop.
func TestCapForStopsSmallerRunsPastItsStop(t *testing.T) {
	priced := Estimate{Requests: 2, ExpectedMicroUSD: 1_000, LargestRunMicroUSD: 400}
	c := CapFor(priced, 0, false)
	if stop, stops := c.StopsAt(); !stops || stop != 1_500 {
		t.Fatalf("stop %d %v", stop, stops)
	}
	if !c.Reserve(400) {
		t.Fatal("the first run did not start")
	}
	c.Settle(400, 1_500, true)
	if !c.Allows(10) {
		t.Fatal("a small run did not start at the stop")
	}
	if !c.Reserve(10) {
		t.Fatal("a small run was refused at the stop")
	}
	c.Settle(10, 1, true)
	if c.Allows(10) || c.Reserve(10) || c.Held() != 0 {
		t.Fatalf("a run smaller than the largest started past the stop: held %d", c.Held())
	}
	given := CapFor(priced, 1_000_000, true)
	if _, stops := given.StopsAt(); stops || !given.Reserve(1_600) || !given.Allows(10) {
		t.Fatal("a given cap stops before its limit")
	}
}

func estimateTestBudget(t *testing.T, bound uint64) provider.ModelCostBudget {
	t.Helper()
	budget, err := provider.NewModelCostBudget(0, 8_192, bound)
	if err != nil {
		t.Fatal(err)
	}
	return budget
}

// A known price is priced at the route's ratio for expected and at the
// gateway's reservation, one token a byte, for the most.
func TestPriceRequestPricesTheReservation(t *testing.T) {
	pricing, err := provider.NewRoutePricing(1_000_000, 2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	route := RequestRoute{Pricing: pricing, Ratio: gateway.DefaultTokenRatio()}
	cost := PriceRequest([]RequestRoute{route}, RequestSize{Expected: 40_000, Most: 128_000}, estimateTestBudget(t, 1_000_000))
	// 20,000 input tokens and 2,048 output tokens; 128,000 and 8,192.
	if cost.Expected != 20_000+4_096 || cost.Reserved != 128_000+16_384 || cost.PriceUnknown || cost.Free {
		t.Fatalf("%+v", cost)
	}
	if bounded := PriceRequest([]RequestRoute{route}, RequestSize{Expected: 40_000, Most: 128_000}, estimateTestBudget(t, 50_000)); bounded.Reserved != 50_000 || bounded.Expected != 24_096 {
		t.Fatalf("the per-request bound was passed: %+v", bounded)
	}
}

// A route with no declared price counts at the per-request bound and is
// marked; a route that costs nothing counts zero.
func TestPriceRequestCountsUnknownAndFreeRoutes(t *testing.T) {
	budget := estimateTestBudget(t, 300_000)
	unknown := PriceRequest([]RequestRoute{{Pricing: provider.NewUnknownRoutePricing(), Ratio: gateway.DefaultTokenRatio()}}, RequestSize{Expected: 10, Most: 20}, budget)
	if unknown.Expected != 300_000 || unknown.Reserved != 300_000 || !unknown.PriceUnknown || unknown.Free {
		t.Fatalf("unknown price: %+v", unknown)
	}
	free := PriceRequest([]RequestRoute{{Pricing: provider.NewUnknownRoutePricing(), Free: true}}, RequestSize{Expected: 10, Most: 20}, budget)
	if free != (RequestCost{Free: true}) {
		t.Fatalf("free route: %+v", free)
	}
	var e Estimate
	e.Add(unknown, true)
	e.Add(free, false)
	e.LargestRunMicroUSD = unknown.Reserved
	if e.Requests != 2 || e.Retries != 1 || e.ExpectedMicroUSD != 300_000 || e.MostMicroUSD != 600_000 || e.PriceUnknown != 1 || e.Costless != 1 || e.CostsNothing() {
		t.Fatalf("%+v", e)
	}
	lines := strings.Join(EstimateView{Subject: "Subject.", Members: "general review", Estimate: e, Cap: CapFor(e, 0, false), CapFlag: "--max-cost"}.Lines(), "\n")
	for _, want := range []string{"Subject.", "Members: general review; 2 model requests, and up to 1 more if an answer is not usable", "Expected about $0.30; 1 of the requests go to routes that cost nothing; 1 may go to a route with no declared price (price unknown)", "At most $0.60. Stops starting new requests once $0.45 is spent (1.5 times expected); requests already started can add up to $0.30. Set another cap with --max-cost USD."} {
		if !strings.Contains(lines, want) {
			t.Fatalf("lines lack %q:\n%s", want, lines)
		}
	}
	if lines := (EstimateView{Estimate: e, Cap: CapFor(e, 0, false), CapFlag: "--max-cost"}).Lines(); lines[0] != "2 model requests, and up to 1 more if an answer is not usable and is asked for again." {
		t.Fatalf("without members: %q", lines[0])
	}
}

func TestEstimateLinesOfWorkThatCostsNothing(t *testing.T) {
	var e Estimate
	e.Add(RequestCost{Free: true}, true)
	e.Add(RequestCost{Free: true}, true)
	lines := strings.Join(EstimateView{Members: "general review", Estimate: e, Cap: CapFor(e, 0, false), CapFlag: "--max-cost"}.Lines(), "\n")
	for _, want := range []string{"Expected cost: nothing.", "No cost cap applies."} {
		if !strings.Contains(lines, want) {
			t.Fatalf("lines lack %q:\n%s", want, lines)
		}
	}
	if strings.Contains(lines, "\u2014") || strings.Contains(lines, "At most") {
		t.Fatalf("lines:\n%s", lines)
	}
	given := strings.Join(EstimateView{Members: "general review", Estimate: e, Cap: CapFor(e, 2_000_000, true), Given: true, CapFlag: "--max-cost"}.Lines(), "\n")
	if !strings.Contains(given, "Stops before spending could pass $2.00 (--max-cost).") {
		t.Fatalf("given cap:\n%s", given)
	}
}
