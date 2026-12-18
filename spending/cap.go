package spending

import "sync"

// Sum adds amounts of micro-USD, saturating at the largest amount.
func Sum(amounts ...uint64) uint64 {
	total := uint64(0)
	for _, amount := range amounts {
		total = min(total, ^uint64(0)-amount) + amount
	}
	return total
}

// Times multiplies an amount of micro-USD by n, saturating; n of one or less
// leaves it as it is.
func Times(amount uint64, n int) uint64 {
	if n <= 1 {
		return amount
	}
	if amount > ^uint64(0)/uint64(n) {
		return ^uint64(0)
	}
	return amount * uint64(n)
}

// Cap is a cost cap on the runs of one command: what they spent and what the
// runs in flight reserved. A run reserves its worst case before it starts and
// settles when it ends, so runs never start past the cap, also when several
// run at once. It is safe for concurrent use.
type Cap struct {
	mu      sync.Mutex
	limit   uint64
	limited bool
	spent   uint64
	held    uint64
	// estimated is set once a run settled without known usage, so spent
	// holds an upper bound.
	estimated bool
	// stop, when stops is set, is the spending past which no run starts,
	// whatever it reserves.
	stop  uint64
	stops bool
}

// NewCap returns a cap of limit micro-USD. One that is not limited refuses
// nothing and only counts.
func NewCap(limit uint64, limited bool) *Cap {
	return &Cap{limit: limit, limited: limited}
}

// CapFor is the cap of runs estimated at e: maxCost when the person gave it,
// no cap when every request goes to a route that costs nothing, and otherwise
// DefaultStop(e) plus e.LargestRunMicroUSD, which stops at DefaultStop(e): no
// run starts once spending is over it, and what runs already started
// reserved keeps the total within the cap.
func CapFor(e Estimate, maxCost uint64, given bool) *Cap {
	switch {
	case given:
		return NewCap(maxCost, true)
	case e.CostsNothing():
		return NewCap(0, false)
	}
	c := NewCap(Sum(DefaultStop(e), e.LargestRunMicroUSD), true)
	c.stop, c.stops = DefaultStop(e), true
	return c
}

// DefaultStop is the spending past which runs estimated at e start no more
// under the default cap: 1.5 times the expected cost.
func DefaultStop(e Estimate) uint64 {
	return Sum(e.ExpectedMicroUSD, e.ExpectedMicroUSD/2)
}

// Limit returns the cap, and false for a cap that refuses nothing.
func (c *Cap) Limit() (uint64, bool) {
	if c == nil {
		return 0, false
	}
	return c.limit, c.limited
}

// StopsAt returns the spending past which no run starts, and false for a cap
// without one.
func (c *Cap) StopsAt() (uint64, bool) {
	if c == nil {
		return 0, false
	}
	return c.stop, c.stops
}

// Allows reports whether amount fits the cap with what was spent and what
// runs in flight hold, and spending is not over the cap's stop.
func (c *Cap) Allows(amount uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.allows(amount)
}

func (c *Cap) allows(amount uint64) bool {
	if !c.limited {
		return true
	}
	if c.stops && c.spent > c.stop {
		return false
	}
	left := c.limit
	for _, used := range []uint64{c.spent, c.held, amount} {
		if used > left {
			return false
		}
		left -= used
	}
	return true
}

// Reserve holds amount for a run about to start, or reports false, holding
// nothing, when spent, held and amount together would pass the cap, or
// spending is over its stop.
func (c *Cap) Reserve(amount uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.allows(amount) {
		return false
	}
	c.held = Sum(c.held, amount)
	return true
}

// Settle moves what a run reserved to what it spent: actual, its settled cost
// when known, otherwise its upper bound, in which each request of unknown
// usage counts at its reservation. A run that sent nothing settles at zero.
func (c *Cap) Settle(reserved, actual uint64, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held -= min(reserved, c.held)
	c.spent = Sum(c.spent, actual)
	c.estimated = c.estimated || !known
}

// Spent returns what settled runs spent, and false when it is an upper bound
// because a run's usage was not known.
func (c *Cap) Spent() (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spent, !c.estimated
}

// Held returns what the runs in flight reserved.
func (c *Cap) Held() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}
