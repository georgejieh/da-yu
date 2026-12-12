package review

import (
	"bytes"
	"context"
	"slices"
	"unicode/utf8"

	"github.com/georgejieh/da-yu/internal/secretscan"
)

// fileContextReachBytes is how far past each edge of a source its file is
// scanned with it when the file is too large to scan whole, so that a
// secret up to this long that crosses an edge of the source is found whole.
// In such a file a longer secret that crosses an edge may not be.
const fileContextReachBytes = 64 << 10

// SanitizationFiles reads the files whose text a request sends. A request
// sanitizer scans each removed_lines source with its base file and every
// other source with its head file, and masks in the source each secret found
// there that overlaps it, so that a secret the source shows only part of is
// masked. File returns a copy of the whole file, which the sanitizer clears
// once it is done; the file itself is never sent.
type SanitizationFiles interface {
	File(ctx context.Context, side LineSide, path string) ([]byte, error)
}

// addFileContexts adds to document the file around each source it sends as
// contexts of the source's content field: the whole file, once, when it fits
// one scanned text, else a window around each edge of each source. It
// returns the files it read, for the caller to clear, and fails for a source
// whose file cannot be read or does not hold the source's text at its lines.
// A custom checks request rebuilds its own contexts and reads no file.
func addFileContexts(ctx context.Context, document *sanitizedRequestDocument, files SanitizationFiles) ([][]byte, secretscan.FailureClass) {
	var sources []contextSourceWire
	switch {
	case document.generation != nil:
		sources = document.generation.Sources
	case document.verification != nil:
		sources = document.verification.Sources
	case document.checkAuthoring != nil:
		sources = document.checkAuthoring.Sources
	}
	type fileKey struct {
		side LineSide
		path string
	}
	var keys []fileKey
	var read [][]byte
	contents := map[fileKey][]byte{}
	parts := map[fileKey][]sanitizedContextPart{}
	for index := range sources {
		source := &sources[index]
		key := fileKey{LineSideHead, source.Path}
		if source.Stage == ContextStageRemovedLines.String() {
			key.side = LineSideBase
		}
		content, found := contents[key]
		if !found {
			if files == nil {
				return read, secretscan.FailurePolicy
			}
			var err error
			if content, err = files.File(ctx, key.side, key.path); err != nil {
				if ctx.Err() != nil {
					return read, secretscan.FailureCanceled
				}
				return read, secretscan.FailurePolicy
			}
			read = append(read, content)
			contents[key] = content
			keys = append(keys, key)
		}
		start := lineStart(content, source.StartLine)
		field := slices.IndexFunc(document.fields, func(reference sanitizedFieldReference) bool { return reference.value == &source.Content })
		if start < 0 || field < 0 || !bytes.HasPrefix(content[start:], []byte(source.Content)) {
			return read, secretscan.FailurePolicy
		}
		parts[key] = append(parts[key], sanitizedContextPart{field, start})
	}
	for _, key := range keys {
		content := contents[key]
		if len(content) <= maximumSanitizedFieldBytes {
			document.contexts = append(document.contexts, sanitizedContext{text: scannableText(content), parts: parts[key]})
			continue
		}
		for _, part := range parts[key] {
			for _, window := range fileWindows(len(content), part.start, part.start+len(*document.fields[part.field].value)) {
				from, to := window[0], window[1]
				document.contexts = append(document.contexts, sanitizedContext{text: scannableText(content[from:to]), parts: []sanitizedContextPart{{part.field, part.start - from}}})
			}
		}
	}
	return read, secretscan.FailureNone
}

// fileWindows returns where a file of size bytes is scanned around a source
// at [start, end): from fileContextReachBytes before each edge of the source
// to as far after it, clipped to the file, as one window when the two
// overlap. No window is longer than maximumSanitizedFieldBytes.
func fileWindows(size, start, end int) [][2]int {
	if end-start <= 2*fileContextReachBytes {
		return [][2]int{{max(0, start-fileContextReachBytes), min(size, end+fileContextReachBytes)}}
	}
	return [][2]int{{max(0, start-fileContextReachBytes), start + fileContextReachBytes}, {end - fileContextReachBytes, min(size, end+fileContextReachBytes)}}
}

// lineStart returns where line, counted from 1, starts in content, or -1.
func lineStart(content []byte, line int) int {
	if line < 1 {
		return -1
	}
	offset := 0
	for ; line > 1; line-- {
		next := bytes.IndexByte(content[offset:], '\n')
		if next < 0 {
			return -1
		}
		offset += next + 1
	}
	return offset
}

// scannableText is value with each byte that is not part of valid UTF-8,
// such as a byte of a character a window edge splits, replaced by '?', so
// that every offset is kept. Valid UTF-8 is returned as it is.
func scannableText(value []byte) []byte {
	if utf8.Valid(value) {
		return value
	}
	text := make([]byte, 0, len(value))
	for len(value) > 0 {
		character, size := utf8.DecodeRune(value)
		if character == utf8.RuneError && size == 1 {
			text = append(text, '?')
		} else {
			text = append(text, value[:size]...)
		}
		value = value[size:]
	}
	return text
}
