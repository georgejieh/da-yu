package main

import (
	"context"
	"path/filepath"

	"github.com/georgejieh/da-yu/internal/gateway"
)

// codebase/sizing.json in the setup folder holds the token ratios the units
// of the last codebase review were sized with, so that the next one plans
// units of the same size although the ratios learned from usage moved. A
// missing or unreadable file leaves the learned ratios.
const (
	codebaseSizingContract = "da-yu/codebase-review-sizing"
	codebaseSizingVersion  = 1
	codebaseSizingName     = "sizing.json"
)

type codebaseSizingRecord struct {
	Contract    string            `json:"contract"`
	Version     int               `json:"schema_version"`
	Head        string            `json:"head_revision_digest"`
	Config      string            `json:"config_digest"`
	TokenRatios []tokenRatioRoute `json:"token_ratios"`
}

// codebaseSizingTokens returns the ratios that size a review of head with
// config in the setup folder dir: those of sizing.json, each replaced by the
// learned one when that counts more tokens per byte. A review of another
// head or configuration is sized with the learned ratios alone once one of
// them is below three quarters of the kept one.
func codebaseSizingTokens(dir, head, config string, learned *gateway.TokenEstimator) *gateway.TokenEstimator {
	var record codebaseSizingRecord
	if readCodebaseRecord(filepath.Join(dir, summaryFolder, codebaseSizingName), &record) != nil || record.Contract != codebaseSizingContract || record.Version != codebaseSizingVersion {
		return learned
	}
	kept := gateway.NewTokenEstimator()
	restoreTokenRatios(kept, record.TokenRatios)
	if len(tokenRatioRoutes(kept)) != len(record.TokenRatios) {
		return learned
	}
	perByte := func(ratio gateway.TokenRatio) float64 {
		tokens, bytes := ratio.Parts()
		return float64(tokens) / float64(bytes)
	}
	same := record.Head == head && record.Config == config
	for route, ratio := range learned.Reported() {
		was := kept.Ratio(route)
		if !same && perByte(ratio) < perByte(was)*3/4 {
			return learned
		}
		if !was.AtLeast(ratio) {
			kept.Restore(route, ratio)
		}
	}
	return kept
}

// keepCodebaseSizing writes sizing.json for a review of head with config
// whose units were sized with tokens.
func keepCodebaseSizing(ctx context.Context, dir, head, config string, tokens *gateway.TokenEstimator) error {
	folder := filepath.Join(dir, summaryFolder)
	if err := ensurePrivateFolder(folder); err != nil {
		return err
	}
	return writeCodebaseRecord(ctx, filepath.Join(folder, codebaseSizingName),
		codebaseSizingRecord{Contract: codebaseSizingContract, Version: codebaseSizingVersion, Head: head, Config: config, TokenRatios: tokenRatioRoutes(tokens)})
}
