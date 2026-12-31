package tui

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// pending is a message or a question on its way to a model.
type pending struct {
	started  time.Time
	cancel   context.CancelFunc
	stopping bool
}

func (p *pending) stop() {
	p.stopping = true
	p.cancel()
}

// transcript is the lines of a discussion or a conversation, width cells
// wide.
type transcript struct {
	app   *app
	width int
	lines []string
}

func (a *app) newTranscript(width int) *transcript {
	// Long lines are hard to read, so a wide terminal keeps a margin.
	return &transcript{app: a, width: min(width, 100)}
}

// gap adds an empty line below what is there.
func (t *transcript) gap() {
	if len(t.lines) > 0 {
		t.lines = append(t.lines, "")
	}
}

// add adds text, indented below who says it.
func (t *transcript) add(text string, color color.Color) {
	for _, line := range t.app.paragraph(text, color, t.width-2) {
		t.lines = append(t.lines, "  "+line)
	}
}

// say adds who speaks, a detail and the text, which may be empty.
func (t *transcript) say(who, detail, text string) {
	t.gap()
	t.lines = append(t.lines, t.app.theme.bold(t.app.theme.accent).Render(who)+t.app.muted(detail))
	if text != "" {
		t.add(text, t.app.theme.text)
	}
}

// answering says that who works on an answer, and for how long.
func (t *transcript) answering(who, state string, p pending) {
	if p.stopping {
		state = "stopping"
	}
	a := t.app
	t.say(who, "", "")
	t.lines[len(t.lines)-1] += " " + a.theme.fg(a.theme.run).Render(spinner[a.frame%len(spinner)]) + a.muted(" "+state+" · "+a.now().Sub(p.started).Truncate(time.Second).String())
}

// outcome adds what the last answer reported, and why there is none or it was
// not saved, with the commands that help.
func (t *transcript) outcome(notices []string, problem, hint string) {
	a := t.app
	for index, notice := range notices {
		if index == 0 {
			t.gap()
		}
		t.lines = append(t.lines, a.paragraph(notice, a.theme.muted, t.width)...)
	}
	if problem == "" {
		return
	}
	t.gap()
	for index, line := range wrap(problem, t.width-2) {
		mark := "  "
		if index == 0 {
			mark = "✗ "
		}
		t.lines = append(t.lines, a.theme.fg(a.theme.high).Render(mark+line))
	}
	for _, next := range strings.Split(hint, "\n") {
		if next != "" {
			t.lines = append(t.lines, a.command(next, 2, t.width)...)
		}
	}
}

// writing is a box to write in, width cells wide: its lines, a note on its
// size, how many rows it needs and where typing goes, which is nowhere while
// an answer is waited for. An empty box shows prompt.
func (a *app) writing(box *textBox, prompt string, waiting bool, width int) (text []string, note string, rows int, caret *tea.Position) {
	text, row, column := box.view(width)
	rows = min(max(len(text), 2), max(a.rows()/5, 2))
	if waiting {
		return []string{a.muted("You can write again when the answer is here.")}, "", rows, nil
	}
	top := max(row-rows+1, 0)
	text = text[top:]
	if box.text == "" {
		text = a.paragraph(prompt, a.theme.muted, width)
	}
	return text, fmt.Sprintf("%d of %d bytes", len(box.text), box.limit), rows, &tea.Position{X: column, Y: row - top}
}

// scrolledUp cuts lines to a room of size lines, up lines above their end,
// and brings up into range.
func scrolledUp(lines []string, size int, up *int) ([]string, string) {
	offset := len(lines) - size - *up
	shown, note := scrolled(lines, size, &offset)
	*up = max(len(lines)-size, 0) - offset
	return shown, note
}

// newLineKey is the key that starts a new line in a box where Enter sends.
func (a *app) newLineKey() string {
	if a.shiftEnter {
		return "shift+enter"
	}
	return "ctrl+j"
}

// sentLines say what is sent, and where to, before it is sent.
func (a *app) sentLines(what string, width int) []string {
	for _, row := range a.home.Rows {
		if row.Label == "Runs on" {
			what += " Runs on: " + row.Value + "."
		}
	}
	lines := a.paragraph(what, a.theme.muted, width-2)
	for index, line := range lines {
		lines[index] = " " + line
	}
	return lines
}
