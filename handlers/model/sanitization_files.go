package model

import (
	"context"
	"time"

	"github.com/georgejieh/da-yu/artifact"
	"github.com/georgejieh/da-yu/audit"
	change "github.com/georgejieh/da-yu/handlers/change"
	source "github.com/georgejieh/da-yu/handlers/source"
	"github.com/georgejieh/da-yu/internal/review"
)

// changeFiles reads, for a request sanitizer, the base and head files of one
// change from the snapshot artifacts that snapshots returns, each file when
// the sanitizer asks for it. It holds the snapshot indexes, never file
// content.
type changeFiles struct {
	reader     artifact.Reader
	scope      audit.ReviewScope
	at         time.Time
	snapshots  func(context.Context) (artifact.Artifact, artifact.Artifact, error)
	parsed     bool
	base, head source.Snapshot
}

func (f *changeFiles) File(ctx context.Context, side review.LineSide, path string) ([]byte, error) {
	if !f.parsed {
		baseArtifact, headArtifact, err := f.snapshots(ctx)
		if err != nil {
			return nil, err
		}
		if f.base, err = source.ParseSnapshotArtifact(baseArtifact); err != nil {
			return nil, err
		}
		if f.head, err = source.ParseSnapshotArtifact(headArtifact); err != nil {
			return nil, err
		}
		f.parsed = true
	}
	snapshot := f.head
	if side == review.LineSideBase {
		snapshot = f.base
	}
	for _, reference := range snapshot.Files() {
		if reference.Path() != path {
			continue
		}
		value, err := f.reader.Get(ctx, f.scope, reference.ArtifactIdentity(), f.at)
		if err != nil {
			return nil, err
		}
		file, err := source.ParseFileArtifact(value, snapshot, reference)
		if err != nil {
			return nil, err
		}
		return file.Content(), nil
	}
	return nil, artifact.ErrArtifactNotFound
}

// SnapshotSanitizationFiles returns the files of the change whose base and
// head snapshot artifacts are given, read through reader at at.
func SnapshotSanitizationFiles(reader artifact.Reader, scope audit.ReviewScope, base, head artifact.Artifact, at time.Time) review.SanitizationFiles {
	return &changeFiles{reader: reader, scope: scope, at: at, snapshots: func(context.Context) (artifact.Artifact, artifact.Artifact, error) {
		return base, head, nil
	}}
}

// contextSanitizationFiles returns the files of the change whose change
// model the provenance of contextPacket, a generation context, names. The
// change model is found when a file is first read; a provenance artifact
// that cannot be read or is not a change model is passed over.
func contextSanitizationFiles(reader artifact.Reader, scope audit.ReviewScope, contextPacket artifact.Artifact, at time.Time) review.SanitizationFiles {
	return &changeFiles{reader: reader, scope: scope, at: at, snapshots: func(ctx context.Context) (artifact.Artifact, artifact.Artifact, error) {
		for _, identity := range contextPacket.Provenance() {
			value, err := reader.Get(ctx, scope, identity, at)
			if err != nil || value.Kind() != artifact.KindChangeModel {
				continue
			}
			baseIdentity, headIdentity, err := change.ResultArtifactReferences(value)
			if err != nil {
				return artifact.Artifact{}, artifact.Artifact{}, err
			}
			base, err := reader.Get(ctx, scope, baseIdentity, at)
			if err != nil {
				return artifact.Artifact{}, artifact.Artifact{}, err
			}
			head, err := reader.Get(ctx, scope, headIdentity, at)
			return base, head, err
		}
		return artifact.Artifact{}, artifact.Artifact{}, artifact.ErrArtifactNotFound
	}}
}
