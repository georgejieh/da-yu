package codebaseplan

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/georgejieh/da-yu/agentprofile"
	"github.com/georgejieh/da-yu/handlers/target"
	"github.com/georgejieh/da-yu/repoindex"
)

// placed is a file read and split into ranges.
type placed struct {
	c      *candidate
	ranges []Range
	bytes  int
}

// read reads the candidates within the plan's Path, configuration files
// first and then source files in rank order, and packs them a package at a
// time. Once the units are full, or the read bounds are reached, the rest
// is left out unread; a file larger than the bytes left to read is left out
// past the read limit.
func (p *planner) read(ctx context.Context) error {
	order := slices.Clone(p.configs)
	for _, c := range p.sources {
		if c.in {
			order = append(order, c)
		}
	}
	k := &packer{limits: p.limits}
	var pending []placed
	flush := func() {
		if len(pending) > 0 {
			for _, f := range k.add(pending) {
				p.leave(f.c.path, ReasonUnitCap)
			}
			pending = nil
		}
	}
	var current *candidate
	i := 0
	err := p.readWithin(ctx, p.limits.MaxFileBytes, func() (string, bool) {
		for ; i < len(order); i++ {
			c := order[i]
			if len(pending) > 0 && !sameGroup(pending[0].c, c) {
				flush()
			}
			switch reason, known := p.verdicts[c.object]; {
			case k.capped:
				p.leave(c.path, ReasonUnitCap)
			case known:
				p.leave(c.path, reason)
			case !p.budget():
				p.leave(c.path, ReasonReadLimit)
			default:
				p.readFiles++
				current = c
				i++
				return c.object, true
			}
		}
		return "", false
	}, func(content []byte, err error, bound int) error {
		switch {
		case errors.Is(err, repoindex.ErrBlobTooLarge) && bound < p.limits.MaxFileBytes:
			// Too large for the bytes left to read, not for a file.
			p.readBytes += int64(bound)
			p.leave(current.path, ReasonReadLimit)
		case errors.Is(err, repoindex.ErrBlobTooLarge):
			p.readBytes += int64(p.limits.MaxFileBytes)
			p.reject(current, ReasonFileSize)
		case err != nil:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			p.leave(current.path, ReasonUnreadable)
		default:
			p.readBytes += int64(len(content))
			if f, ok := p.place(current, content); ok {
				pending = append(pending, f)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	flush()
	p.drafts = k.units
	return nil
}

// reject leaves a file out for a reason its content gives, which every
// file with the same blob shares.
func (p *planner) reject(c *candidate, reason string) {
	p.verdicts[c.object] = reason
	p.leave(c.path, reason)
}

// place splits a file into its ranges, or leaves it out.
func (p *planner) place(c *candidate, content []byte) (placed, bool) {
	if len(content) == 0 || !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		p.reject(c, ReasonNotText)
		return placed{}, false
	}
	if repoindex.ClassifyFile(c.path, content) == repoindex.RoleGenerated {
		p.reject(c, ReasonGenerated)
		return placed{}, false
	}
	parts, err := target.SplitRanges(c.path, content, p.limits.UnitBytes, c.ends)
	if err != nil {
		p.reject(c, ReasonFileSize)
		return placed{}, false
	}
	// starts[n] is the offset of line n+1, and the last the content's end.
	starts := []int{0}
	for i, b := range content {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	if content[len(content)-1] != '\n' {
		starts = append(starts, len(content))
	}
	rank := Rank{Module: fixed(c.moduleRank), Package: fixed(c.packageRank), File: fixed(c.fileRank)}
	if c.config {
		rank = Rank{}
	}
	f := placed{c: c, bytes: len(content)}
	for _, part := range parts {
		f.ranges = append(f.ranges, Range{Range: part, Bytes: starts[part.EndLine] - starts[part.StartLine-1], FileBytes: len(content), Rank: rank})
	}
	return f, true
}

// draft is a unit while it is packed.
type draft struct {
	config bool
	module string
	bytes  int
	ranges []Range
	files  []*candidate
}

// packer packs files into units in plan order.
type packer struct {
	limits Limits
	units  []*draft
	// open is set while the last unit takes more ranges.
	open   bool
	capped bool
}

func (k *packer) current() *draft {
	if !k.open {
		return nil
	}
	return k.units[len(k.units)-1]
}

// add packs the files of one package, or one configuration file, and
// returns the files past the unit limit. A package that does not fit what
// is left of the open unit starts a new one; a larger package spans units.
// A unit holds files of one module, or configuration files only. A file is
// placed whole or not at all.
func (k *packer) add(files []placed) []placed {
	first := files[0].c
	if u := k.current(); u != nil && (u.config != first.config || u.module != first.module) {
		k.open = false
	}
	total, count := 0, 0
	for _, f := range files {
		total, count = total+f.bytes, count+len(f.ranges)
	}
	if u := k.current(); u != nil && (u.bytes+total > k.limits.UnitBytes || len(u.ranges)+count > k.limits.MaxUnitRanges) {
		k.open = false
	}
	for i, f := range files {
		units, open := len(k.units), k.open
		var ranges, size, members int
		if u := k.current(); u != nil {
			ranges, size, members = len(u.ranges), u.bytes, len(u.files)
		}
		for _, r := range f.ranges {
			u := k.current()
			if u != nil && (u.bytes+r.Bytes > k.limits.UnitBytes || len(u.ranges) == k.limits.MaxUnitRanges) {
				u, k.open = nil, false
			}
			if u == nil {
				if len(k.units) == k.limits.MaxUnits {
					k.units, k.open, k.capped = k.units[:units], open, true
					if open {
						last := k.units[units-1]
						last.ranges, last.bytes, last.files = last.ranges[:ranges], size, last.files[:members]
					}
					return files[i:]
				}
				u = &draft{config: first.config, module: first.module}
				k.units, k.open = append(k.units, u), true
			}
			u.ranges, u.bytes = append(u.ranges, r), u.bytes+r.Bytes
			if !slices.Contains(u.files, f.c) {
				u.files = append(u.files, f.c)
			}
		}
	}
	return nil
}

// plan scores and orders the units and counts the files left out.
func (p *planner) plan() (Plan, error) {
	features := map[string][]int{}
	for _, f := range p.m.Features {
		features[f.At.Path] = append(features[f.At.Path], f.At.Line)
	}
	packageBytes := map[[2]string]int{}
	for _, d := range p.drafts {
		for _, r := range d.ranges {
			packageBytes[[2]string{d.module, path.Dir(r.Path)}] += r.Bytes
		}
	}
	type scored struct {
		d     *draft
		score int64
	}
	var units []scored
	for _, d := range p.drafts {
		units = append(units, scored{d, p.score(d, packageBytes, features)})
	}
	// Configuration units come first in packing order, then units by score
	// with ties by the path and line of their first range.
	slices.SortStableFunc(units, func(a, b scored) int {
		switch {
		case a.d.config && b.d.config:
			return 0
		case a.d.config:
			return -1
		case b.d.config:
			return 1
		}
		return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(a.d.ranges[0].Path, b.d.ranges[0].Path),
			cmp.Compare(a.d.ranges[0].StartLine, b.d.ranges[0].StartLine))
	})
	plan := Plan{Head: p.in.Head, Path: p.in.Path, Limits: p.limits, Files: len(p.entries) + p.invalid, Units: []Unit{}, LeftOut: []LeftOut{}, Incomplete: []string{}}
	for i, u := range units {
		unit := Unit{ID: "u" + strconv.Itoa(i+1), Config: u.d.config, Module: u.d.module, Score: u.score, Bytes: u.d.bytes, Ranges: slices.Clone(u.d.ranges)}
		slices.SortFunc(unit.Ranges, func(a, b Range) int {
			return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.StartLine, b.StartLine))
		})
		if _, err := unit.Target(p.in.Head); err != nil {
			return Plan{}, err
		}
		plan.Units = append(plan.Units, unit)
	}
	for _, reason := range reasons {
		if p.counts[reason] == 0 {
			continue
		}
		paths := p.listed[reason]
		slices.Sort(paths)
		plan.LeftOut = append(plan.LeftOut, LeftOut{Reason: reason, Files: p.counts[reason], Paths: slices.Clone(paths[:min(len(paths), p.limits.MaxListedPaths)]), all: paths})
	}
	for reason := range p.incomplete {
		plan.Incomplete = append(plan.Incomplete, reason)
	}
	slices.Sort(plan.Incomplete)
	digest, err := plan.digest()
	if err != nil {
		return Plan{}, err
	}
	plan.Digest = digest
	return plan, nil
}

// score is a unit's rank: the rank of its module times the share of the
// module's package rank its bytes hold, each package counting its rank
// times the share of the package's packed bytes in the unit; twice that
// when the unit holds a feature entry point, and half again when a file of
// it has a security path signal. A configuration unit scores zero.
func (p *planner) score(d *draft, packageBytes map[[2]string]int, features map[string][]int) int64 {
	if d.config {
		return 0
	}
	share := 0.0
	feature := false
	for _, r := range d.ranges {
		c := d.files[slices.IndexFunc(d.files, func(c *candidate) bool { return c.path == r.Path })]
		share += float64(c.packageRank * float64(float64(r.Bytes)/float64(packageBytes[[2]string{d.module, c.pkg}])))
		feature = feature || slices.ContainsFunc(features[r.Path], func(line int) bool { return r.StartLine <= line && line <= r.EndLine })
	}
	score := float64(d.files[0].moduleRank * share)
	if feature {
		score = float64(score * 2)
	}
	if slices.ContainsFunc(d.files, func(c *candidate) bool { return len(agentprofile.SecurityPathSignals(c.path)) > 0 }) {
		score = float64(score * 1.5)
	}
	return fixed(score)
}
