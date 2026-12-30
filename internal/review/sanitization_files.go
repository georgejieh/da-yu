package review

import (
	"bytes"
	"context"
	"slices"
	"unicode"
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
// masked. A codebase summary request's signatures, headings, excerpts and
// entry points are scanned with the head file of their path, and its
// steering file with SummarySteeringPath, each file with line breaks as LF.
// A codebase question request's sources are scanned with the head file of
// their path.
// File returns a copy of the whole file, which the sanitizer clears once it
// is done; the file itself is never sent.
type SanitizationFiles interface {
	File(ctx context.Context, side LineSide, path string) ([]byte, error)
}

// addFileContexts adds to document the file around each source it sends as
// contexts of the source's content field: the whole file, once, when it fits
// one scanned text, else a window around each edge of each source. It
// returns the files it read, for the caller to clear, and fails for a source
// whose file cannot be read or does not hold the source's text at its lines.
// The custom checks request of a change rebuilds its own contexts and reads
// no file.
func addFileContexts(ctx context.Context, document *sanitizedRequestDocument, files SanitizationFiles) ([][]byte, secretscan.FailureClass) {
	var sources []contextSourceWire
	var texts []sentText
	switch {
	case document.generation != nil:
		sources = document.generation.Sources
	case document.verification != nil:
		sources = document.verification.Sources
	case document.checkAuthoring != nil:
		sources = document.checkAuthoring.Sources
	case document.summary != nil:
		texts = summarySentTexts(document.summary)
	case document.question != nil:
		texts = questionSentTexts(document.question)
	case document.customChecks != nil && document.customChecks.Task == targetCustomChecksTask:
		for index := range document.customChecks.Sources {
			source := &document.customChecks.Sources[index]
			texts = append(texts, sentText{side: LineSideHead, path: source.Path, line: source.StartLine, value: &source.Content})
		}
	}
	for index := range sources {
		source := &sources[index]
		side := LineSideHead
		if source.Stage == ContextStageRemovedLines.String() {
			side = LineSideBase
		}
		texts = append(texts, sentText{side: side, path: source.Path, line: source.StartLine, value: &source.Content})
	}
	type fileKey struct {
		side LineSide
		path string
	}
	var keys []fileKey
	var read [][]byte
	contents := map[fileKey][]byte{}
	parts := map[fileKey][]sanitizedContextPart{}
	for _, text := range texts {
		key := fileKey{text.side, text.path}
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
		start := lineStart(content, text.line)
		if start >= 0 && text.indented {
			start += len(content[start:]) - len(bytes.TrimLeftFunc(content[start:], unicode.IsSpace))
		}
		field := slices.IndexFunc(document.fields, func(reference sanitizedFieldReference) bool { return reference.value == text.value })
		if start < 0 || field < 0 || !bytes.HasPrefix(content[start:], []byte(*text.value)) {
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

// sentText is a field sent from the file at path on side, from line. An
// indented text may follow space on its line and blank lines, as
// strings.TrimSpace removes them.
type sentText struct {
	side     LineSide
	path     string
	line     int
	value    *string
	indented bool
}

// summarySentTexts are the file texts of a codebase summary request: its
// signatures, headings, excerpts and entry points at their lines, and its
// steering file, trimmed, in SummarySteeringPath.
func summarySentTexts(w *codebaseSummaryWire) []sentText {
	var texts []sentText
	for i := range w.Signatures {
		texts = append(texts, sentText{side: LineSideHead, path: w.Signatures[i].Path, line: w.Signatures[i].Line, value: &w.Signatures[i].Text})
	}
	for i := range w.Documents.Headings {
		texts = append(texts, sentText{side: LineSideHead, path: w.Documents.Headings[i].Path, line: w.Documents.Headings[i].Line, value: &w.Documents.Headings[i].Text, indented: true})
	}
	for _, excerpts := range [][]summaryExcerptWire{w.Documents.Excerpts, w.EntryPoints} {
		for i := range excerpts {
			texts = append(texts, sentText{side: LineSideHead, path: excerpts[i].Path, line: excerpts[i].StartLine, value: &excerpts[i].Text})
		}
	}
	if w.Steering != nil && w.Steering.File != nil {
		texts = append(texts, sentText{side: LineSideHead, path: SummarySteeringPath, line: 1, value: &w.Steering.File.Text, indented: true})
	}
	return texts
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
