package review

import (
	"encoding/json"
	"path"
	"strings"
)

// Settings are a repository's review preferences, stored in
// repositories.settings. Missing fields use the defaults.
type Settings struct {
	// IgnorePaths are extra globs to skip. "**" matches any number of
	// directories.
	IgnorePaths []string `json:"ignore_paths"`
	// MinSeverity drops findings below it: low, medium, high or critical.
	MinSeverity string `json:"min_severity"`
	// MinConfidence drops findings the verifier is less sure of.
	MinConfidence float64 `json:"min_confidence"`
	// MaxComments caps inline comments; the rest go to the summary.
	MaxComments int `json:"max_comments"`
	// Instructions is repository-specific guidance for the reviewer.
	Instructions string `json:"instructions"`
	// FailCheckOn makes the MergeMind check fail when a finding at or above
	// this severity is reported: "none" (the default), "critical", "high",
	// "medium" or "low". By default the check never blocks a merge.
	FailCheckOn string `json:"fail_check_on"`
	// PostSummaryWhenClean posts a short review when a full review finds
	// nothing. Defaults to true. Incremental reviews with nothing new never
	// post.
	PostSummaryWhenClean *bool `json:"post_summary_when_clean"`
}

const maxInstructions = 2000

var defaultSettings = Settings{MinSeverity: "low", MinConfidence: 0.7, MaxComments: 10}

// ParseSettings reads stored settings. Invalid values fall back to defaults,
// so a bad setting never stops reviews.
func ParseSettings(raw []byte) Settings {
	s := defaultSettings
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &s)
	}
	if severityRank[s.MinSeverity] == 0 {
		s.MinSeverity = defaultSettings.MinSeverity
	}
	if s.MinConfidence <= 0 || s.MinConfidence > 1 {
		s.MinConfidence = defaultSettings.MinConfidence
	}
	if s.MaxComments < 1 || s.MaxComments > 50 {
		s.MaxComments = defaultSettings.MaxComments
	}
	if len(s.Instructions) > maxInstructions {
		s.Instructions = s.Instructions[:maxInstructions]
	}
	if s.FailCheckOn != "none" && severityRank[s.FailCheckOn] == 0 {
		s.FailCheckOn = "none"
	}
	if s.PostSummaryWhenClean == nil {
		yes := true
		s.PostSummaryWhenClean = &yes
	}

	return s
}

var severityRank = map[string]int{"low": 1, "medium": 2, "high": 3, "critical": 4}

// defaultIgnore lists files that are generated, vendored or not worth an AI
// review.
var defaultIgnore = []string{
	"**/package-lock.json", "**/yarn.lock", "**/pnpm-lock.yaml", "**/go.sum", "**/Cargo.lock",
	"**/poetry.lock", "**/Pipfile.lock", "**/Gemfile.lock", "**/composer.lock", "**/uv.lock",
	"**/vendor/**", "**/node_modules/**", "**/dist/**", "**/build/**", "**/third_party/**",
	"**/*.min.js", "**/*.min.css", "**/*.map", "**/*.pb.go", "**/*_generated.go", "**/*.gen.go",
	"**/*.snap", "**/*.svg", "**/*.lock",
}

// ignored reports whether a file matches the defaults or the repository's
// globs.
func (s Settings) ignored(name string) bool {
	for _, globs := range [][]string{defaultIgnore, s.IgnorePaths} {
		for _, g := range globs {
			if matchGlob(g, name) {
				return true
			}
		}
	}

	return false
}

// matchGlob matches slash-separated paths. "**" matches zero or more whole
// segments; other segments use path.Match. A pattern without a slash matches
// the base name anywhere, as in .gitignore.
func matchGlob(pattern, name string) bool {
	if !strings.Contains(pattern, "/") {
		pattern = "**/" + pattern
	}

	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for i := 0; i <= len(name); i++ {
				if matchSegments(pattern[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, err := path.Match(pattern[0], name[0]); err != nil || !ok {
			return false
		}
		pattern, name = pattern[1:], name[1:]
	}

	return len(name) == 0
}
