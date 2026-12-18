package localreview

import "testing"

// A finder request takes the route the policy pins, so the estimate counts
// no other route.
func TestEstimateFinderRoutesFollowsThePin(t *testing.T) {
	f := newRmModelFixture(t, rmModelFixtureOptions{})
	o := rmOptions(t, f, rmNewClock())
	if _, pinned := o.Policy.Ranking().PinnedRoute(); !pinned || len(o.Inventory.Candidates()) < 2 {
		t.Fatal("the fixture pins no route or has a single route")
	}
	if routes := EstimateFinderRoutes(o.Inventory, o.Policy, nil); len(routes.Routes) != 1 {
		t.Fatalf("routes = %d, want the pinned one", len(routes.Routes))
	}
}
