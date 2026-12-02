// Package diff parses the unified-diff patches GitHub returns for each file
// and maps their line numbers.
//
// GitHub accepts an inline review comment only on a line that appears in the
// diff, and a multi-line comment only when both ends are in the same hunk.
// RIGHT lines are numbered in the new file (added and context lines), LEFT
// lines in the old file (removed lines).
package diff

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type Side string

const (
	Left  Side = "LEFT"
	Right Side = "RIGHT"
)

type Kind byte

const (
	Context Kind = ' '
	Added   Kind = '+'
	Removed Kind = '-'
)

type Line struct {
	Kind Kind
	// OldNo is 0 for added lines and NewNo is 0 for removed lines.
	OldNo, NewNo int
	Text         string
}

type Hunk struct {
	OldStart, OldLines int
	NewStart, NewLines int
	Header             string
	Lines              []Line
}

// Patch is one file's parsed diff.
type Patch struct {
	Hunks []Hunk
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@ ?(.*)$`)

// Parse reads a patch as GitHub returns it: hunks only, without file headers.
func Parse(patch string) (*Patch, error) {
	var p Patch
	var h *Hunk
	oldNo, newNo := 0, 0

	for i, raw := range strings.Split(patch, "\n") {
		if m := hunkHeader.FindStringSubmatch(raw); m != nil {
			p.Hunks = append(p.Hunks, Hunk{
				OldStart: atoi(m[1]), OldLines: count(m[2]),
				NewStart: atoi(m[3]), NewLines: count(m[4]),
				Header: m[5],
			})
			h = &p.Hunks[len(p.Hunks)-1]
			oldNo, newNo = h.OldStart, h.NewStart
			continue
		}
		if raw == "" || strings.HasPrefix(raw, `\`) {
			// A trailing newline, or "\ No newline at end of file".
			continue
		}
		if h == nil {
			return nil, fmt.Errorf("line %d: content before the first hunk header", i+1)
		}

		switch Kind(raw[0]) {
		case Added:
			h.Lines = append(h.Lines, Line{Kind: Added, NewNo: newNo, Text: raw[1:]})
			newNo++
		case Removed:
			h.Lines = append(h.Lines, Line{Kind: Removed, OldNo: oldNo, Text: raw[1:]})
			oldNo++
		case Context:
			h.Lines = append(h.Lines, Line{Kind: Context, OldNo: oldNo, NewNo: newNo, Text: raw[1:]})
			oldNo++
			newNo++
		default:
			return nil, fmt.Errorf("line %d: unexpected prefix %q", i+1, raw[0])
		}
	}

	return &p, nil
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// count reads an optional hunk length, which defaults to 1.
func count(s string) int {
	if s == "" {
		return 1
	}
	return atoi(s)
}

// number returns a line's number on a side, or 0 if it is not on that side.
func (l Line) number(side Side) int {
	if side == Left {
		if l.Kind == Added {
			return 0
		}
		return l.OldNo
	}
	if l.Kind == Removed {
		return 0
	}
	return l.NewNo
}

// Commentable reports whether a comment may span start..end on side.
func (p *Patch) Commentable(side Side, start, end int) bool {
	if start < 1 || end < start {
		return false
	}
	for _, h := range p.Hunks {
		var hasStart, hasEnd bool
		for _, l := range h.Lines {
			switch l.number(side) {
			case start:
				hasStart = true
			case end:
				hasEnd = true
			}
		}
		if hasStart && (hasEnd || start == end) {
			return true
		}
	}

	return false
}

// LineText returns the text of a line on a side, if the diff shows it.
func (p *Patch) LineText(side Side, n int) (string, bool) {
	for _, h := range p.Hunks {
		for _, l := range h.Lines {
			if l.number(side) == n {
				return l.Text, true
			}
		}
	}

	return "", false
}

// Annotate renders the patch with explicit line numbers, which models cite far
// more reliably than they count lines from hunk headers. Added and context
// lines show their RIGHT number, removed lines their LEFT number:
//
//	@@ -10,3 +10,4 @@ func f()
//	  R10 | unchanged
//	- L11 | old
//	+ R11 | new
func (p *Patch) Annotate() string {
	var b strings.Builder
	for _, h := range p.Hunks {
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@ %s\n", h.OldStart, h.OldLines, h.NewStart, h.NewLines, h.Header)
		for _, l := range h.Lines {
			switch l.Kind {
			case Added:
				fmt.Fprintf(&b, "+ R%d | %s\n", l.NewNo, l.Text)
			case Removed:
				fmt.Fprintf(&b, "- L%d | %s\n", l.OldNo, l.Text)
			default:
				fmt.Fprintf(&b, "  R%d | %s\n", l.NewNo, l.Text)
			}
		}
	}

	return b.String()
}
