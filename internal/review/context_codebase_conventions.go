package review

import (
	"cmp"
	"encoding/json"
	"slices"
)

// codebaseConventions are the conventions a generation codebase object
// lists, most supported first, and how many it leaves out.
type codebaseConventions struct {
	items     []codebaseConventionWire
	notListed int
}

// generationCodebaseWire is the codebase object of a generation context: the
// object the verification context copies, then the conventions. Absent, the
// conventions leave the object's bytes as the verification object's.
type generationCodebaseWire struct {
	codebaseWire
	Conventions          []codebaseConventionWire `json:"conventions,omitempty"`
	ConventionsNotListed int                      `json:"conventions_not_listed,omitempty"`
}

// codebaseConventionWire is a convention as the summary request lists it,
// without an ID.
type codebaseConventionWire struct {
	Kind     string `json:"kind"`
	Language string `json:"language"`
	Subject  string `json:"subject"`
	Value    string `json:"value"`
	Count    int    `json:"count"`
	Of       int    `json:"of,omitempty"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
}

func (c codebaseConventionWire) valid() bool {
	return validSummaryConvention(summaryConventionWire{Kind: c.Kind, Language: c.Language, Subject: c.Subject, Value: c.Value, Count: c.Count, Of: c.Of, Path: c.Path, Line: c.Line})
}

// object is the generation object of w with the conventions.
func (c codebaseConventions) object(w *codebaseWire) *generationCodebaseWire {
	if w == nil {
		return nil
	}
	return &generationCodebaseWire{codebaseWire: *w, Conventions: c.items, ConventionsNotListed: c.notListed}
}

// facts is the object the verification context copies, nil for nil.
func (w *generationCodebaseWire) facts() *codebaseWire {
	if w == nil {
		return nil
	}
	return &w.codebaseWire
}

// generationCodebaseOf is the generation object of a verification object,
// without conventions.
func generationCodebaseOf(w *codebaseWire) *generationCodebaseWire {
	return codebaseConventions{}.object(w)
}

// conventionsWithin lists the valid conventions of f, most supported first,
// at most MaxSummaryConventions, as many as fit with w in maxBytes and
// maxFields; the rest are counted as not listed. The count takes bytes too:
// when not even it fits, the object carries neither.
func (f CodebaseFacts) conventionsWithin(w *codebaseWire, maxBytes, maxFields int) codebaseConventions {
	var valid []codebaseConventionWire
	for _, c := range f.Conventions {
		value := codebaseConventionWire{Kind: c.Kind, Language: c.Language, Subject: c.Subject, Value: c.Value, Count: c.Count, Of: c.Of, Path: c.Path, Line: c.Line}
		if value.valid() {
			valid = append(valid, value)
		}
	}
	slices.SortStableFunc(valid, func(a, b codebaseConventionWire) int { return cmp.Compare(b.Count, a.Count) })
	for n := min(len(valid), MaxSummaryConventions); n >= 0; n-- {
		value := codebaseConventions{items: valid[:n:n], notListed: len(f.Conventions) - n}
		if codebaseFields(w)+conventionFields(value.items) <= maxFields && generationCodebaseBytes(value.object(w)) <= maxBytes {
			return value
		}
	}
	return codebaseConventions{}
}

// conventionFields counts the fields of conventions the secret scan reads:
// each value, and each path when there is one.
func conventionFields(conventions []codebaseConventionWire) int {
	n := len(conventions)
	for _, c := range conventions {
		if c.Path != "" {
			n++
		}
	}
	return n
}

func generationCodebaseBytes(w *generationCodebaseWire) int {
	encoded, err := json.Marshal(w)
	if err != nil {
		return maxCodebaseBytes + 1
	}
	return len(encoded)
}

// validGenerationCodebaseWire checks a recorded generation codebase object:
// the object validCodebaseWire checks, and its conventions valid, most
// supported first, within their bound and the object's byte bound.
func validGenerationCodebaseWire(w *generationCodebaseWire) bool {
	if w == nil {
		return true
	}
	if !validCodebaseWire(&w.codebaseWire) || len(w.Conventions) > MaxSummaryConventions || !validCodebaseCount(w.ConventionsNotListed) || generationCodebaseBytes(w) > maxCodebaseBytes {
		return false
	}
	for i, c := range w.Conventions {
		if !c.valid() || i > 0 && w.Conventions[i-1].Count < c.Count {
			return false
		}
	}
	return true
}

// appendGenerationCodebaseFieldReferences adds the fields
// appendCodebaseFieldReferences adds, then each convention's value and its
// path when it has one.
func appendGenerationCodebaseFieldReferences(fields []sanitizedFieldReference, w *generationCodebaseWire) []sanitizedFieldReference {
	if w == nil {
		return fields
	}
	fields = appendCodebaseFieldReferences(fields, &w.codebaseWire)
	for i := range w.Conventions {
		c := &w.Conventions[i]
		fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &c.Value})
		if c.Path != "" {
			fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &c.Path})
		}
	}
	return fields
}
