package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/georgejieh/da-yu/internal/fileauthority"
	"github.com/georgejieh/da-yu/internal/review"
	"github.com/georgejieh/da-yu/internal/reviewapp"
	"github.com/georgejieh/da-yu/localreview"
)

// The conversations of yu ask are kept in the private questions folder of
// the setup folder, one protected file per conversation named by its ID.
// A question holds the folder's lock from its admission until its turn is
// kept, so questions run one at a time and the newest maxConversations
// conversations are kept.

const (
	questionsFolder        = "questions"
	questionsContract      = "da-yu/codebase-questions"
	questionsLockName      = ".lock"
	questionResultContract = "da-yu/codebase-answer-result"
	maxConversations       = 20
	// maxConversationsListed bounds the entries of the folder a listing
	// reads.
	maxConversationsListed = 256
	// maxQuestionTurnBytes bounds one kept turn as its conversation file
	// encodes it, so a turn is refused before it is sent when the file has
	// no room for it. JSON escapes <, > and &, and U+2028 and U+2029, as six
	// bytes, so a text takes at most six bytes for each byte or rune: the
	// question, at most review.MaxAnswerRunes of statement text, and the path
	// and label of each citation. 64 KiB more holds the keys, names, numbers
	// and indentation.
	maxQuestionTurnBytes = 6*(review.MaxDiscussionMessageBytes+review.MaxAnswerRunes+review.MaxAnswerStatements*review.MaxAnswerCitations*review.MaxAnswerCitationBytes) + 64<<10
	// maxQuestionFactsCut bounds a turn's facts left out: eight fact lists,
	// each counted up to 1<<24 as a request counts them.
	maxQuestionFactsCut = 8 << 24
	// maxQuestionCostMicroUSD and maxQuestionTokens bound a kept turn's
	// cost and token counts.
	maxQuestionCostMicroUSD = 1 << 40
	maxQuestionTokens       = 1 << 32
	// maxCheckoutPathBytes bounds the checkout path a conversation keeps.
	maxCheckoutPathBytes = 4 << 10
)

var (
	conversationID   = regexp.MustCompile(`^q-[0-9a-f]{16}$`)
	conversationName = regexp.MustCompile(`^q-[0-9a-f]{16}\.json$`)
	questionRunID    = regexp.MustCompile(`^question-[0-9a-f]{64}$`)
	commitDigest     = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	// errQuestionBusy is another question holding the questions lock.
	errQuestionBusy = errors.New("another question is being answered in this repository")
)

// conversationFile is a conversation as it is kept.
type conversationFile struct {
	Contract string `json:"contract"`
	Version  int    `json:"schema_version"`
	reviewapp.Conversation
}

// newConversationID is a new random conversation ID.
func newConversationID() (string, error) {
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return "q-" + hex.EncodeToString(nonce), nil
}

// readConversation reads the conversation id of folder strictly, and the
// size of its file. A folder that is not private, a file that is not a
// private regular file within the protected write limit, a repeated key,
// unknown fields, values out of their bounds, and an ID that is not the
// file's are refused.
func readConversation(folder, id string) (reviewapp.Conversation, int, error) {
	if !conversationID.MatchString(id) {
		return reviewapp.Conversation{}, 0, errors.New("not a conversation ID")
	}
	info, err := os.Lstat(folder)
	if err != nil || !fileauthority.PrivateDirectory(folder, info) {
		return reviewapp.Conversation{}, 0, errors.New("the questions folder is not a private folder")
	}
	content, err := readProtectedFile(filepath.Join(folder, id+".json"), fileauthority.MaxProtectedWriteBytes)
	if err != nil {
		return reviewapp.Conversation{}, 0, err
	}
	if review.RejectDuplicateJSONKeys(content) != nil {
		return reviewapp.Conversation{}, 0, errors.New("the file is not one JSON document with distinct keys")
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	var file conversationFile
	if err := decoder.Decode(&file); err != nil {
		return reviewapp.Conversation{}, 0, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return reviewapp.Conversation{}, 0, errors.New("the file holds more than one conversation")
	}
	if file.Contract != questionsContract || file.Version != 1 || file.ID != id || !validConversation(file.Conversation) {
		return reviewapp.Conversation{}, 0, errors.New("the file is not a conversation of this version")
	}
	return file.Conversation, len(content), nil
}

func validConversation(c reviewapp.Conversation) bool {
	if !conversationID.MatchString(c.ID) || !validCheckoutPath(c.Checkout) || len(c.Turns) == 0 {
		return false
	}
	for i, turn := range c.Turns {
		if !validQuestionTurn(turn) || turn.Sent.EarlierTurns+turn.Sent.EarlierTurnsDropped > i || i > 0 && turn.At.Before(c.Turns[i-1].At) {
			return false
		}
	}
	return true
}

// validCheckoutPath reports an absolute, clean path without control
// characters.
func validCheckoutPath(p string) bool {
	return len(p) <= maxCheckoutPathBytes && utf8.ValidString(p) && filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.ContainsFunc(p, unicode.IsControl)
}

func validQuestionTurn(t reviewapp.QuestionTurn) bool {
	question, err := review.DiscussionMessageText(t.Question)
	summary := localreview.CodebaseSummary(t.Sent.Summary)
	if err != nil || question != t.Question || t.At.IsZero() || !commitDigest.MatchString(t.Commit) || len(t.Statements) > review.MaxAnswerStatements ||
		t.DroppedCitations < 0 || t.DroppedCitations > review.MaxAnswerStatements*review.MaxAnswerCitations || t.SecretStatements < 0 || t.SecretStatements > review.MaxAnswerStatements ||
		!review.ValidCodebaseSummaryModel(t.Provider) || !review.ValidCodebaseSummaryModel(t.Route) || !review.ValidCodebaseSummaryModel(t.Model) || !questionRunID.MatchString(t.RunID) ||
		!summary.Valid() || t.Sent.Sources < 0 || t.Sent.Sources > review.MaxQuestionSources || t.Sent.SourceBytes < 0 || t.Sent.SourceBytes > review.MaxQuestionSources*review.MaxQuestionSourceBytes ||
		t.Sent.SourcesCut < 0 || t.Sent.SourcesCut > review.MaxQuestionSources || t.Sent.FactsCut < 0 || t.Sent.FactsCut > maxQuestionFactsCut ||
		t.Sent.EarlierTurns < 0 || t.Sent.EarlierTurns > review.MaxQuestionTurns || t.Sent.EarlierTurnsDropped < 0 || t.CostMicroUSD > maxQuestionCostMicroUSD ||
		max(t.InputTokens, t.OutputTokens, t.CachedInputTokens, t.EstimatedInputTokens) > maxQuestionTokens || t.CachedInputTokens > t.InputTokens ||
		!t.TokensKnown && (t.InputTokens != 0 || t.OutputTokens != 0 || t.CachedInputTokens != 0) {
		return false
	}
	runes := 0
	for _, s := range t.Statements {
		runes += utf8.RuneCountInString(s.Text)
		if !review.ValidAnswerStatement(s.Text) || len(s.Cites) > review.MaxAnswerCitations || s.Uncited != (len(s.Cites) == 0) || runes > review.MaxAnswerRunes {
			return false
		}
		for _, c := range s.Cites {
			if !review.ValidCodebaseSummaryCitation(review.CodebaseSummaryCitation{Kind: c.Kind, Label: c.Label, Path: c.Path, StartLine: c.StartLine, EndLine: c.EndLine}) {
				return false
			}
		}
	}
	return true
}

// readConversations reads the conversations of folder, at most
// maxConversationsListed entries of it. A conversation that cannot be read
// is skipped.
func readConversations(folder string) []reviewapp.Conversation {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	var out []reviewapp.Conversation
	for i, entry := range entries {
		if i == maxConversationsListed {
			break
		}
		if !entry.Type().IsRegular() || !conversationName.MatchString(entry.Name()) {
			continue
		}
		if c, _, err := readConversation(folder, strings.TrimSuffix(entry.Name(), ".json")); err == nil {
			out = append(out, c)
		}
	}
	return out
}

// conversationEntries lists the readable conversations of checkout in
// folder, the one asked in last first. A conversation belongs to the
// checkout whose folder is the same folder as the one it keeps, however
// either path is spelled.
func conversationEntries(folder, checkout string) []reviewapp.ConversationEntry {
	var out []reviewapp.ConversationEntry
	for _, c := range readConversations(folder) {
		if sameCheckout(c.Checkout, checkout) {
			out = append(out, reviewapp.ConversationEntry{ID: c.ID, Turns: len(c.Turns), Started: c.Turns[0].At, Updated: c.Turns[len(c.Turns)-1].At, FirstQuestion: c.Turns[0].Question})
		}
	}
	slices.SortFunc(out, func(a, b reviewapp.ConversationEntry) int {
		return cmp.Or(b.Updated.Compare(a.Updated), strings.Compare(b.ID, a.ID))
	})
	return out
}

// questionTime is the time of a turn kept now in folder, whose lock the
// caller holds: later than the last turn of every conversation there, by
// one nanosecond when the clock has not passed it, so the conversation
// written last is the newest.
func questionTime(folder string, now time.Time) time.Time {
	at := now.UTC()
	for _, c := range readConversations(folder) {
		if last := c.Turns[len(c.Turns)-1].At; !at.After(last) {
			at = last.Add(time.Nanosecond)
		}
	}
	return at
}

// keepConversation writes c to folder, whose lock the caller holds, then
// removes all but the newest maxConversations conversations by write time,
// never c.
func keepConversation(ctx context.Context, folder string, c reviewapp.Conversation) error {
	encoded, err := json.MarshalIndent(conversationFile{Contract: questionsContract, Version: 1, Conversation: c}, "", "  ")
	if err != nil {
		return err
	}
	if len(encoded)+1 > fileauthority.MaxProtectedWriteBytes {
		return fmt.Errorf("the conversation would pass %d bytes", fileauthority.MaxProtectedWriteBytes)
	}
	name := c.ID + ".json"
	if err := fileauthority.ReplaceProtectedFile(context.WithoutCancel(ctx), filepath.Join(folder, name), append(encoded, '\n'), fileauthority.MaxProtectedWriteBytes, nil); err != nil {
		return err
	}
	pruneConversations(folder, name)
	return nil
}

// pruneConversations keeps the conversation written, named written, and the
// newest of the others by write time, maxConversations in all.
func pruneConversations(folder, written string) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	type kept struct {
		name string
		at   time.Time
	}
	var files []kept
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !conversationName.MatchString(entry.Name()) || entry.Name() == written {
			continue
		}
		if info, err := entry.Info(); err == nil {
			files = append(files, kept{entry.Name(), info.ModTime()})
		}
	}
	slices.SortFunc(files, func(a, b kept) int { return cmp.Or(b.at.Compare(a.at), strings.Compare(b.name, a.name)) })
	for _, file := range files[min(len(files), maxConversations-1):] {
		_ = os.Remove(filepath.Join(folder, file.name))
	}
}

// listConversations lists the conversations of the checkout in its setup
// folder, for the terminal app and the local web UI.
func listConversations(ctx context.Context, checkout string) []reviewapp.ConversationEntry {
	dir := discoverSetupDirectory(ctx, checkout)
	if dir == "" {
		return nil
	}
	return conversationEntries(filepath.Join(dir, questionsFolder), checkout)
}

// openConversation reads the conversation id of the checkout, for the
// terminal app and the local web UI.
func openConversation(ctx context.Context, checkout, id string) (reviewapp.Conversation, error) {
	dir := discoverSetupDirectory(ctx, checkout)
	if dir == "" {
		return reviewapp.Conversation{}, errors.New("this checkout has no setup")
	}
	c, _, err := readConversation(filepath.Join(dir, questionsFolder), id)
	if err == nil && !sameCheckout(c.Checkout, checkout) {
		err = errors.New("the conversation belongs to another checkout")
	}
	return c, err
}
