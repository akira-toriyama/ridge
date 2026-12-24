package ui

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/akira-toriyama/ridge/internal/board"

	lg "charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

// maxTitleLines caps a card's title. The board's job is to let you FIND a task;
// the detail peek shows the whole title. Without a cap one 60-character
// Japanese title would eat a whole column.
const maxTitleLines = 3

// cardState selects the card's visual treatment.
type cardState int

const (
	cardNormal cardState = iota
	cardSelected
	cardLifted // move mode: the source card, visibly detached
	cardShadow // mouse drag: the source card, left in place so nothing reflows
	cardGhost  // mouse drag: the copy that follows the cursor
)

// cardStyle picks the border/foreground treatment for a state.
func (t *theme) cardStyle(st cardState, done bool) lg.Style {
	switch st {
	case cardSelected:
		return t.cardSel
	case cardLifted:
		return t.cardLift
	case cardShadow:
		return t.cardDone
	case cardGhost:
		return t.cardGhost
	}
	if done {
		return t.cardDone
	}
	return t.card
}

// cardMarker is the leading glyph: the single most important fact about a task.
// Priority order is deliberate — done beats blocked beats actionable
// (OpenBlockedBy is already nil for a done task; the order here says so where
// it is read).
func cardMarker(t *board.Task, g *board.Graph) (glyph string, style func(*theme) lg.Style) {
	switch {
	case g.IsDone(t.ID):
		return glyphDone, func(th *theme) lg.Style { return th.dim }
	case len(g.OpenBlockedBy(t.ID)) > 0:
		return glyphBlocked, func(th *theme) lg.Style { return th.danger }
	case g.Actionable(t.ID):
		return glyphActionable, func(th *theme) lg.Style { return th.ok }
	}
	return " ", func(th *theme) lg.Style { return th.dim }
}

// isOverdue is the one overdue predicate: a promise in the past on a task
// that is not closed. That is ridge's own set, between furrow's two: NARROWER
// than `-q is:overdue`, which furrow answers for a closed task too (memstore's
// query.go mirrors that, with the measurement), and WIDER than furrow's alarm
// surfaces — `ls`'s `overdue` tag, `brief`'s due.overdue, `lint`'s due-overdue
// — which also drop a parked lane (icebox; measured on dev 2026-09-28): a
// closed promise is settled, a parked one is not, and the roadmap keeps the
// parked (glossary, "Roadmap"). Spelled once because four surfaces read it —
// the table's due column, the peek's due line, the roadmap's rows and its
// header's `N overdue` (which for that reason can exceed brief's count) —
// and two copies had already grown before the third reader arrived.
func isOverdue(t *board.Task) bool {
	return !t.Due.IsZero() && t.Due.Before(board.Now()) && t.Closed.IsZero()
}

// startLine is a task's start date in `furrow show`'s wording, "" when it has
// none. `(not yet)` is there while the date keeps the task out of `furrow next`,
// so it is what says why a ready task is not marked actionable.
func (m *Model) startLine(t *board.Task) string {
	if t.Start.IsZero() {
		return ""
	}
	line := "start " + t.Start.In(board.Zone()).Format("2006-01-02")
	if m.g.StartAhead(t.ID) {
		line += " (not yet)"
	}
	return line
}

// wrapLines wraps plain (unstyled) text to width w and returns unpadded
// lines. Existing line breaks are kept; a tab is four spaces, as lipgloss
// rendered it.
//
// A break may fall after whitespace, after a hyphen (the breakpoint
// lipgloss/ansi.Wordwrap always has), or on either side of a wide (East
// Asian) grapheme. The board is mostly Japanese, and Japanese has no spaces:
// a wrap that breaks only on whitespace treated a 66-cell run as one word,
// carried it whole to the next line and left the first with 11 of its 73
// cells — so a graph node showed 11 cells of a 77-cell title. A run with no
// opportunity at all is hard-wrapped at w, as before. A long spaceless ASCII
// token (a URL) after a short head still moves whole to the next line, as
// every word wrap does; that is the old behaviour and stays.
func wrapLines(s string, w int) []string {
	if w < 1 {
		w = 1
	}
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", "    ").Replace(s)
	var out []string
	for _, para := range strings.Split(s, "\n") {
		out = append(out, wrapPara(para, w)...)
	}
	return out
}

// grapheme is one user-perceived character with its display width.
type grapheme struct {
	text  string
	width int
	space bool
}

func graphemes(s string) []grapheme {
	var out []grapheme
	state := -1
	for len(s) > 0 {
		var g string
		g, s, _, state = uniseg.FirstGraphemeClusterInString(s, state)
		r, _ := utf8.DecodeRuneInString(g)
		out = append(out, grapheme{text: g, width: ansi.StringWidth(g), space: unicode.IsSpace(r)})
	}
	return out
}

// The line-start and line-end prohibitions of JIS X 4051 (kinsoku): an
// opportunity is not taken before a closing mark or a small kana, nor after
// an opening bracket. Two closed sets rather than the Unicode line-break
// tables (whose CL, CP, EX, IS, NS and OP classes these fall in, the small
// kana under the strict Japanese tailoring): the marks the board writes plus
// the ASCII pairs — a 66-cell body line once ended "…数字で1枚にする" with
// "。" alone on the next line (t-wgrj). The rule governs opportunities only:
// a run that offers none still hard-breaks where the width falls, and a
// break at whitespace does not look past the space (`あ 。` may still open a
// line with 。; the board writes no such pair). `/`, which the board does
// write, is not in the set, so a line may open with it.
const (
	noLineStart = "、。，．・：；？！ー」』）｝］〕】〉》〟ぁぃぅぇぉっゃゅょゎァィゥェォッャュョヮヵヶ々〜,.:;!?)]}"
	noLineEnd   = "「『（｛［〔【〈《〝([{"
)

func kinsoku(g grapheme, set string) bool {
	r, _ := utf8.DecodeRuneInString(g.text)
	return strings.ContainsRune(set, r)
}

// wrapPara wraps one paragraph greedily: the line takes graphemes until the
// next one would not fit, then breaks at the last opportunity it saw, or
// hard-breaks when it saw none. An opportunity is after whitespace or a
// hyphen, or beside a wide grapheme — unless the break would strand a
// closing mark at a line start or an opening bracket at a line end
// (noLineStart / noLineEnd). Whitespace at a break is dropped on both
// sides of it, and a line never breaks while it holds nothing but
// whitespace (a leading indent stays on its line, never becomes a blank one).
func wrapPara(s string, w int) []string {
	gs := graphemes(s)
	var lines []string
	emit := func(from, to int) {
		var b strings.Builder
		for _, g := range gs[from:to] {
			b.WriteString(g.text)
		}
		lines = append(lines, strings.TrimRightFunc(b.String(), unicode.IsSpace))
	}
	start, width, brk := 0, 0, -1
	text := false // the line holds a non-space grapheme
	for i := 0; i < len(gs); {
		g := gs[i]
		// Record the opportunity BEFORE testing the fit: the grapheme that
		// overflows is often the one a break may fall before.
		if text && (gs[i-1].space || gs[i-1].text == "-" || gs[i-1].width == 2 || g.width == 2) &&
			!kinsoku(g, noLineStart) && !kinsoku(gs[i-1], noLineEnd) {
			brk = i
		}
		if width > 0 && width+g.width > w {
			if text {
				cut := i
				if brk > start {
					cut = brk
				}
				emit(start, cut)
				i = cut
			}
			for i < len(gs) && gs[i].space {
				i++
			}
			start, width, brk, text = i, 0, -1, false
			continue
		}
		width += g.width
		text = text || !g.space
		i++
	}
	emit(start, len(gs))
	return lines
}

// pad right-pads to exactly w display cells, truncating with an ellipsis when
// too long. Everything that composes a card line goes through this, which is
// why a double-width Japanese glyph cannot shear the right border.
//
// A line break is folded first, because a string carrying one cannot be
// "exactly w cells" on one row: lipgloss renders it as a BLOCK, which pushes
// the rest of the frame down a row and paints over whatever was there. Free
// text reaches this from -filter, from views.toml's q and from a furrow
// error, and every such value was one break away from shearing a row — so
// the fold belongs here, where the one-line contract is stated, rather than
// at each door.
func pad(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = oneLine(s)
	if lg.Width(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	if d := w - lg.Width(s); d > 0 {
		s += strings.Repeat(" ", d)
	}
	return s
}

// capLines caps a wrapped block at limit lines and MARKS the cut. The ellipsis
// belongs to the text that was dropped, not to the last line kept: wrapLines
// already fits every line inside inner, so truncating that LINE appended the
// mark only when it happened to measure exactly inner — which a Japanese
// title, wrapping one cell early on a double-width glyph, almost never does.
// Both surfaces that cap a title (the card and a graph node) had that bug;
// this is the one spelling of the rule.
func capLines(body []string, limit, inner int) []string {
	if limit <= 0 || len(body) <= limit {
		return body
	}
	body = body[:limit]
	if inner >= 2 {
		body[limit-1] = ansi.Truncate(body[limit-1], inner-1, "") + "…"
	}
	return body
}

// oneLine folds a line break to a space. lipgloss renders a break as a BLOCK,
// so a value carrying one pushes the rest of the frame down a row and paints
// over whatever was there. pad calls this last, which makes the one-line
// contract true for every row; a caller that MEASURES free text before
// composing it (the filter row) has to call it first, or the width it budgets
// is the longest line rather than the string.
func oneLine(s string) string {
	if !strings.ContainsAny(s, "\n\r") {
		return s
	}
	return strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s)
}

// cardLines builds a card's inner content (no border, no padding) at exactly
// width w. Height is a pure function of the task and w, so the layout can be
// computed from the same call the renderer uses — geometry and pixels can never
// disagree.
func cardLines(t *board.Task, g *board.Graph, th *theme, w int) []string {
	var out []string

	glyph, styleFor := cardMarker(t, g)
	body := capLines(wrapLines(t.Title, w-2), maxTitleLines, w-2)
	for i, l := range body {
		lead := "  "
		if i == 0 {
			lead = styleFor(th).Render(glyph) + " "
		}
		out = append(out, lead+pad(l, w-2))
	}

	// chip line: labels only, and dropped entirely when there are none.
	//
	// It sits ABOVE the metadata, which is GitHub's order (title → labels →
	// footer metadata). Putting the id line above the chips was a large part of
	// why the card read as a log entry rather than a card.
	if len(t.Labels) > 0 {
		var chips []string
		for _, l := range t.Labels {
			chips = append(chips, th.chipFor(l).Render("●")+th.chip.Render(" "+l+" "))
		}
		out = append(out, pad(strings.Join(chips, " "), w))
	}

	// meta line: id + repo + epic on the left, the numbers on the right. Repo
	// lives here rather than on the chip line so a label-less task (most of
	// them) costs one row less — at 6 rows a card the board only shows four.
	left := th.dim.Render(t.ID)
	if r := t.ShortRepo(); r != "" {
		left += " " + th.chipAlt.Render(r)
	} else {
		// No repo attached = a draft, furrow's definition. The board reads
		// drafts (load's --all-repos) that `furrow ls` hides by default, so the
		// card must SAY so — an absent repo chip alone reads as nothing.
		left += " " + th.dim.Render("draft")
	}
	// The epic membership chip, resolved to its title; a stuck epic's glyph
	// turns warn (EpicInfo.Stuck is furrow's own verdict). joinEnds truncates
	// the left side on narrow columns, so wide boards get the context and
	// narrow ones lose the chip before they lose the numbers.
	if t.Epic != "" {
		label, chip := t.Epic, th.accent
		if e := g.Board().Epic(t.Epic); e != nil {
			label = e.Title
			if e.Stuck {
				chip = th.warn
			}
			// An open task under a CLOSED box is a state furrow lints
			// (epic-closed, warn). The --all read made that membership resolve
			// like any other, so without the glyph the card is the one surface
			// that hides it. The marker leads: a 14-cell chip truncates the
			// title, and the state must survive the ellipsis.
			if e.Lane.Closed {
				label = glyphDone + " " + label
				chip = th.dim
			}
		}
		left += " " + chip.Render(glyphEpic) + th.muted.Render(" "+ansi.Truncate(label, 14, "…"))
	}
	var bits []string
	if t.Value > 0 || t.Effort > 0 {
		bits = append(bits, th.muted.Render(fmt.Sprintf("%d/%d", t.Value, t.Effort)))
	}
	if n := len(g.OpenBlockedBy(t.ID)); n > 0 {
		bits = append(bits, th.danger.Render(fmt.Sprintf("%s%d", glyphBlocked, n)))
	}
	if n, tot := t.CheckProgress(); tot > 0 {
		bits = append(bits, th.muted.Render(fmt.Sprintf("[%d/%d]", n, tot)))
	}
	if t.Repeat != "" {
		// The mark only — the rule is the peek's, as `furrow ls` leaves it to
		// `show` (a row prints the word `repeats`, never FREQ=…).
		bits = append(bits, th.muted.Render(glyphRepeat))
	}
	right := strings.Join(bits, " ")
	out = append(out, joinEnds(left, right, w))
	return out
}

// joinEnds places left and right at the two ends of a w-wide line, dropping the
// right side rather than overflowing.
func joinEnds(left, right string, w int) string {
	lw, rw := lg.Width(left), lg.Width(right)
	if lw+rw+1 > w {
		if rw+1 >= w {
			return pad(right, w)
		}
		left = ansi.Truncate(left, w-rw-1, "…")
		lw = lg.Width(left)
	}
	gap := w - lw - rw
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

// cardInner is the usable content width inside a card of outer width outerW.
// lipgloss v2's Style.Width(n) is the TOTAL rendered width — border and padding
// included — so a RoundedBorder plus Padding(0,1) costs 4 columns. Getting this
// off by one does not error: it silently re-wraps one line per card, which
// makes every measured card height a lie and shears the columns below it.
func cardInner(outerW int) int { return maxInt(1, outerW-4) }

// renderCard draws a whole card, border included, at outer width outerW.
func renderCard(t *board.Task, g *board.Graph, th *theme, outerW int, st cardState) string {
	lines := cardLines(t, g, th, cardInner(outerW))
	return th.cardStyle(st, g.IsDone(t.ID)).Width(outerW).Render(strings.Join(lines, "\n"))
}

// cardHeight MEASURES the card rather than predicting it. Predicting
// (len(lines)+2) is one lipgloss wrapping rule away from being wrong, and a
// wrong height is not a cosmetic bug: the layout hands those y positions
// straight to the mouse hit-test, so cards would take drops aimed at their
// neighbours. The render cost is paid once per card and width — the measurer
// (layout.go) memoises it across frames.
func cardHeight(t *board.Task, g *board.Graph, th *theme, outerW int) int {
	return lg.Height(renderCard(t, g, th, outerW, cardNormal))
}
