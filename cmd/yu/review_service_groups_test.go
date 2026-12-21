package main

import (
	"slices"
	"testing"

	"github.com/georgejieh/da-yu/localreview"
)

// The app's review carries the walkthrough's change groups, the host's Other
// changes last, and the note on what was left out.
func TestAppReviewCarriesChangeGroups(t *testing.T) {
	walk := &localreview.Walkthrough{ChangeGroups: &localreview.WalkthroughChangeGroups{
		Authority: "model_grouped_unchecked", PathsDropped: 1,
		Groups: []localreview.WalkthroughChangeGroup{
			{Title: "Guard division", Purpose: "Stops a zero divisor.", Files: []string{"a.go"}},
			{Title: "Other changes", Files: []string{"README.md"}, Other: true},
		},
	}}
	review := appReview(&reviewView{walkthrough: walk}, "base", "head")
	groups := review.ChangeGroups
	if len(groups) != 2 || groups[0].Title != "Guard division" || groups[0].Purpose != "Stops a zero divisor." || !slices.Equal(groups[0].Files, []string{"a.go"}) || groups[0].Other || !groups[1].Other || groups[1].Purpose != "" {
		t.Fatalf("change groups %+v", groups)
	}
	if review.ChangeGroupsNote != localreview.ChangeGroupsNote(walk.ChangeGroups) || review.ChangeGroupsNote == "" {
		t.Fatalf("note %q", review.ChangeGroupsNote)
	}
	dropped := appReview(&reviewView{walkthrough: &localreview.Walkthrough{ChangeGroups: &localreview.WalkthroughChangeGroups{Authority: "model_grouped_unchecked", Groups: []localreview.WalkthroughChangeGroup{}, Dropped: localreview.ChangeGroupsDroppedInvalid}}}, "base", "head")
	if len(dropped.ChangeGroups) != 0 || dropped.ChangeGroupsNote == "" {
		t.Fatalf("dropped grouping %+v, %q", dropped.ChangeGroups, dropped.ChangeGroupsNote)
	}
	if none := appReview(&reviewView{walkthrough: &localreview.Walkthrough{}}, "base", "head"); none.ChangeGroups != nil || none.ChangeGroupsNote != "" {
		t.Fatal("a review without a grouping has one")
	}
}
