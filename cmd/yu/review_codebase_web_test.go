package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/reviewapp"
)

// The web server estimates a codebase review, starts it once from each
// estimate, also when a new one has the same ID, and serves its record. No
// answer holds a key or a local path.
func TestTheWebServerReviewsACodebaseOncePerEstimate(t *testing.T) {
	checkout := codebaseUnitsCheckout(t)
	dir, _ := codebasePricedSetup(t, checkout)
	s := newCodebaseService(t, checkout, dir)
	page := &setupPage{t: t, checkout: s.checkout}
	page.serve(terminalBackend{checkout: s.checkout})
	read := func(answer string, value any) {
		t.Helper()
		if err := json.Unmarshal([]byte(answer), value); err != nil {
			t.Fatalf("%v: %s", err, answer)
		}
	}
	estimate := func(fresh bool) reviewapp.CodebaseEstimate {
		t.Helper()
		var job struct {
			ID     string
			Result *reviewapp.CodebaseEstimate
		}
		sent := len(s.transport.requests)
		read(page.send(http.MethodPost, "/api/codebase/estimates", map[string]any{"checks": "skip", "fresh": fresh}, http.StatusCreated), &job)
		read(page.send(http.MethodGet, "/api/codebase/estimates/"+job.ID, nil, http.StatusOK), &job)
		if job.Result == nil || job.Result.Code != 0 || job.Result.ID == "" || job.Result.Units != 3 || job.Result.Cost.CapMicroUSD == nil || len(s.transport.requests) != sent {
			t.Fatalf("estimate %+v, sent %v", job.Result, s.transport.requests[sent:])
		}
		return *job.Result
	}
	start := func(from reviewapp.CodebaseEstimate, fresh bool, want int) string {
		t.Helper()
		return page.send(http.MethodPost, "/api/reviews", map[string]any{"kind": "codebase", "checks": "skip", "fresh": fresh, "estimate_id": from.ID, "max_cost_micro_usd": *from.Cost.CapMicroUSD}, want)
	}
	// review starts the review from an estimate, waits for it to finish and
	// expects a second start to be refused.
	review := func(from reviewapp.CodebaseEstimate, fresh bool) reviewapp.Result {
		t.Helper()
		var started struct{ ID string }
		read(start(from, fresh, http.StatusCreated), &started)
		var events struct {
			Done   bool
			Result reviewapp.Result
		}
		for !events.Done {
			read(page.send(http.MethodGet, "/api/reviews/"+started.ID+"/events?from=0", nil, http.StatusOK), &events)
		}
		if events.Result.Review == nil || !events.Result.Review.Finished || events.Result.RecordID == "" {
			t.Fatalf("review %+v", events.Result)
		}
		sent := len(s.transport.requests)
		if answer := start(from, fresh, http.StatusConflict); !strings.Contains(answer, "already started a review") || len(s.transport.requests) != sent {
			t.Fatalf("repeated start %s, sent %v", answer, s.transport.requests[sent:])
		}
		return events.Result
	}
	first := review(estimate(false), false)
	if len(s.transport.requests) != 6 {
		t.Fatalf("%d requests", len(s.transport.requests))
	}
	over := estimate(true)
	review(over, true)
	again := estimate(true)
	if again.ID != over.ID {
		t.Fatalf("estimate %s, then %s", over.ID, again.ID)
	}
	review(again, true)

	fakeBriefMasker(t)
	finding := first.Review.Findings[0]
	page.send(http.MethodPost, "/api/findings/ignore", map[string]any{"key": finding.Key, "kind": "codebase", "reason": "fixture"}, http.StatusOK)
	var record reviewapp.Record
	read(page.send(http.MethodGet, "/api/history/"+first.RecordID, nil, http.StatusOK), &record)
	if record.ID != first.RecordID || len(record.Review.Findings) != len(first.Review.Findings) || !record.Review.Findings[0].Ignored || record.Review.Findings[0].IgnoreReason != "fixture" {
		t.Fatalf("record %+v", record)
	}
	var found reviewapp.FindingSearch
	read(page.send(http.MethodGet, "/api/history/findings?q="+url.QueryEscape(finding.Path), nil, http.StatusOK), &found)
	if found.Total == 0 || !slices.ContainsFunc(found.Findings, func(f reviewapp.FoundFinding) bool {
		return f.RecordID == first.RecordID && f.Identity == finding.Identity && f.Title == finding.Title
	}) {
		t.Fatalf("search %+v", found)
	}
	page.send(http.MethodGet, "/api/history/20990101T000000Z-aaaaaaaaaaaa", nil, http.StatusNotFound)

	heard := page.heard.String()
	if private := replacePath(replacePath(heard, dir, "PRIVATE"), s.checkout, "PRIVATE"); private != heard || strings.Contains(heard, remoteTestKey) {
		t.Fatalf("an answer holds a key or a local path:\n%s", private)
	}
}
