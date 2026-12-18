package main

import (
	"context"
	"io"
)

// costConsentTerminal reports whether a person can answer the start question
// at in, shown on out. Tests replace it.
var costConsentTerminal = func(in io.Reader, out io.Writer) bool {
	return interactiveInput(in) && initTerminal(out)
}

// startConsent asks whether to start work whose estimate w printed, and
// reports whether to start. In a terminal it always asks, defaulting to no.
// Without one it starts only when the cost cap was given (given) or nothing
// costs money (free); otherwise it says how to start it. A nil in is no
// terminal.
func startConsent(ctx context.Context, w *initWizard, in io.Reader, given, free bool) bool {
	if in == nil || !costConsentTerminal(in, w.out) {
		if given || free {
			return true
		}
		w.say("  %s Nothing was sent: there is no terminal to ask at, so work that costs money starts only with --max-cost USD, the most it may spend.", w.bad)
		return false
	}
	prompter := newInitPrompter(ctx, in, w.out, w.style, func(line string) { w.say("%s", line) })
	defer prompter.close()
	start, err := prompter.confirm("Start?", false)
	if err != nil || !start {
		w.say("  Nothing was sent.")
		return false
	}
	return true
}
