package codebaseplan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/georgejieh/da-yu/internal/evidence"
)

const planContract = "da-yu/codebase-plan"

type planWire struct {
	Contract      string                     `json:"contract"`
	SchemaVersion int                        `json:"schema_version"`
	HeadAlgorithm evidence.RevisionAlgorithm `json:"head_revision_algorithm"`
	HeadDigest    string                     `json:"head_revision_digest"`
	Path          string                     `json:"path"`
	Limits        limitsWire                 `json:"limits"`
	Files         int                        `json:"files"`
	Units         []unitWire                 `json:"units"`
	LeftOut       []leftOutWire              `json:"left_out"`
	Incomplete    []string                   `json:"incomplete"`
}

type limitsWire struct {
	UnitBytes         int   `json:"unit_bytes"`
	MaxUnitRanges     int   `json:"max_unit_ranges"`
	MaxUnits          int   `json:"max_units"`
	MaxFileBytes      int   `json:"max_file_bytes"`
	MaxEntries        int   `json:"max_entries"`
	MaxReadBytes      int64 `json:"max_read_bytes"`
	MaxReadFiles      int   `json:"max_read_files"`
	MaxRankedPackages int   `json:"max_ranked_packages"`
	MaxListedPaths    int   `json:"max_listed_paths"`
}

type unitWire struct {
	ID     string      `json:"unit_id"`
	Config bool        `json:"config"`
	Module string      `json:"module"`
	Score  int64       `json:"score"`
	Bytes  int         `json:"bytes"`
	Ranges []rangeWire `json:"ranges"`
}

type rangeWire struct {
	Path        string `json:"path"`
	StartLine   int    `json:"start_line"`
	EndLine     int    `json:"end_line"`
	Part        int    `json:"part"`
	Parts       int    `json:"parts"`
	Bytes       int    `json:"bytes"`
	FileBytes   int    `json:"file_bytes"`
	ModuleRank  int64  `json:"module_rank"`
	PackageRank int64  `json:"package_rank"`
	FileRank    int64  `json:"file_rank"`
}

type leftOutWire struct {
	Reason string   `json:"reason"`
	Files  int      `json:"files"`
	Paths  []string `json:"paths"`
}

// Encode returns the canonical encoding of a plan, without its digest:
// the head, the path, the limits, the units with their ranges and the
// files left out.
func (p Plan) Encode() ([]byte, error) {
	wire := planWire{Contract: planContract, SchemaVersion: 1, HeadAlgorithm: p.Head.Algorithm(), HeadDigest: p.Head.Digest(), Path: p.Path,
		Limits: limitsWire(p.Limits), Files: p.Files, Units: []unitWire{}, LeftOut: []leftOutWire{}, Incomplete: append([]string{}, p.Incomplete...)}
	for _, u := range p.Units {
		unit := unitWire{ID: u.ID, Config: u.Config, Module: u.Module, Score: u.Score, Bytes: u.Bytes, Ranges: []rangeWire{}}
		for _, r := range u.Ranges {
			unit.Ranges = append(unit.Ranges, rangeWire{Path: r.Path, StartLine: r.StartLine, EndLine: r.EndLine, Part: r.Part, Parts: r.Parts,
				Bytes: r.Bytes, FileBytes: r.FileBytes, ModuleRank: r.Rank.Module, PackageRank: r.Rank.Package, FileRank: r.Rank.File})
		}
		wire.Units = append(wire.Units, unit)
	}
	for _, l := range p.LeftOut {
		wire.LeftOut = append(wire.LeftOut, leftOutWire{Reason: l.Reason, Files: l.Files, Paths: append([]string{}, l.Paths...)})
	}
	return json.Marshal(wire)
}

func (p Plan) digest() (string, error) {
	encoded, err := p.Encode()
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}
