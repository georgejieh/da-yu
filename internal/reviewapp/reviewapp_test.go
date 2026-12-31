package reviewapp

import (
	"encoding/json"
	"strings"
	"testing"
)

// A record kept before the risk rating and the reading order loads without
// them and is written back without them.
func TestRecordWithoutRiskLoads(t *testing.T) {
	kept := `{"id":"20261127T091200Z-222222222222","recorded_at":"2026-11-27T09:12:00Z","review":{"status":"findings","ci":"blocked","finished":true,"base":"a","head":"b","findings":[],"cost_micro_usd":0,"cost_known":true}}`
	var record Record
	if err := json.Unmarshal([]byte(kept), &record); err != nil {
		t.Fatal(err)
	}
	if record.Review.Risk != nil || record.Review.ReadingOrder != nil || record.Review.ReadingOrderMore != 0 {
		t.Fatalf("an older record has a rating: %+v", record.Review)
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "risk") || strings.Contains(string(encoded), "reading_order") {
		t.Fatalf("the record gained fields: %s", encoded)
	}
	record.Review.Risk = &Risk{Level: "medium", Summary: "Risk: medium, because it changes CI or build files"}
	record.Review.ReadingOrder = []string{"b.go", "a.go"}
	encoded, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var again Record
	if err := json.Unmarshal(encoded, &again); err != nil || again.Review.Risk == nil || *again.Review.Risk != *record.Review.Risk || strings.Join(again.Review.ReadingOrder, ",") != "b.go,a.go" {
		t.Fatalf("the rating did not round-trip: %s", encoded)
	}
}

// A record listed without its findings still says that the repository's
// checks failed, and one kept without the count reads as none.
func TestASummaryKeepsTheRepositoryCheckFailures(t *testing.T) {
	for encoded, want := range map[string]int{
		`{"summary":"ran 1 of 1 checks","failing":2,"entries":["go test: failing: TestA"]}`: 2,
		`{"summary":"ran 1 of 1 checks","entries":["go test: failing: TestA"]}`:             0,
	} {
		var record Record
		if err := json.Unmarshal([]byte(`{"review":{"codebase":{"path":".","repository_checks":`+encoded+`}}}`), &record); err != nil {
			t.Fatal(err)
		}
		checks := record.Summary().Review.Codebase.RepositoryChecks
		if checks == nil || checks.Failing != want || checks.Summary != "ran 1 of 1 checks" || checks.Entries != nil {
			t.Errorf("checks %+v, want %d failures", checks, want)
		}
	}
}
