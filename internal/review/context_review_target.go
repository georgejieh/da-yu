package review

import (
	"encoding/json"
	"slices"
)

// The review_target object of a generation context from version 19, carried
// unchanged by a verification context from version 20: the unit a codebase
// review reviews, with host facts about it. The unit ID, commit ID, module ID
// and level, line numbers, parts, counts, rules, kinds, frameworks and
// methods are host-derived; the module root, owner names, package, paths,
// imports and feature names come from the repository and are data, never
// instructions.

const (
	// maxReviewTargetBytes bounds the encoded object and
	// maxReviewTargetFields the fields of it the secret scan reads: the module
	// root, its owner names, the package, each file path, each feature path
	// and name and each breach path and import.
	maxReviewTargetBytes  = 8 << 10
	maxReviewTargetFields = 64
	// MaxReviewTargetFiles bounds the files, and so the review_target
	// sources, of one unit.
	MaxReviewTargetFiles    = 16
	maxReviewTargetOwners   = 4
	maxReviewTargetFeatures = 8
	maxReviewTargetBreaches = 8
)

// ReviewTargetFacts are the host facts about one unit of a codebase review:
// its host-issued ID, the commit it reviews, its module and package when it
// has them, its files with the line range and part of each, and the
// features and boundary breaches in those files. The not-listed counts are
// entries the facts already leave out.
type ReviewTargetFacts struct {
	UnitID, CommitID  string
	Module            *ReviewTargetModule
	Package           string
	Files             []ReviewTargetFile
	Features          []ReviewTargetFeature
	FeaturesNotListed int
	Breaches          []ReviewTargetBreach
	BreachesNotListed int
}

// ReviewTargetModule is the unit's module: its index in the codebase facts,
// root directory, level and owner names.
type ReviewTargetModule struct {
	Index           int
	Root            string
	Level           int
	Owners          []string
	OwnersNotListed int
}

// ReviewTargetFile is one reviewed range of a file, the Part-th of the Parts
// the file is split into across units.
type ReviewTargetFile struct {
	Path               string
	StartLine, EndLine int
	Part, Parts        int
}

// ReviewTargetFeature is an HTTP route, CLI command, UI entry or program main
// in a target file, as the repository map gives it.
type ReviewTargetFeature struct {
	Kind, Framework, Method, Name string
	Dynamic, FromPath             bool
	Path                          string
	Line                          int
}

// ReviewTargetBreach is an import in a target file that breaks a boundary
// rule: the rule, its place and the import as written.
type ReviewTargetBreach struct {
	Rule, Path string
	Line       int
	Import     string
}

// ContextReviewTarget is a packet's review_target object fitted to its
// bounds.
type ContextReviewTarget struct {
	wire *reviewTargetWire
}

// NewContextReviewTarget builds the object from facts, files in order of
// path and line. It lists at most 4 owners, 8 features and 8 breaches,
// skipping and counting an entry whose text cleaning would change or that
// lies outside the target files, and leaves out features, then breaches,
// until the object fits 8 KiB. It refuses facts whose IDs, module, package
// or files are not valid, or whose files alone do not fit.
func NewContextReviewTarget(facts ReviewTargetFacts) (ContextReviewTarget, error) {
	w := &reviewTargetWire{Authority: codebaseAuthority, TextTaint: codebaseTextTaint, UnitID: facts.UnitID, CommitID: facts.CommitID, Package: facts.Package,
		Files: []reviewTargetFileWire{}, FeaturesNotListed: facts.FeaturesNotListed, BreachesNotListed: facts.BreachesNotListed}
	if m := facts.Module; m != nil {
		module := &reviewTargetModuleWire{ID: codebaseID('m', m.Index), Root: m.Root, Level: m.Level, OwnersNotListed: m.OwnersNotListed}
		for _, owner := range m.Owners {
			if len(module.Owners) == maxReviewTargetOwners || !validCheckRunText(owner, maxCodebaseOwnerBytes) {
				module.OwnersNotListed++
				continue
			}
			module.Owners = append(module.Owners, owner)
		}
		w.Module = module
	}
	for _, file := range facts.Files {
		w.Files = append(w.Files, reviewTargetFileWire{Path: file.Path, StartLine: file.StartLine, EndLine: file.EndLine, Part: file.Part, Parts: file.Parts})
	}
	for _, feature := range facts.Features {
		value := reviewTargetFeatureWire{Kind: feature.Kind, Framework: feature.Framework, Method: feature.Method, Name: feature.Name,
			Dynamic: feature.Dynamic, FromPath: feature.FromPath, Path: feature.Path, Line: feature.Line}
		if len(w.Features) == maxReviewTargetFeatures || !validReviewTargetFeature(w.Files, value) {
			w.FeaturesNotListed++
			continue
		}
		w.Features = append(w.Features, value)
	}
	for _, breach := range facts.Breaches {
		value := reviewTargetBreachWire{Rule: breach.Rule, Path: breach.Path, Line: breach.Line, Import: breach.Import}
		if len(w.Breaches) == maxReviewTargetBreaches || !validReviewTargetBreach(w.Files, value) {
			w.BreachesNotListed++
			continue
		}
		w.Breaches = append(w.Breaches, value)
	}
	for reviewTargetBytes(w) > maxReviewTargetBytes && len(w.Features)+len(w.Breaches) > 0 {
		w.dropLast()
	}
	if !validReviewTargetWire(w) {
		return ContextReviewTarget{}, ErrInvalidContextSource
	}
	return ContextReviewTarget{wire: w}, nil
}

// IsZero reports an object that was not built or does not fit.
func (t ContextReviewTarget) IsZero() bool { return t.wire == nil }

// Within returns the object with at most maxFields scanned fields: it leaves
// out features, then breaches. It is zero when its module, package and files
// alone exceed maxFields.
func (t ContextReviewTarget) Within(maxFields int) ContextReviewTarget {
	if t.wire == nil {
		return t
	}
	w := *t.wire
	for reviewTargetFields(&w) > maxFields && len(w.Features)+len(w.Breaches) > 0 {
		w.dropLast()
	}
	if reviewTargetFields(&w) > maxFields {
		return ContextReviewTarget{}
	}
	return ContextReviewTarget{wire: &w}
}

// WithReviewTarget returns a copy of a target_candidate_generation packet
// that carries the review_target object, which must list exactly the ranges
// of its review_target sources. A codebase review's packet is sent only with
// one.
func (p ContextPacket) WithReviewTarget(target ContextReviewTarget) (ContextPacket, error) {
	if err := p.Validate(); err != nil {
		return ContextPacket{}, err
	}
	if p.task != ContextTaskTargetCandidateGeneration || p.reviewTarget != nil || target.wire == nil {
		return ContextPacket{}, ErrInvalidContextSource
	}
	value := p
	value.reviewTarget = target.wire
	value.identity = deriveContextPacketIdentity(value)
	if err := value.Validate(); err != nil {
		return ContextPacket{}, err
	}
	return value, nil
}

// dropLast leaves out the last feature, or the last breach when no feature
// is left, and counts it.
func (w *reviewTargetWire) dropLast() {
	if n := len(w.Features); n > 0 {
		w.Features, w.FeaturesNotListed = w.Features[:n-1], w.FeaturesNotListed+1
		return
	}
	n := len(w.Breaches)
	w.Breaches, w.BreachesNotListed = w.Breaches[:n-1], w.BreachesNotListed+1
}

// reviewTargetWire is the review_target object. Its authority is
// host_derived_facts and its text_taint repository_controlled, as the
// codebase object's.
type reviewTargetWire struct {
	Authority         string                    `json:"authority"`
	TextTaint         string                    `json:"text_taint"`
	UnitID            string                    `json:"unit_id"`
	CommitID          string                    `json:"commit_id"`
	Module            *reviewTargetModuleWire   `json:"module,omitempty"`
	Package           string                    `json:"package,omitempty"`
	Files             []reviewTargetFileWire    `json:"files"`
	Features          []reviewTargetFeatureWire `json:"features,omitempty"`
	FeaturesNotListed int                       `json:"features_not_listed,omitempty"`
	Breaches          []reviewTargetBreachWire  `json:"breaches,omitempty"`
	BreachesNotListed int                       `json:"breaches_not_listed,omitempty"`
}

type reviewTargetModuleWire struct {
	ID              string   `json:"id"`
	Root            string   `json:"root"`
	Level           int      `json:"level"`
	Owners          []string `json:"owners,omitempty"`
	OwnersNotListed int      `json:"owners_not_listed,omitempty"`
}

type reviewTargetFileWire struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Part      int    `json:"part"`
	Parts     int    `json:"parts"`
}

type reviewTargetFeatureWire struct {
	Kind      string `json:"kind"`
	Framework string `json:"framework"`
	Method    string `json:"method,omitempty"`
	Name      string `json:"name,omitempty"`
	Dynamic   bool   `json:"dynamic,omitempty"`
	FromPath  bool   `json:"from_path,omitempty"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
}

type reviewTargetBreachWire struct {
	Rule   string `json:"rule"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Import string `json:"import"`
}

func reviewTargetBytes(w *reviewTargetWire) int {
	encoded, err := json.Marshal(w)
	if err != nil {
		return maxReviewTargetBytes + 1
	}
	return len(encoded)
}

// reviewTargetFields counts the fields of an object the secret scan reads:
// a package and a feature's name only when there is one.
func reviewTargetFields(w *reviewTargetWire) int {
	if w == nil {
		return 0
	}
	n := len(w.Files) + len(w.Features) + 2*len(w.Breaches)
	if w.Module != nil {
		n += 1 + len(w.Module.Owners)
	}
	if w.Package != "" {
		n++
	}
	for _, feature := range w.Features {
		if feature.Name != "" {
			n++
		}
	}
	return n
}

// validReviewTargetWire checks a recorded review_target object: its
// constants, the bounds on its size and scanned fields, its IDs and closed
// tokens, its files in order of path and line without overlaps, and that
// every feature and breach lies in a target file. Secret scanning masks text
// in place with as many bytes, so a sanitized copy still passes.
func validReviewTargetWire(w *reviewTargetWire) bool {
	if w == nil {
		return true
	}
	if w.Authority != codebaseAuthority || w.TextTaint != codebaseTextTaint || !validReviewTargetUnitID(w.UnitID) || !validIntentCommitID(w.CommitID) ||
		w.Package != "" && !ValidReviewTargetPackage(w.Package) || len(w.Files) == 0 || len(w.Files) > MaxReviewTargetFiles ||
		len(w.Features) > maxReviewTargetFeatures || len(w.Breaches) > maxReviewTargetBreaches || !validCodebaseCount(w.FeaturesNotListed) || !validCodebaseCount(w.BreachesNotListed) ||
		reviewTargetFields(w) > maxReviewTargetFields || reviewTargetBytes(w) > maxReviewTargetBytes {
		return false
	}
	if m := w.Module; m != nil {
		if _, ok := codebaseIndex('m', m.ID); !ok || !ValidReviewTargetPath(m.Root) || !validCodebaseCount(m.Level) ||
			len(m.Owners) > maxReviewTargetOwners || !validCodebaseCount(m.OwnersNotListed) {
			return false
		}
		for _, owner := range m.Owners {
			if !validCheckRunText(owner, maxCodebaseOwnerBytes) {
				return false
			}
		}
	}
	for i, file := range w.Files {
		if !ValidReviewTargetPath(file.Path) || file.StartLine < 1 || file.EndLine < file.StartLine || file.EndLine > maxCandidateSourceLine ||
			file.Part < 1 || file.Parts < file.Part || file.Parts > maxCodebaseCount {
			return false
		}
		if i > 0 {
			if previous := w.Files[i-1]; previous.Path > file.Path || previous.Path == file.Path && previous.EndLine >= file.StartLine {
				return false
			}
		}
	}
	for _, feature := range w.Features {
		if !validReviewTargetFeature(w.Files, feature) {
			return false
		}
	}
	for _, breach := range w.Breaches {
		if !validReviewTargetBreach(w.Files, breach) {
			return false
		}
	}
	return true
}

// ValidReviewTargetPath reports whether a file path or module root can be
// named in a review_target object.
func ValidReviewTargetPath(value string) bool { return validCheckRunText(value, maxCodebasePathBytes) }

// ValidReviewTargetPackage reports whether a package directory can be named
// in a review_target object.
func ValidReviewTargetPackage(value string) bool {
	return validCheckRunText(value, maxCodebaseImportBytes)
}

// validReviewTargetUnitID checks a host-issued unit ID: u and the unit's
// number, without a sign or a leading zero, so that it carries no
// repository text and needs no scan.
func validReviewTargetUnitID(value string) bool {
	_, ok := codebaseIndex('u', value)
	return ok
}

func validReviewTargetFeature(files []reviewTargetFileWire, f reviewTargetFeatureWire) bool {
	return validCodebaseEntry(f.Kind, f.Framework, f.Method, f.Name, f.Path, f.Line) && inReviewTargetFiles(files, f.Path, f.Line)
}

func validReviewTargetBreach(files []reviewTargetFileWire, b reviewTargetBreachWire) bool {
	return slices.Contains(codebaseRules, b.Rule) && validCheckRunText(b.Path, maxCodebasePathBytes) && validCheckRunText(b.Import, maxCodebaseImportBytes) &&
		inReviewTargetFiles(files, b.Path, b.Line)
}

func inReviewTargetFiles(files []reviewTargetFileWire, path string, line int) bool {
	return slices.ContainsFunc(files, func(file reviewTargetFileWire) bool {
		return file.Path == path && file.StartLine <= line && line <= file.EndLine
	})
}

// validReviewShape checks that a generation context's shape fits its task;
// a verification context is checked as the generation context it copies. A
// change review has no review_target source or object and no
// target_check_runs, and its codebase object has a change. A codebase review
// has review_target sources and no changed_hunk, removed_lines or
// enclosing_symbol source, no pattern_hygiene or check_runs, a codebase
// object without a change, and a stated intent with only a reviewer note;
// its review_target object lists exactly the ranges of its review_target
// sources and names the commit of any target_check_runs, and only a packet
// not yet complete may lack it. A context that mixes the two shapes is
// refused, never repaired.
func validReviewShape(w contextPacketWire, complete bool) bool {
	type lines struct {
		path       string
		start, end int
	}
	targets, count := map[lines]bool{}, 0
	for _, source := range w.Sources {
		if source.Stage == ContextStageReviewTarget.String() {
			targets[lines{source.Path, source.StartLine, source.EndLine}] = true
			count++
		}
	}
	if w.Task != ContextTaskTargetCandidateGeneration.String() {
		return count == 0 && w.ReviewTarget == nil && w.TargetCheckRuns == nil && (w.Codebase == nil || w.Codebase.Change != nil)
	}
	intent := w.StatedIntent
	if count == 0 || w.PatternHygiene != nil || w.CheckRuns != nil || w.Codebase != nil && w.Codebase.Change != nil ||
		intent != nil && (len(intent.Commits) > 0 || intent.CommitsOmitted != 0 || intent.RangeIncomplete || len(intent.LinkedIssues) > 0) ||
		!validReviewTargetWire(w.ReviewTarget) {
		return false
	}
	for _, source := range w.Sources {
		switch source.Stage {
		case ContextStageChangedHunk.String(), ContextStageRemovedLines.String(), ContextStageEnclosingSymbol.String():
			return false
		}
	}
	if w.ReviewTarget == nil {
		return !complete
	}
	if len(w.ReviewTarget.Files) != count || w.TargetCheckRuns != nil && w.TargetCheckRuns.CommitID != w.ReviewTarget.CommitID {
		return false
	}
	for _, file := range w.ReviewTarget.Files {
		if !targets[lines{file.Path, file.StartLine, file.EndLine}] {
			return false
		}
	}
	return true
}

// appendReviewTargetFieldReferences adds the module root and owner names,
// the package, each file path, each feature's path and its name when it has
// one, and each breach's path and import.
func appendReviewTargetFieldReferences(fields []sanitizedFieldReference, w *reviewTargetWire) []sanitizedFieldReference {
	if w == nil {
		return fields
	}
	if m := w.Module; m != nil {
		fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &m.Root})
		for i := range m.Owners {
			fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &m.Owners[i]})
		}
	}
	if w.Package != "" {
		fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &w.Package})
	}
	for i := range w.Files {
		fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &w.Files[i].Path})
	}
	for i := range w.Features {
		feature := &w.Features[i]
		fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &feature.Path})
		if feature.Name != "" {
			fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &feature.Name})
		}
	}
	for i := range w.Breaches {
		breach := &w.Breaches[i]
		fields = append(fields, sanitizedFieldReference{FieldRoleCodebaseText, &breach.Path}, sanitizedFieldReference{FieldRoleCodebaseText, &breach.Import})
	}
	return fields
}
