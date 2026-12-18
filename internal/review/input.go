package review

import (
	"fmt"
	"sort"
	"strings"

	"github.com/adeebaharoon0807/MergeMind/internal/diff"
	"github.com/adeebaharoon0807/MergeMind/internal/github"
)

const (
	// A single file's diff larger than this is skipped rather than split.
	maxFileTokens = 30_000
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

// estimateTokens is deliberately pessimistic: code averages about 3.5
// characters per token.
func estimateTokens(s string) int {
	return len(s)/3 + 1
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
		case estimateTokens(f.Patch) > maxFileTokens:
			skipped = append(skipped, Skipped{f.Filename, "diff too large"})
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
	return estimateTokens(f.Patch.Annotate()) + estimateTokens(f.Content)
}

// BuildBatches groups files into requests. Files beyond maxTotalTokens are
// skipped, largest last, so as many files as possible are reviewed.
func BuildBatches(files []*FileInput, maxTotalTokens int) ([]Batch, []Skipped) {
	ordered := append([]*FileInput(nil), files...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].tokens() < ordered[j].tokens() })

	var batches []Batch
	var skipped []Skipped
	var current Batch
	currentTokens, total := 0, 0

	for _, f := range ordered {
		t := f.tokens()
		if t > maxBatchTokens && f.Content != "" {
			f.Content = ""
			t = f.tokens()
		}
		if total+t > maxTotalTokens {
			skipped = append(skipped, Skipped{f.Path, "pull request exceeds the review size limit"})
			continue
		}
		if currentTokens+t > maxBatchTokens && len(current.Files) > 0 {
			batches = append(batches, current)
			current, currentTokens = Batch{}, 0
		}
		current.Files = append(current.Files, f)
		currentTokens += t
		total += t
	}
	if len(current.Files) > 0 {
		batches = append(batches, current)
	}

	return batches, skipped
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
