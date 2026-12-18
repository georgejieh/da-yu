package target

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/georgejieh/da-yu/internal/evidence"
)

func testHead(t *testing.T) evidence.RevisionIdentity {
	t.Helper()
	head, err := evidence.NewRevisionIdentity(evidence.RevisionKindGitCommit, evidence.RevisionAlgorithmSHA1, strings.Repeat("2", 40))
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func TestUnitEncodesCanonicallyAndRefusesAnythingElse(t *testing.T) {
	head := testHead(t)
	unit, err := NewUnit(head, "u1", []Range{{Path: "a.go", StartLine: 1, EndLine: 3, Part: 1, Parts: 1}, {Path: "b.go", StartLine: 1, EndLine: 9, Part: 1, Parts: 2}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := EncodeUnit(unit)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseUnit(encoded)
	if err != nil || parsed.Identity() != unit.Identity() || parsed.Head() != head || parsed.ID() != "u1" || len(parsed.Ranges()) != 2 {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
	// A spec never carries text: a field the contract does not name is
	// refused, as is any encoding but the canonical one.
	for name, payload := range map[string][]byte{
		"text field": bytes.Replace(encoded, []byte(`"parts":1}`), []byte(`"parts":1,"text":"package p"}`), 1),
		"spacing":    bytes.Replace(encoded, []byte(`,"unit_id"`), []byte(`, "unit_id"`), 1),
		"two values": append(append([]byte(nil), encoded...), encoded...),
	} {
		if bytes.Equal(payload, encoded) {
			t.Fatalf("%s: the payload did not change", name)
		}
		if _, err := ParseUnit(payload); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	many := make([]Range, 17)
	for i := range many {
		many[i] = Range{Path: string(rune('a'+i)) + ".go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}
	}
	for name, test := range map[string]struct {
		head   evidence.RevisionIdentity
		id     string
		ranges []Range
	}{
		"no range":       {head, "u1", nil},
		"17 ranges":      {head, "u1", many},
		"overlap":        {head, "u1", []Range{{Path: "a.go", StartLine: 1, EndLine: 5, Part: 1, Parts: 2}, {Path: "a.go", StartLine: 5, EndLine: 9, Part: 2, Parts: 2}}},
		"out of order":   {head, "u1", []Range{{Path: "b.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}, {Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}},
		"part past":      {head, "u1", []Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 2, Parts: 1}}},
		"leading zero":   {head, "u01", []Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}},
		"other prefix":   {head, "x1", []Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}},
		"no head":        {evidence.RevisionIdentity{}, "u1", []Range{{Path: "a.go", StartLine: 1, EndLine: 1, Part: 1, Parts: 1}}},
		"empty line set": {head, "u1", []Range{{Path: "a.go", StartLine: 3, EndLine: 2, Part: 1, Parts: 1}}},
		"parts differ":   {head, "u1", []Range{{Path: "a.go", StartLine: 1, EndLine: 4, Part: 1, Parts: 2}, {Path: "a.go", StartLine: 5, EndLine: 9, Part: 2, Parts: 3}}},
		"part repeated":  {head, "u1", []Range{{Path: "a.go", StartLine: 1, EndLine: 4, Part: 1, Parts: 2}, {Path: "a.go", StartLine: 5, EndLine: 9, Part: 1, Parts: 2}}},
		"parts reversed": {head, "u1", []Range{{Path: "a.go", StartLine: 1, EndLine: 4, Part: 2, Parts: 2}, {Path: "a.go", StartLine: 5, EndLine: 9, Part: 1, Parts: 2}}},
	} {
		if _, err := NewUnit(test.head, test.id, test.ranges); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	// Parts of one file may be split across units.
	for name, ranges := range map[string][]Range{
		"two of three": {{Path: "a.go", StartLine: 1, EndLine: 4, Part: 1, Parts: 3}, {Path: "a.go", StartLine: 9, EndLine: 12, Part: 3, Parts: 3}},
		"one of two":   {{Path: "a.go", StartLine: 5, EndLine: 9, Part: 2, Parts: 2}, {Path: "b.go", StartLine: 1, EndLine: 2, Part: 1, Parts: 1}},
	} {
		if _, err := NewUnit(head, "u2", ranges); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestSplitRangesCoversEveryLineOnce(t *testing.T) {
	var content []byte
	for i := 0; i < 40; i++ {
		content = append(content, []byte("line of text number "+strings.Repeat("x", i%7)+"\n")...)
		if i%9 == 8 {
			content = append(content, '\n')
		}
	}
	lines := bytes.Split(bytes.TrimSuffix(content, []byte("\n")), []byte("\n"))
	for _, test := range []struct {
		content  []byte
		maxBytes int
	}{
		{content, len(content)},
		{content, 200},
		{content, 64},
		{bytes.TrimSuffix(content, []byte("\n")), 100},
	} {
		ranges, err := SplitRanges("a.go", test.content, test.maxBytes, nil)
		if err != nil {
			t.Fatal(err)
		}
		next := 1
		for i, r := range ranges {
			if r.Path != "a.go" || r.StartLine != next || r.EndLine < r.StartLine || r.Part != i+1 || r.Parts != len(ranges) {
				t.Fatalf("max %d: range %d = %+v", test.maxBytes, i, r)
			}
			size := 0
			for _, line := range lines[r.StartLine-1 : r.EndLine] {
				size += len(line) + 1
			}
			if size > test.maxBytes+1 {
				t.Fatalf("max %d: range %+v holds %d bytes", test.maxBytes, r, size)
			}
			next = r.EndLine + 1
		}
		if next != len(lines)+1 {
			t.Fatalf("max %d: ranges end at line %d of %d", test.maxBytes, next-1, len(lines))
		}
		if test.maxBytes >= len(test.content) && len(ranges) != 1 {
			t.Fatalf("a file that fits was split: %+v", ranges)
		}
	}
	if _, err := SplitRanges("a.go", []byte("short\n"+strings.Repeat("y", 80)+"\n"), 40, nil); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("a line over the bound: err=%v", err)
	}
}

// With the ends of its definitions, a file splits after a definition, and
// the lines before the next one join the next part; without them it splits
// at the last blank line in reach. A definition over the bound splits at
// its last blank line in reach, else at the last line that fits.
func TestSplitRangesPrefersDefinitionBoundaries(t *testing.T) {
	first := "package p\n\n// A adds.\nfunc A() {\n\tx := 1\n\n\ty := 2\n}\n"
	second := "\n// B subtracts.\nfunc B() {\n\tz := 3\n}\n"
	content := []byte(first + second)
	type lines struct{ start, end int }
	split := func(content []byte, maxBytes int, ends []int) []lines {
		t.Helper()
		ranges, err := SplitRanges("a.go", content, maxBytes, ends)
		if err != nil {
			t.Fatal(err)
		}
		var out []lines
		for _, r := range ranges {
			out = append(out, lines{r.StartLine, r.EndLine})
		}
		return out
	}
	bound := len(first) + 3
	if got, want := split(content, bound, []int{13, 8}), []lines{{1, 8}, {9, 13}}; !slices.Equal(got, want) {
		t.Fatalf("with definitions: %v, want %v", got, want)
	}
	if got, want := split(content, bound, nil), []lines{{1, 9}, {10, 13}}; !slices.Equal(got, want) {
		t.Fatalf("without definitions: %v, want %v", got, want)
	}
	// A spans lines 3 to 8 and holds a blank line 6; the part in reach of a
	// bound inside A ends there, not at the blank line 2.
	if got, want := split(content, len("package p\n\n// A adds.\nfunc A() {\n\tx := 1\n\n\ty"), []int{8, 13}), []lines{{1, 6}, {7, 8}, {9, 13}}; !slices.Equal(got, want) {
		t.Fatalf("a definition over the bound: %v, want %v", got, want)
	}
	long := []byte("func C() {\n" + strings.Repeat("\tc()\n", 8) + "}\n")
	if got, want := split(long, 30, []int{10}), []lines{{1, 4}, {5, 10}}; !slices.Equal(got, want) {
		t.Fatalf("no blank line in reach: %v, want %v", got, want)
	}
	if _, err := SplitRanges("a.go", []byte("func D() {}\n"+strings.Repeat("d", 40)+"\n"), 30, []int{1}); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("a line over the bound: err=%v", err)
	}
}
