package review

import (
	"fmt"
	"sort"
	"strings"

	"github.com/adeebaharoon0807/MergeMind/internal/diff"
	"github.com/adeebaharoon0807/MergeMind/internal/github"
)

const (
	// Full file content is added for context only when it is this small.
	maxContextTokens = 8_000
	// Smaller batches keep the model's attention on each file.
	maxBatchTokens = 40_000
	// The description is author text; long ones add cost, not insight.
	maxBodyChars = 4_000
)

// PRInfo is the pull request text shown to the model.
type PRInfo struct {
	RunID   int64
	Repo    string
	Number  int
	Title   string
	Body    string
	Author  string
	BaseRef string
}

// FileInput is one file to review.
type FileInput struct {
	Path   string
	Status string
	Patch  *diff.Patch
	// Content is the full new file, when it is small enough to help.
	Content string
}

// Batch is the files reviewed in one model request.
type Batch struct {
	Files []*FileInput
}

// Skipped records a file that was not reviewed and why.
type Skipped struct {
	Path, Reason string
}

// estimateTokens assumes two characters per token, then batching adds further
// prompt overhead. This intentionally overestimates typical source code.
func estimateTokens(s string) int {
	return len(s)/2 + 1
}

// SelectFiles keeps the files worth reviewing and parses their diffs.
func SelectFiles(files []github.File, settings Settings) ([]*FileInput, []Skipped) {
	var selected []*FileInput
	var skipped []Skipped

	for _, f := range files {
		switch {
		case f.Status == "removed":
			continue
		case settings.ignored(f.Filename):
			skipped = append(skipped, Skipped{f.Filename, "ignored by path rules"})
			continue
		case f.Patch == "":
			// Binary files, and diffs GitHub will not show.
			skipped = append(skipped, Skipped{f.Filename, "no text diff"})
			continue
		}

		patch, err := diff.Parse(f.Patch)
		if err != nil || len(patch.Hunks) == 0 {
			skipped = append(skipped, Skipped{f.Filename, "diff could not be parsed"})
			continue
		}
		selected = append(selected, &FileInput{Path: f.Filename, Status: f.Status, Patch: patch})
	}

	return selected, skipped
}

// WantsContent reports whether a file's full content would help the review.
// New files need none: the diff already shows all of them.
func (f *FileInput) WantsContent() bool {
	return f.Status == "modified" || f.Status == "renamed" || f.Status == "changed"
}

// SetContent keeps the content only if it is small enough.
func (f *FileInput) SetContent(content []byte) {
	if estimateTokens(string(content)) <= maxContextTokens {
		f.Content = string(content)
	}
}

func (f *FileInput) tokens() int {
	if f == nil {
		return 0
	}
	renderable := *f
	if renderable.Patch == nil {
		renderable.Patch = &diff.Patch{}
	}
	var b strings.Builder
	renderFile(&b, &renderable, true)
	return estimateTokens(b.String())
}

// BuildBatches groups files into requests. Files beyond maxTotalTokens are
// skipped, largest last, so as many files as possible are reviewed.
func BuildBatches(files []*FileInput, maxTotalTokens int) ([]Batch, []Skipped) {
	return BuildBatchesWithLimit(files, maxTotalTokens, maxBatchTokens)
}

// BuildBatchesWithLimit also applies a per-request input allowance. Oversized
// diffs are split on line boundaries while retaining their original line
// numbers. Lines that cannot fit on their own are reported as skipped.
func BuildBatchesWithLimit(files []*FileInput, maxTotalTokens, maxInputTokens int) ([]Batch, []Skipped) {
	ordered := append([]*FileInput(nil), files...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i] == nil {
			return false
		}
		if ordered[j] == nil {
			return true
		}
		return ordered[i].tokens() < ordered[j].tokens()
	})

	var batches []Batch
	var skipped []Skipped
	var current Batch
	currentTokens, total := 0, 0
	batchLimit := min(maxBatchTokens, maxInputTokens)

	for _, f := range ordered {
		if f == nil || f.Patch == nil {
			path := ""
			if f != nil {
				path = f.Path
			}
			skipped = append(skipped, Skipped{path, "diff could not be parsed"})
			continue
		}

		chunks, oversized := splitOversizedFile(f, maxInputTokens)
		skipped = append(skipped, oversized...)
		for _, chunk := range chunks {
			t := chunk.tokens()
			if total+t > maxTotalTokens {
				skipped = append(skipped, Skipped{chunk.Path, "pull request exceeds the review size limit"})
				continue
			}
			if currentTokens+t > batchLimit && len(current.Files) > 0 {
				batches = append(batches, current)
				current, currentTokens = Batch{}, 0
			}
			current.Files = append(current.Files, chunk)
			currentTokens += t
			total += t
		}
	}
	if len(current.Files) > 0 {
		batches = append(batches, current)
	}

	return batches, skipped
}

func splitOversizedFile(file *FileInput, maxTokens int) ([]*FileInput, []Skipped) {
	if maxTokens <= 0 {
		return nil, []Skipped{{file.Path, "no input-token allowance is available"}}
	}
	if file.tokens() <= maxTokens {
		return []*FileInput{file}, nil
	}

	source := *file
	source.Content = ""
	if source.tokens() <= maxTokens {
		return []*FileInput{&source}, nil
	}

	empty := source
	empty.Patch = &diff.Patch{}
	wrapperTokens := empty.tokens() + 16
	if wrapperTokens >= maxTokens {
		return nil, []Skipped{{file.Path, "file metadata exceeds the per-request token allowance"}}
	}

	var chunks []*FileInput
	var skipped []Skipped
	var current *FileInput
	var currentHunk *diff.Hunk
	usedTokens := 0

	flush := func() {
		if current != nil && patchHasLines(current.Patch) {
			chunks = append(chunks, current)
		}
		current = nil
		currentHunk = nil
		usedTokens = 0
	}

	for _, original := range source.Patch.Hunks {
		oldCursor, newCursor := original.OldStart, original.NewStart
		currentHunk = nil

		for _, line := range original.Lines {
			for {
				oldStart, newStart := oldCursor, newCursor
				if line.Kind == diff.Added && oldStart > original.OldStart {
					oldStart--
				}
				if line.Kind == diff.Removed && newStart > original.NewStart {
					newStart--
				}

				headerTokens := 0
				if currentHunk == nil {
					header := fmt.Sprintf("@@ -%d,%d +%d,%d @@ %s\n",
						oldStart, original.OldLines, newStart, original.NewLines, original.Header)
					headerTokens = estimateTokens(header) + 12
				}
				lineTokens := estimateTokens(annotatedLine(line)) + 2
				if current == nil {
					chunk := source
					chunk.Patch = &diff.Patch{}
					current = &chunk
					usedTokens = wrapperTokens
				}
				if usedTokens+headerTokens+lineTokens > maxTokens && patchHasLines(current.Patch) {
					flush()
					continue
				}
				if usedTokens+headerTokens+lineTokens > maxTokens {
					lineNumber := line.NewNo
					if line.Kind == diff.Removed {
						lineNumber = line.OldNo
					}
					skipped = append(skipped, Skipped{file.Path,
						fmt.Sprintf("diff line %d exceeds the per-request token allowance", lineNumber)})
					advanceLine(&oldCursor, &newCursor, line.Kind)
					break
				}

				if currentHunk == nil {
					current.Patch.Hunks = append(current.Patch.Hunks, diff.Hunk{
						OldStart: oldStart,
						NewStart: newStart,
						Header:   original.Header,
					})
					currentHunk = &current.Patch.Hunks[len(current.Patch.Hunks)-1]
					usedTokens += headerTokens
				}
				currentHunk.Lines = append(currentHunk.Lines, line)
				if line.Kind != diff.Added {
					currentHunk.OldLines++
				}
				if line.Kind != diff.Removed {
					currentHunk.NewLines++
				}
				usedTokens += lineTokens
				advanceLine(&oldCursor, &newCursor, line.Kind)
				break
			}
		}
	}
	flush()
	return chunks, skipped
}

func annotatedLine(line diff.Line) string {
	switch line.Kind {
	case diff.Added:
		return fmt.Sprintf("+ R%d | %s\n", line.NewNo, line.Text)
	case diff.Removed:
		return fmt.Sprintf("- L%d | %s\n", line.OldNo, line.Text)
	default:
		return fmt.Sprintf("  L%d/R%d | %s\n", line.OldNo, line.NewNo, line.Text)
	}
}

func advanceLine(oldCursor, newCursor *int, kind diff.Kind) {
	if kind != diff.Added {
		*oldCursor++
	}
	if kind != diff.Removed {
		*newCursor++
	}
}

func patchHasLines(patch *diff.Patch) bool {
	for _, hunk := range patch.Hunks {
		if len(hunk.Lines) > 0 {
			return true
		}
	}
	return false
}

func (b Batch) tokens() int {
	n := 0
	for _, f := range b.Files {
		n += f.tokens()
	}
	return n
}

func renderPR(b *strings.Builder, pr PRInfo, settings Settings) {
	body := pr.Body
	if len(body) > maxBodyChars {
		body = body[:maxBodyChars] + "\n[description truncated]"
	}
	fmt.Fprintf(b, "<pull_request>\nRepository: %s\nNumber: %d\nTitle: %s\nAuthor: %s\nBase branch: %s\nDescription:\n%s\n</pull_request>\n\n",
		pr.Repo, pr.Number, pr.Title, pr.Author, pr.BaseRef, body)
	if settings.Instructions != "" {
		fmt.Fprintf(b, "<repository_guidelines>\nThe repository owner configured these review guidelines:\n%s\n</repository_guidelines>\n\n", settings.Instructions)
	}
}

func renderFile(b *strings.Builder, f *FileInput, withContent bool) {
	fmt.Fprintf(b, "<file path=%q status=%q>\n", f.Path, f.Status)
	if withContent && f.Content != "" {
		b.WriteString("<full_content>\n")
		for i, line := range strings.Split(strings.TrimSuffix(f.Content, "\n"), "\n") {
			fmt.Fprintf(b, "%d| %s\n", i+1, line)
		}
		b.WriteString("</full_content>\n")
	}
	b.WriteString("<diff>\n")
	b.WriteString(f.Patch.Annotate())
	b.WriteString("</diff>\n</file>\n\n")
}

func reviewPrompt(pr PRInfo, settings Settings, batch Batch) string {
	var b strings.Builder
	renderPR(&b, pr, settings)
	for _, f := range batch.Files {
		renderFile(&b, f, true)
	}
	b.WriteString("Review the changes in these files.")
	return b.String()
}
