package review

import "testing"

// The custom checks request of a change, with its system text, and the reuse
// key of a unit no check covers are fixed.
func TestCustomChecksOfAChangeAreFixed(t *testing.T) {
	verification, _ := checkAuthoringFixture(t)
	requests, _, err := CustomChecksRequests(verification, []CustomCheckInput{
		customCheckInput("migration-names", "Each migration is numbered.", "db/1.sql", "db/2.sql"),
		{Name: "rollback", Text: "Each migration has a down step.", Sources: []CustomCheckSource{
			{Path: "db/2.sql", Change: CustomCheckAdded, Content: customCheckMigration},
			{Path: "db/3.sql", Change: CustomCheckModified, Base: "a\nb\nc\n", Content: "a\nB\n"},
			{Path: "db/4.sql", Change: CustomCheckRemoved, Content: customCheckMigration},
		}},
	})
	if err != nil || len(requests) != 1 {
		t.Fatalf("%d requests: %v", len(requests), err)
	}
	payload := requests[0].Payload()
	system, err := TrustedModelRequestInstructions(payload)
	if err != nil {
		t.Fatal(err)
	}
	if got := modelContractDigest([]byte(system + "\n" + string(payload))); got != "917d799b759da2322604f5ade2291d5cf66a02a7c4c058eab1bb8174d5ec204c" {
		t.Errorf("request: %s", got)
	}
	facts := targetFacts("u1", targetFiles())
	key, err := CodebaseUnitReuseKey(reuseTestPayload(t, "run-one", 100, facts, targetSources(t, facts.Files)), reuseTestBinding(t, "model"))
	if err != nil {
		t.Fatal(err)
	}
	if key != "ee0bc17e349ac5d89b2050785b12849d6b5b5cdefa3ffb29b689e74315cbbd56" {
		t.Errorf("reuse key: %s", key)
	}
}
